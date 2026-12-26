package desktop

import (
	"bytes"
	"minisend/core"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testController(t *testing.T) *Controller {
	t.Helper()
	c, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.localOnly = true
	cfg := c.State.Config
	cfg.Port = l.Addr().(*net.TCPAddr).Port
	cfg.Dir = t.TempDir()
	c.start(cfg, l)
	t.Cleanup(c.Close)
	return c
}
func await(t *testing.T, c *Controller, ready func(State) bool) State {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s := c.Snapshot()
		if ready(s) {
			return s
		}
	}
	t.Fatalf("timeout: %+v", c.Snapshot())
	return State{}
}
func send(t *testing.T, c, d *Controller) {
	t.Helper()
	key := d.engine.Identity().Fingerprint
	c.Select(key)
	if err := c.Send(key); err != nil {
		t.Fatal(err)
	}
}
func TestDuplexSelection(t *testing.T) {
	a, b := testController(t), testController(t)
	for _, p := range [][2]*Controller{{a, b}, {b, a}} {
		c, d := p[0], p[1]
		addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: d.State.Config.Port}
		if err := c.Connect(addr.String()); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "album")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"first.txt", "private.txt"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Add([]string{dir, dir}, ""); err != nil {
			t.Fatal(err)
		}
		if len(c.Snapshot().Items) != 2 {
			t.Fatal("duplicate files")
		}
	}
	send(t, a, b)
	send(t, b, a)
	both := func(s State) bool { return s.Offer != nil && s.Send != nil }
	sa, sb := await(t, a, both), await(t, b, both)
	if err := a.Decide("stale", nil, "", ""); err == nil {
		t.Fatal("stale reply accepted")
	}
	a.Cancel(sa.Receive.ID)
	dest := t.TempDir()
	if err := b.Decide(sb.Offer.ID, []string{sb.Offer.Files[0].ID}, dest, "rename"); err != nil {
		t.Fatal(err)
	}
	done := func(s State) bool { return s.Send == nil && s.Receive == nil }
	if left := await(t, a, done).Items; len(left) != 1 || left[0].Name != "album/private.txt" {
		t.Fatalf("expected only declined file, got %+v", left)
	}
	if left := await(t, b, done).Items; len(left) != 2 {
		t.Fatalf("cancelled send lost items: %+v", left)
	}
	data, err := os.ReadFile(filepath.Join(dest, "album", "first.txt"))
	if err != nil || string(data) != "first.txt" {
		t.Fatal(err, string(data))
	}
	if _, err := os.Stat(filepath.Join(dest, "album", "private.txt")); !os.IsNotExist(err) {
		t.Fatal("unselected file saved")
	}
	if b.Snapshot().Config.Dir == dest {
		t.Fatal("temporary directory persisted")
	}
	history, err := os.ReadFile(filepath.Join(b.dir, "history.json"))
	if err != nil || bytes.Contains(history, []byte("first.txt")) || bytes.Contains(history, []byte("private.txt")) {
		t.Fatal(err, string(history))
	}
	reopened, err := New(b.dir)
	if err != nil || len(reopened.Snapshot().History) != 2 {
		t.Fatal(err)
	}
	if err = reopened.Clear(-1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dest, "album", "first.txt")); err != nil {
		t.Fatal(err)
	}
}
func TestSendRemovesOnlyAcknowledgedQueueEntries(t *testing.T) {
	a, b := testController(t), testController(t)
	addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: b.Snapshot().Config.Port}
	if err := a.Connect(addr.String()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	add := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Add([]string{path}, ""); err != nil {
			t.Fatal(err)
		}
		return path
	}
	accept := func() []Item {
		s := await(t, b, func(s State) bool { return s.Offer != nil })
		var ids []string
		for _, f := range s.Offer.Files {
			ids = append(ids, f.ID)
		}
		if err := b.Decide(s.Offer.ID, ids, s.Config.Dir, "rename"); err != nil {
			t.Fatal(err)
		}
		return await(t, a, func(s State) bool { return s.Send == nil }).Items
	}
	path := add("single.txt")
	send(t, a, b)
	if left := accept(); len(left) != 0 {
		t.Fatalf("sent item still queued: %+v", left)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "single.txt" {
		t.Fatal("source changed", err)
	}

	add("sent.txt")
	held := add("held.txt")
	readded := add("again.txt")
	a.Edit([]string{held}, "uncheck")
	send(t, a, b)
	a.Edit([]string{readded}, "remove")
	add("again.txt")
	add("new.txt")
	left := accept()
	if len(left) != 3 || left[0].Checked || left[0].Path != held || left[1].Path != readded || left[2].Name != "new.txt" {
		t.Fatalf("unexpected queue: %+v", left)
	}
}

func TestConfigurationAndIdentity(t *testing.T) {
	c := testController(t)
	cfg := c.Snapshot().Config
	l, err := c.listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	bad := cfg
	bad.Port = l.Addr().(*net.TCPAddr).Port
	if c.Configure(bad) == nil || c.Snapshot().Config != cfg {
		t.Fatal("port collision changed settings")
	}
	cfg.Name = "Renamed"
	if err := c.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	if c.engine.Identity().Alias != cfg.Name {
		t.Fatal("name not applied")
	}
	addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.Port}
	f := filepath.Join(t.TempDir(), "pin.txt")
	if err := os.WriteFile(f, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	err = transmit(t.Context(), c.engine, Peer{Addr: addr.String(), Key: strings.Repeat("0", 64)}, "x", []Item{{Path: f, Name: "pin.txt", Checked: true, Size: 4}}, make(map[string]uint64))
	if err == nil || !strings.Contains(err.Error(), "身份") {
		t.Fatal(err)
	}
	if c.Snapshot().Offer != nil {
		t.Fatal("unexpected offer")
	}
}
func TestStaleProgress(t *testing.T) {
	c := &Controller{}
	c.State.Send = &Task{ID: "new"}
	c.event(core.Event{Kind: "progress", TaskID: "old", Direction: "send", Bytes: 99})
	if c.Snapshot().Send.Bytes != 0 {
		t.Fatal("stale progress")
	}
}

// Opt in only with a local LocalSend instance listening on its default port.
// No file list or content is submitted.
func TestLocalSendIdentity(t *testing.T) {
	if os.Getenv("MINISEND_CHECK_LOCALSEND") != "1" {
		t.Skip("requires local LocalSend")
	}
	c := testController(t)
	if err := c.Connect("127.0.0.1:53317"); err != nil {
		t.Fatal(err)
	}
	if peers := c.Snapshot().Peers; len(peers) != 1 || !peers[0].Online {
		t.Fatal("peer not registered")
	}
}
func TestRevisionGuard(t *testing.T) {
	c := testController(t)
	c.mu.Lock()
	c.finish(&Task{Record: Record{Direction: "receive", Peer: "a"}}, "已完成")
	c.mu.Unlock()
	first := c.Snapshot().History[0].When.Format(time.RFC3339Nano)
	if c.Clear(0, "stale") == nil {
		t.Fatal("stale click deleted a newer record")
	}
	if err := c.Clear(0, first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Updates():
	default:
		t.Fatal("missing change event")
	}
}
func TestLoopbackOnly(t *testing.T) {
	c := &Controller{localOnly: true}
	l, err := c.listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Fatal("test listener escaped loopback")
	}
}
