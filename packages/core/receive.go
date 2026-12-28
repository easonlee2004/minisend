package core

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"
)

type session struct {
	slots          chan struct{}
	ending         string
	results        map[string]FileState
	reasons        map[string]string
	failure        error
	origin         string
	store          Storage
	closer         io.Closer
	peer           string
	g              grant
	files          map[string]File
	ctx            context.Context
	stop           context.CancelFunc
	timer          *time.Timer
	m              *meter
	running, count int
}

func (s *session) emit(v Event) { v.TaskID = s.g.ID; v.Direction = "receive"; s.m.e.emit(v) }
func (e *Engine) finish(s *session, kind string) {
	if e.active != s {
		return
	}
	if s.ending == "" {
		s.ending = kind
	}
	s.stop()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	// Readers must unwind (including Abort) before closing the destination.
	if s.running > 0 {
		return
	}
	e.active = nil
	if s.closer != nil {
		s.closer.Close()
	}
	result := &Result{TaskID: s.g.ID, Err: s.failure, Files: make([]FileResult, 0, len(s.results))}
	for k, state := range s.results {
		result.Files = append(result.Files, FileResult{File: s.files[k], State: state, Reason: s.reasons[k]})
	}
	result.summarize(s.ending)
	s.emit(Event{Kind: s.ending, Count: s.count, Origin: s.origin, Result: result})
}
func (e *Engine) Cancel() { e.CancelTask("") }
func (e *Engine) CancelTask(task string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != nil && (task == "" || e.active.g.ID == task) {
		e.active.origin = "local"
		e.finish(e.active, "cancelled")
	}
}
func (e *Engine) arm(s *session) {
	if s.slots == nil {
		s.slots = make(chan struct{}, max(2, min(8, runtime.GOMAXPROCS(0))))
	}
	var t *time.Timer
	t = time.AfterFunc(2*time.Minute, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if s.timer == t {
			e.finish(s, "timeout")
		}
	})
	s.timer = t
}
func ip(r *http.Request) string { host, _, _ := net.SplitHostPort(r.RemoteAddr); return host }
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(30 * time.Second))
	defer rc.SetReadDeadline(time.Time{})
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMeta)).Decode(v)
}
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func (e *Engine) prepare(w http.ResponseWriter, r *http.Request) {
	if e.store == nil {
		w.WriteHeader(403)
		return
	}
	var o offer
	if readJSON(w, r, &o) != nil || len(o.Files) == 0 {
		w.WriteHeader(400)
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &session{store: e.store, ctx: ctx, stop: stop, peer: ip(r), files: o.Files, g: grant{id(), map[string]string{}}, m: &meter{e: e}}
	e.mu.Lock()
	if e.active != nil {
		e.mu.Unlock()
		stop()
		w.WriteHeader(409)
		return
	}
	s.m.task, s.m.direction = s.g.ID, "receive"
	e.active = s
	e.arm(s)
	e.mu.Unlock()
	accepted := false
	outcome := "cancelled"
	defer func() {
		if !accepted {
			e.mu.Lock()
			e.finish(s, outcome)
			e.mu.Unlock()
		}
	}()
	names := make([]File, 0, len(o.Files))
	results := make(map[string]FileState, len(o.Files))
	for k, f := range o.Files {
		if k == "" || f.ID != k || f.Size < 0 || f.Size > (1<<63-1)-s.m.total {
			w.WriteHeader(400)
			return
		}
		skip, err := e.store.Skip(f.Name)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		results[k] = Skipped
		if skip {
			continue
		}
		names = append(names, f)
		results[k] = NotGranted
		s.m.total += f.Size
		s.g.Tokens[k] = id()
	}
	if len(names) == 0 {
		e.mu.Lock()
		s.results = results
		e.mu.Unlock()
		outcome = "skipped"
		w.WriteHeader(204)
		return
	}
	answer := make(chan bool, 1)
	decide := make(chan Decision, 1)
	s.emit(Event{Kind: "request", Alias: o.Info.Alias, Decide: decide, Peer: o.Info.Alias + " @ " + s.peer, Files: names, Count: len(names), Total: s.m.total, Reply: answer, Done: ctx.Done()})
	var pendingCloser io.Closer
	select {
	case d := <-decide:
		if len(d.IDs) == 0 || d.Open == nil {
			w.WriteHeader(403)
			return
		}
		dest, closer, err := d.Open()
		if err != nil {
			s.emit(Event{Kind: "error", Name: err.Error()})
			w.WriteHeader(500)
			return
		}
		defer func() {
			if !accepted && closer != nil {
				closer.Close()
			}
		}()
		s.store = dest
		s.m.total = 0
		for k := range s.g.Tokens {
			if !d.IDs[k] {
				delete(s.g.Tokens, k)
				continue
			}
			f := s.files[k]
			skip, err := dest.Skip(f.Name)
			if err != nil {
				outcome = "failed"
				s.emit(Event{Kind: "error", Name: err.Error()})
				w.WriteHeader(400)
				return
			}
			if skip {
				results[k] = Skipped
				delete(s.g.Tokens, k)
				continue
			}
			s.m.total += f.Size
		}
		if len(s.g.Tokens) == 0 {
			e.mu.Lock()
			s.results = results
			e.mu.Unlock()
			outcome = "skipped"
			w.WriteHeader(204)
			return
		}
		e.mu.Lock()
		if e.active != s {
			e.mu.Unlock()
			w.WriteHeader(403)
			return
		}
		pendingCloser = closer
		e.mu.Unlock()
	case ok := <-answer:
		if !ok {
			w.WriteHeader(403)
			return
		}
	case <-ctx.Done():
		w.WriteHeader(403)
		return
	case <-r.Context().Done():
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil {
		w.WriteHeader(403)
		return
	}
	s.timer.Stop()
	e.arm(s)
	s.m.start = time.Now()
	s.results = results
	for k := range s.g.Tokens {
		s.results[k] = Unsent
	}
	s.closer = pendingCloser
	accepted = true
	s.emit(Event{Kind: "granted", Count: len(s.g.Tokens), Total: s.m.total})
	reply(w, s.g)
}
func (e *Engine) upload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	k := q.Get("fileId")
	e.mu.Lock()
	s := e.active
	if s == nil || s.ending != "" || s.m.start.IsZero() || s.peer != ip(r) || q.Get("sessionId") != s.g.ID || q.Get("token") == "" || q.Get("token") != s.g.Tokens[k] {
		e.mu.Unlock()
		w.WriteHeader(403)
		return
	}
	if s.running >= maxUploads {
		e.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	delete(s.g.Tokens, k)
	s.running++
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	e.mu.Unlock()
	status := 409
	var cause error
	select {
	case s.slots <- struct{}{}:
		if s.ctx.Err() == nil {
			status = e.receive(s, s.files[k], w, r, &cause)
		}
		<-s.slots
	case <-s.ctx.Done():
	case <-r.Context().Done():
		status = 400
	}
	e.mu.Lock()
	s.running--
	state := Saved
	if status != 200 {
		state = Failed
		if s.reasons == nil {
			s.reasons = make(map[string]string)
		}
		s.reasons[k] = http.StatusText(status)
		if cause != nil {
			s.reasons[k] = cause.Error()
		}
		s.failure = errors.New(s.reasons[k])
	} else {
		s.count++
	}
	if s.results == nil {
		s.results = make(map[string]FileState)
	}
	s.results[k] = state
	if s.running == 0 {
		switch {
		case s.ending != "":
			e.finish(s, s.ending)
		case len(s.g.Tokens) > 0:
			e.arm(s)
		case s.failure != nil:
			e.finish(s, "failed")
		default:
			e.finish(s, "completed")
		}
	}
	e.mu.Unlock()
	w.WriteHeader(status)
}
func (e *Engine) receive(s *session, f File, w http.ResponseWriter, r *http.Request, cause *error) int {
	if r.ContentLength >= 0 && r.ContentLength != f.Size {
		return 400
	}
	p, err := s.store.Create(f.Name)
	if err != nil {
		*cause = err
		s.emit(Event{Kind: "error", Name: err.Error()})
		return 500
	}
	defer p.Abort()
	s.emit(Event{Kind: "receiving", Name: f.Name})
	rc := http.NewResponseController(w)
	done := make(chan struct{})
	disarm := context.AfterFunc(s.ctx, func() { rc.SetReadDeadline(time.Now()); close(done) })
	defer func() {
		if !disarm() {
			<-done
		}
		rc.SetReadDeadline(time.Time{})
	}()
	hash := sha256.New()
	var dst io.Writer = io.MultiWriter(p, s.m)
	if f.SHA != "" {
		dst = io.MultiWriter(dst, hash)
	}
	buf := make([]byte, max(1, min(64<<10, f.Size)))
	var size int64
	for {
		rc.SetReadDeadline(time.Now().Add(90 * time.Second))
		if s.ctx.Err() != nil {
			return 409
		}
		n, readErr := r.Body.Read(buf)
		if int64(n) > f.Size-size {
			return 400
		}
		if n > 0 {
			if _, err = dst.Write(buf[:n]); err != nil {
				*cause = err
				return 500
			}
			size += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			*cause = readErr
			return 400
		}
	}
	if size != f.Size {
		return 400
	}
	if f.SHA != "" && !strings.EqualFold(f.SHA, hex.EncodeToString(hash.Sum(nil))) {
		return 422
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s.ctx.Err() != nil || r.Context().Err() != nil {
		return 409
	}
	if err = p.Commit(); err != nil {
		*cause = err
		s.emit(Event{Kind: "error", Name: err.Error()})
		return 500
	}
	return 200
}
func (e *Engine) Serve(ctx context.Context, l net.Listener) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+api+"info", func(w http.ResponseWriter, r *http.Request) { reply(w, e.self) })
	mux.HandleFunc("POST "+api+"register", func(w http.ResponseWriter, r *http.Request) {
		var d Device
		if readJSON(w, r, &d) != nil {
			w.WriteHeader(400)
			return
		}
		e.found(ip(r), d)
		reply(w, e.self)
	})
	mux.HandleFunc("POST "+api+"prepare-upload", e.prepare)
	mux.HandleFunc("POST "+api+"upload", e.upload)
	mux.HandleFunc("POST "+api+"cancel", func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if s := e.active; s != nil && s.peer == ip(r) && s.g.ID == r.URL.Query().Get("sessionId") {
			s.origin = "remote"
			e.finish(s, "cancelled")
		} else {
			w.WriteHeader(403)
		}
	})
	srv := &http.Server{Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{e.cert}, ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS12}, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		e.Cancel()
		c, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if srv.Shutdown(c) != nil {
			srv.Close()
		}
	})
	err := srv.ServeTLS(l, "", "")
	if !stop() {
		<-stopped
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
