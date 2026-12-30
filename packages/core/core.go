// Package core implements MiniSend's UI-independent LocalSend v2 engine.
package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	Port       = 53317
	api        = "/api/localsend/v2/"
	maxMeta    = 16 << 20
	maxUploads = 32 // Includes requests waiting for a disk slot.
)

type Device struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	Model       string `json:"deviceModel,omitempty"`
	Type        string `json:"deviceType"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Download    bool   `json:"download"`
	Announce    bool   `json:"announce,omitempty"`
}
type File struct {
	ID   string `json:"id"`
	Name string `json:"fileName"`
	Size int64  `json:"size"`
	Type string `json:"fileType"`
	SHA  string `json:"sha256,omitempty"`
}
type offer struct {
	Info  Device          `json:"info"`
	Files map[string]File `json:"files"`
}
type grant struct {
	ID     string            `json:"sessionId"`
	Tokens map[string]string `json:"files"`
}
type Source struct {
	File
	// Open may run concurrently for distinct files. Closing the returned
	// reader must be safe during Read so cancellation can interrupt it.
	Open func() (io.ReadCloser, error)
}
type Pending interface {
	io.Writer
	Commit() error
	Abort()
}
type Storage interface {
	Skip(string) (bool, error)
	Create(string) (Pending, error)
}

// Decision scopes the selected file IDs and destination to one request.
// Open is invoked only after approval. The engine owns the returned closer.
type Decision struct {
	IDs  map[string]bool
	Open func() (Storage, io.Closer, error)
}
type Event struct {
	Result                                *Result
	Unique                                int64 // bytes beyond previous high-water marks in this attempt
	Saved                                 int
	Speed                                 float64
	Origin                                string
	TaskID, Direction, Fingerprint, Alias string
	Decide                                chan<- Decision
	Kind, Peer, Name                      string
	Count                                 int
	Bytes, Total                          int64
	Elapsed                               time.Duration
	Files                                 []File
	Reply                                 chan<- bool
	Done                                  <-chan struct{}
}
type Engine struct {
	self       Device
	cert       tls.Certificate
	emit       func(Event)
	store      Storage
	mu         sync.Mutex
	active     *session
	sendMu     sync.Mutex
	sending    string
	cancelSend context.CancelFunc
}

func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func id() string               { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

// New calls emit synchronously from network goroutines. Consumers must be
// concurrency safe and answer requests asynchronously via the buffered Reply.
func New(name string, port int, cert tls.Certificate, store Storage, emit func(Event)) *Engine {
	if emit == nil {
		emit = func(Event) {}
	}
	return &Engine{self: Device{Alias: name, Version: "2.2", Type: "desktop", Fingerprint: digest(cert.Certificate[0]), Port: port, Protocol: "https"}, cert: cert, store: store, emit: emit}
}

// NewMobile advertises the LocalSend mobile device type.
func NewMobile(name string, port int, cert tls.Certificate, store Storage, emit func(Event)) *Engine {
	e := New(name, port, cert, store, emit)
	e.self.Type = "mobile"
	return e
}

func (e *Engine) Identity() Device { return e.self }
func (e *Engine) client(pin string) *http.Client {
	// LocalSend peers use self-signed certificates. Pin the leaf on first use
	// for the lifetime of this client, including reconnects and cancellation.
	var mu sync.Mutex
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{e.cert}, InsecureSkipVerify: true,
		// Dart advertises its own CA list. LocalSend expects the self-signed
		// device certificate even though it has no matching issuer.
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &e.cert, nil },
		VerifyConnection: func(cs tls.ConnectionState) error {
			mu.Lock()
			defer mu.Unlock()
			got := digest(cs.PeerCertificates[0].Raw)
			if pin == "" {
				pin = got
			}
			if got != pin {
				return errors.New("peer certificate changed")
			}
			return nil
		}}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, TLSHandshakeTimeout: 6 * time.Second, ResponseHeaderTimeout: 3 * time.Minute, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func call(ctx context.Context, c *http.Client, target, route string, body io.Reader, n int64, out any) error {
	method := "POST"
	if route == "info" {
		method = "GET"
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+target+api+route, body)
	if err != nil {
		return err
	}
	if n >= 0 {
		req.ContentLength = n
		req.Header.Set("Content-Type", "application/octet-stream")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		var u interface{ Unwrap() error }
		if errors.As(err, &u) {
			return u.Unwrap()
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 204 {
		return nil
	}
	if resp.StatusCode != 200 {
		reason := map[int]string{401: "PIN required (unsupported)", 403: "rejected or invalid token", 409: "peer busy", 422: "checksum mismatch"}[resp.StatusCode]
		return &statusError{resp.StatusCode, fmt.Sprintf("%s %s", resp.Status, reason)}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, maxMeta)).Decode(out)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return err
}

type meter struct {
	sync.Mutex
	task, direction     string
	e                   *Engine
	start, last         time.Time
	done, total, unique int64
	saved               int
	rate                rateWindow
	closed              bool
}

// A short moving window avoids averaging against time spent awaiting permission.
type sample struct {
	at    time.Time
	bytes int64
}
type rateWindow []sample

func (w *rateWindow) observe(now time.Time, n int64) float64 {
	for len(*w) > 0 && now.Sub((*w)[0].at) > 4*time.Second {
		*w = (*w)[1:]
	}
	*w = append(*w, sample{now, n})
	first := (*w)[0]
	if d := now.Sub(first.at); d >= 200*time.Millisecond {
		return float64(n-first.bytes) / d.Seconds()
	}
	return 0
}

func (m *meter) Write(b []byte) (int, error) {
	m.add(int64(len(b)), int64(len(b)), 0)
	return len(b), nil
}
func (m *meter) add(n, unique int64, saved int) {
	m.Lock()
	defer m.Unlock()
	if m.closed {
		return
	}
	m.done += n
	m.unique += unique
	m.saved += saved
	if time.Since(m.last) > 200*time.Millisecond || (n > 0 && m.done == m.total) {
		m.last = time.Now()
		m.e.emit(Event{Kind: "progress", TaskID: m.task, Direction: m.direction, Bytes: m.done, Total: m.total, Unique: m.unique, Saved: m.saved, Speed: m.rate.observe(m.last, m.done), Elapsed: max(time.Since(m.start), time.Microsecond)})
	}
}
