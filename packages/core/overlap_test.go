package core

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type discardStore struct{}
type discardFile struct{ io.Writer }

func (discardStore) Skip(string) (bool, error)      { return false, nil }
func (discardStore) Create(string) (Pending, error) { return discardFile{io.Discard}, nil }
func (discardFile) Commit() error                   { return nil }
func (discardFile) Abort()                          {}

func TestOverlap(t *testing.T) {
	started := make(chan struct{})
	var finals []Event
	e := &Engine{emit: func(v Event) {
		if v.Kind == "receiving" && v.Name == "a" {
			close(started)
		}
		if v.Kind == "completed" {
			finals = append(finals, v)
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &session{ctx: ctx, stop: cancel, peer: "192.0.2.1", store: discardStore{}, g: grant{"s", map[string]string{"a": "1", "b": "2"}}, files: map[string]File{"a": {ID: "a", Name: "a", Size: 1}, "b": {ID: "b", Name: "b", Size: 1}}, m: &meter{e: e, start: time.Now(), total: 2}}
	e.active = s
	e.arm(s)
	upload := func(query string, body io.Reader) int {
		w := httptest.NewRecorder()
		e.upload(w, httptest.NewRequest("POST", "/upload?sessionId=s&fileId="+query, body))
		return w.Code
	}
	rd, wr := io.Pipe()
	defer wr.Close()
	done := make(chan int, 1)
	go func() { done <- upload("a&token=1", rd) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first upload blocked")
	}
	if status := upload("b&token=2", strings.NewReader("b")); status != 200 {
		t.Fatal(status)
	}
	if status := upload("b&token=2", strings.NewReader("b")); status != 403 {
		t.Fatal(status)
	}
	wr.Write([]byte("a"))
	wr.Close()
	if <-done != 200 || len(finals) != 1 || finals[0].Count != 2 || finals[0].Result.Saved != 2 || e.active != nil {
		t.Fatal(finals)
	}
}
