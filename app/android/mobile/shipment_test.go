package mobile

import (
	"context"
	"minisend/packages/platform"
	"minisend/packages/transfer"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"encoding/json"
	"minisend/packages/core"
	"testing"
)

type capture struct{ data string }

func (c *capture) OnEvent(s string) { c.data = s }
func TestReport(t *testing.T) {
	c := &capture{}
	n := Node{listener: c}
	n.emit(core.Event{Direction: "receive", Kind: "partial", Result: &core.Result{Files: []core.FileResult{{File: core.File{Name: "a/x"}, State: core.Failed, Reason: "full"}, {State: core.Saved}}}})
	var e struct {
		Report struct {
			Saved  int
			Issues []struct{ Name, Reason string }
		}
	}
	if json.Unmarshal([]byte(c.data), &e) != nil || e.Report.Saved != 1 || len(e.Report.Issues) != 1 || e.Report.Issues[0].Name != "a/x" || e.Report.Issues[0].Reason != "full" {
		t.Fatal(c.data)
	}
}

type stageFiles []string

func (s stageFiles) Stage(i int) (string, error) {
	path, stamp, err := transfer.Disk(s[i])
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]string{"Path": path, "Stamp": stamp})
	return string(b), err
}
func TestShipmentRoundTrip(t *testing.T) {
	cert, err := platform.Identity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	folder, err := platform.OpenFolder(dst, "rename")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	var offers atomic.Int32
	receiver := core.New("desktop", 0, cert, folder, func(e core.Event) {
		if e.Kind == "request" {
			e.Reply <- (offers.Add(1) > 1)
		}
	})
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); receiver.Serve(ctx, l) }()
	defer func() { stop(); <-done }()
	senderCert, err := platform.Identity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := Node{ctx: ctx, engine: core.NewMobile("phone", 0, senderCert, nil, nil)}
	batch, err := NewShipment(`[{"Name":"folder/a","Size":1},{"Name":"folder/b","Size":1}]`)
	if err != nil {
		t.Fatal(err)
	}
	files := stageFiles{filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")}
	for _, path := range files {
		if err := os.WriteFile(path, []byte("!"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id string) transfer.Report {
		data, err := batch.Run(&n, id, l.Addr().String(), receiver.Identity().Fingerprint, 1, false, files)
		var r transfer.Report
		if err != nil || json.Unmarshal([]byte(data), &r) != nil {
			t.Fatal(err, data)
		}
		return r
	}
	if r := run("first"); !r.Retryable || r.Saved != 0 {
		t.Fatal(r)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if r := run("retry"); r.Saved != 1 || len(r.Issues) != 1 || r.Issues[0].Name != "folder/a" || r.Retryable {
		t.Fatal(r)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "folder", "b")); err != nil || string(data) != "!" {
		t.Fatal(err)
	}
	if r := run("empty"); offers.Load() != 2 || r.Saved != 1 {
		t.Fatal(r, offers.Load())
	}
}
