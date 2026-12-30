package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"sync/atomic"
	"time"
)

// Send executes one batch. Cancel the context or call CancelSend with its ID.
// The caller owns the returned result. Events only carry progress and a summary.
func (e *Engine) Send(parent context.Context, req Transfer) (result Result) {
	task := req.TaskID
	if task == "" {
		task = id()
	}
	result.TaskID = task
	e.sendMu.Lock()
	if e.sending != "" {
		e.sendMu.Unlock()
		result.Kind = "busy"
		result.Err = errors.New("send busy")
		return
	}
	ctx, cancel := context.WithCancel(parent)
	e.sending, e.cancelSend = task, cancel
	e.sendMu.Unlock()
	defer func() {
		cancel()
		e.sendMu.Lock()
		e.sending = ""
		e.cancelSend = nil
		e.sendMu.Unlock()
	}()
	emit := func(v Event) { v.TaskID = task; v.Direction = "send"; e.emit(v) }
	kind, err := e.send(ctx, req, &result, emit)
	result.Err = err
	if err != nil && ctx.Err() != nil {
		kind = "cancelled"
		result.Err = ctx.Err()
	}
	result.summarize(kind)
	emit(Event{Kind: result.Kind, Count: result.Saved})
	return
}
func (e *Engine) CancelSend(task string) {
	e.sendMu.Lock()
	defer e.sendMu.Unlock()
	if task != "" && e.sending == task {
		e.cancelSend()
	}
}

func (e *Engine) send(ctx context.Context, req Transfer, r *Result, emit func(Event)) (string, error) {
	if len(req.Files) == 0 || req.MaxSendConcurrency < 0 {
		return "failed", errors.New("invalid transfer")
	}
	offer := offer{Info: e.self, Files: make(map[string]File, len(req.Files))}
	r.Files = make([]FileResult, len(req.Files))
	for i, src := range req.Files {
		f := src.File
		if f.Size < 0 || src.Open == nil {
			return "failed", errors.New("invalid source")
		}
		f.ID = id()
		offer.Files[f.ID] = f
		r.Files[i] = FileResult{File: f, State: NotGranted}
	}
	data, err := json.Marshal(offer)
	if err != nil {
		return "failed", err
	}
	if len(data) > maxMeta {
		return "failed", errors.New("file list too large")
	}
	c := e.client(req.Fingerprint)
	defer c.CloseIdleConnections()
	limit := req.MaxSendConcurrency
	if limit == 0 {
		limit = max(2, min(6, runtime.GOMAXPROCS(0)))
	}
	limit = min(limit, len(req.Files), maxUploads)
	c.Transport.(*http.Transport).MaxIdleConnsPerHost = limit
	var g grant
	emit(Event{Kind: "waiting", Peer: req.Target, Count: len(req.Files)})
	if err = call(ctx, c, req.Target, "prepare-upload", bytes.NewReader(data), -1, &g); err != nil {
		return "failed", err
	}
	if len(g.Tokens) == 0 {
		for i := range r.Files {
			r.Files[i].State = Skipped
		}
		return "skipped", nil
	}
	if g.ID == "" {
		return "failed", errors.New("missing session ID")
	}
	// Release unconsumed grants only after the other files have had a chance to finish.
	complete := false
	defer func() {
		if !complete {
			clean, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = call(clean, c, req.Target, "cancel?sessionId="+url.QueryEscape(g.ID), nil, -1, nil)
		}
	}()
	m := &meter{e: e, task: r.TaskID, direction: "send", start: time.Now()}
	// A transport may still be unwinding a request body after an early response.
	defer func() { m.Lock(); m.closed = true; m.Unlock() }()
	for k, t := range g.Tokens {
		f, ok := offer.Files[k]
		if !ok || t == "" || f.Size > (1<<63-1)-m.total {
			return "failed", errors.New("invalid file grant")
		}
		m.total += f.Size
	}
	queue := make([]int, 0, len(g.Tokens))
	for i, f := range r.Files {
		if g.Tokens[f.ID] != "" {
			queue = append(queue, i)
			r.Files[i].State = Unsent
		}
	}
	r.Granted = true
	emit(Event{Kind: "granted", Count: len(queue), Total: m.total})
	err = dispatch(ctx, limit, queue, r, func(i int) error {
		f := &r.Files[i]
		emit(Event{Kind: "sending", Name: f.Name})
		src, err := req.Files[i].Open()
		if err != nil {
			return err
		}
		stopClose := context.AfterFunc(ctx, func() { src.Close() })
		defer func() {
			if stopClose() {
				src.Close()
			}
		}()
		q := url.Values{"sessionId": {g.ID}, "fileId": {f.ID}, "token": {g.Tokens[f.ID]}}
		body := &uploadReader{Reader: io.LimitReader(src, f.Size), meter: m}
		if i < len(req.Previous) {
			body.previous = req.Previous[i]
		}
		err = call(ctx, c, req.Target, "upload?"+q.Encode(), body, f.Size, nil)
		f.Bytes = body.sent.Load()
		if err == nil {
			m.add(0, 0, 1)
		}
		var status *statusError
		if err != nil && !errors.As(err, &status) && body.sent.Load() == f.Size {
			f.State = Unknown
		}
		return err
	})
	if err != nil {
		return "failed", err
	}
	complete = true
	return "completed", nil
}

type uploadReader struct {
	io.Reader
	meter    *meter
	sent     atomic.Int64
	previous int64
}

func (r *uploadReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if n > 0 {
		end := r.sent.Add(int64(n))
		r.meter.add(int64(n), min(int64(n), max(0, end-r.previous)), 0)
	}
	return n, err
}
