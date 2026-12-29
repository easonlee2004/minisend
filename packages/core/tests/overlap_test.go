package core_test

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"minisend/packages/core"
)

func TestOverlap(t *testing.T) {
	started := make(chan struct{})
	finals := make(chan core.Event, 3)
	p := setupObserved(t, "overwrite", true, func(v core.Event) {
		if v.Kind == "receiving" && v.Name == "a" {
			close(started)
		}
		if v.Result != nil {
			finals <- v
		}
	})
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	base := "https://" + p.addr + "/api/localsend/v2/"
	resp, err := c.Post(base+"prepare-upload", "application/json", strings.NewReader(`{"files":{"a":{"id":"a","fileName":"a","size":1},"b":{"id":"b","fileName":"b","size":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		SessionID string
		Files     map[string]string
	}
	err = json.NewDecoder(resp.Body).Decode(&g)
	resp.Body.Close()
	if err != nil || len(g.Files) != 2 {
		t.Fatal(g, err)
	}
	upload := func(id string, body io.Reader) int {
		url := base + "upload?sessionId=" + g.SessionID + "&fileId=" + id + "&token=" + g.Files[id]
		res, err := c.Post(url, "application/octet-stream", body)
		if err != nil {
			t.Error(err)
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	rd, wr := io.Pipe()
	defer wr.Close()
	done := make(chan int, 1)
	go func() { done <- upload("a", rd) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first upload blocked")
	}
	if status := upload("b", strings.NewReader("b")); status != 200 {
		t.Fatal(status)
	}
	if status := upload("b", strings.NewReader("b")); status != 403 {
		t.Fatal(status)
	}
	wr.Write([]byte("a"))
	wr.Close()
	if status := <-done; status != 200 {
		t.Fatal(status)
	}
	if len(finals) != 1 {
		t.Fatal("expected one terminal event")
	}
	final := <-finals
	if final.Kind != "completed" || final.Count != 2 || final.Result.Saved != 2 {
		t.Fatal(final)
	}
	next := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{source("next", "ok")}})
	if next.Err != nil {
		t.Fatal(next.Err)
	}
}
