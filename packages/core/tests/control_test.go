package core_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"minisend/packages/core"
	"minisend/packages/platform"
)

// net.Pipe keeps both sides of the TLS handshake on synctest's virtual clock.
type pipeListener struct {
	conn   net.Conn
	closed chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		c := l.conn
		l.conn = nil
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}
func (l *pipeListener) Close() error   { close(l.closed); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestWaitingDeadline(t *testing.T) {
	cert, err := platform.Identity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := make(chan core.Event, 2)
		engine := core.New("receiver", core.Port, cert, platform.ValidateOnly{}, func(e core.Event) {
			if e.Kind == "request" {
				// Approval replaces the original deadline after one virtual minute.
				time.Sleep(time.Minute)
				e.Reply <- true
			}
			if e.Result != nil {
				events <- e
			}
		})
		server, client := net.Pipe()
		defer client.Close()
		listener := &pipeListener{server, make(chan struct{})}
		go func() {
			if err := engine.Serve(ctx, listener); err != nil {
				t.Error(err)
			}
		}()
		transport := &http.Transport{
			DialContext:     func(context.Context, string, string) (net.Conn, error) { return client, nil },
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
		defer transport.CloseIdleConnections()
		c := http.Client{Transport: transport}
		resp, err := c.Post("https://test/api/localsend/v2/prepare-upload", "application/json", strings.NewReader(`{"files":{"a":{"id":"a","fileName":"a","size":1}}}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status)
		}
		time.Sleep(90 * time.Second)
		synctest.Wait()
		if len(events) > 0 {
			t.Fatal("stale timer fired")
		}
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if len(events) != 1 || (<-events).Kind != "timeout" {
			t.Fatal("expected exactly one timeout after the renewed deadline")
		}
	})
}

func TestAdaptiveLimit(t *testing.T) {
	p := setup(t, "overwrite", true)
	for _, limit := range []int{1, 2, 4} {
		var active, peak atomic.Int32
		var files []core.Source
		for i := 0; i < limit*5; i++ {
			f := source(string(rune('a'+i)), "body")
			open := f.Open
			f.Open = func() (io.ReadCloser, error) {
				n := active.Add(1)
				for prev := peak.Load(); prev < n && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
				}
				// Increase throughput after the first window so the adaptive
				// scheduler has room to grow from two to four open sources.
				if limit > 2 && i < 4 {
					time.Sleep(150 * time.Millisecond)
				} else {
					time.Sleep(55 * time.Millisecond)
				}
				active.Add(-1)
				return open()
			}
			files = append(files, f)
		}
		r := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: files, MaxSendConcurrency: limit})
		if r.Err != nil || int(peak.Load()) != limit || active.Load() != 0 || r.Saved != len(files) {
			t.Fatalf("limit %d, peak %d, saved %d, err %v", limit, peak.Load(), r.Saved, r.Err)
		}
	}
}
