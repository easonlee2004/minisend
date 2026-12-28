package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"minisend/packages/core"
	"minisend/packages/platform"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReceivePartial(t *testing.T) {
	final := make(chan *core.Result, 3)
	var previous atomic.Int64
	p := setupObserved(t, "overwrite", true, func(e core.Event) {
		if e.Kind == "progress" && (e.Bytes > e.Total || previous.Swap(e.Bytes) > e.Bytes) {
			t.Error("invalid progress", e.Bytes, e.Total)
		}
		if e.Result != nil {
			if e.Kind != e.Result.Kind {
				t.Error("inconsistent terminal event")
			}
			final <- e.Result
		}
	})
	bad := source("bad", "corrupt")
	bad.SHA = strings.Repeat("0", 64)
	r := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{bad, source("other", strings.Repeat("x", 128<<10))}})
	select {
	case got := <-final:
		if got.Kind != "partial" || got.Saved != 1 || r.Kind != got.Kind || len(got.Files) != 2 || len(final) != 0 {
			t.Fatal(got, r)
		}
	case <-time.After(time.Second):
		t.Fatal("missing final result")
	}
}

func TestIsolatedFailure(t *testing.T) {
	p := setup(t, "overwrite", true)
	bad := source("bad", "invalid")
	bad.SHA = strings.Repeat("0", 64)
	missing := source("missing", "")
	missing.Open = func() (io.ReadCloser, error) { return nil, os.ErrNotExist }
	for _, limit := range []int{1, 3} {
		files := []core.Source{bad, source("after", "ok"), missing, source("last", "end")}
		r := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: files, MaxSendConcurrency: limit})
		if r.Err == nil || r.Kind != "partial" || r.Saved != 2 || len(r.Files) != 4 {
			t.Fatal(r)
		}
		for i, state := range []core.FileState{core.Failed, core.Saved, core.Failed, core.Saved} {
			if r.Files[i].State != state {
				t.Fatal(r)
			}
		}
		entries, err := os.ReadDir(p.dir)
		if err != nil || len(entries) != 2 {
			t.Fatal(entries, err)
		}
		for name, want := range map[string]string{"after": "ok", "last": "end"} {
			data, err := os.ReadFile(filepath.Join(p.dir, name))
			if err != nil || string(data) != want {
				t.Fatal(name, err)
			}
		}
	}
}

// The peer saves the body, then drops the response. A different file is
// declined, and a session error leaves the last authorized file unsent.
func TestLostResponse(t *testing.T) {
	var uploads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "prepare-upload":
			var offer struct{ Files map[string]core.File }
			if err := json.NewDecoder(r.Body).Decode(&offer); err != nil {
				t.Error(err)
				return
			}
			tokens := map[string]string{}
			for id, f := range offer.Files {
				if f.Name != "declined" {
					tokens[id] = f.Name
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"sessionId": "batch", "files": tokens})
		case "upload":
			uploads.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != "x" {
				t.Error("body", err)
			}
			if r.URL.Query().Get("token") == "lost" {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
				return
			}
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	cert, err := platform.Identity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := core.New("test", 0, cert, nil, nil)
	r := engine.Send(t.Context(), core.Transfer{Target: server.Listener.Addr().String(), MaxSendConcurrency: 1, Files: []core.Source{source("lost", "x"), source("declined", "x"), source("denied", "x"), source("left", "x")}})
	if uploads.Load() != 2 || len(r.Files) != 4 {
		t.Fatal(r)
	}
	for i, want := range []core.FileState{core.Unknown, core.NotGranted, core.Failed, core.Unsent} {
		if r.Files[i].State != want {
			t.Fatal(r)
		}
	}
	resolve := func(f core.File) (core.Source, error) { return source(f.Name, "x"), nil }
	for _, include := range []bool{false, true} {
		batch, err := r.Resend(include, resolve)
		if err != nil || len(batch) != 2+map[bool]int{true: 1}[include] || batch[len(batch)-1].Name != "left" || batch[len(batch)-2].Name != "denied" {
			t.Fatal(batch, err)
		}
	}
	r.Release()
	if batch, _ := r.Resend(true, resolve); len(batch) > 0 {
		t.Fatal(batch)
	}
}

func TestSendSlotCancel(t *testing.T) {
	p := setup(t, "overwrite", true)
	entered := make(chan struct{})
	resume := make(chan struct{})
	f := source("block", "x")
	open := f.Open
	f.Open = func() (io.ReadCloser, error) { close(entered); <-resume; return open() }
	req := core.Transfer{TaskID: "out", Target: p.addr, Files: []core.Source{f}}
	done := make(chan core.Result, 1)
	go func() { done <- p.sender.Send(p.ctx, req) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	if r := p.sender.Send(p.ctx, req); r.Kind != "busy" {
		t.Error(r)
	}
	p.sender.CancelSend("out")
	close(resume)
	if r := <-done; !errors.Is(r.Err, context.Canceled) || r.Kind != "cancelled" {
		t.Fatal(r)
	}
	req.Files = []core.Source{source("next", "y")}
	if r := p.sender.Send(p.ctx, req); r.Err != nil {
		t.Fatal(r)
	}
}
