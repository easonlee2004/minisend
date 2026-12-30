package desktop

import (
	"strconv"

	"bytes"
	"minisend/packages/core"
	"minisend/packages/transfer"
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
		for _, name := range []string{"first.txt", "private.txt", "removed.txt"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Add([]string{dir, dir}, ""); err != nil {
			t.Fatal(err)
		}
		if len(c.Snapshot().Items) != 3 {
			t.Fatal("duplicate files")
		}
		removed := filepath.Join(dir, "removed.txt")
		c.Remove([]string{removed})
		if _, err := os.Stat(removed); err != nil {
			t.Fatal(err)
		}
		if err := c.Add([]string{removed}, ""); err != nil || len(c.Snapshot().Items) != 3 {
			t.Fatal("re-add failed", err)
		}
		c.Remove([]string{removed})
	}
	send(t, a, b)
	send(t, b, a)
	both := func(s State) bool { return s.Offer != nil && s.Send != nil }
	sa, sb := await(t, a, both), await(t, b, both)
	for _, offer := range []*Offer{sa.Offer, sb.Offer} {
		if len(offer.Files) != 2 || offer.Files[1].Name != "album/private.txt" {
			t.Fatal(offer.Files)
		}
	}
	if err := a.Decide("stale", nil, "", ""); err == nil {
		t.Fatal("stale reply accepted")
	}
	a.Cancel(sa.Receive.ID)
	dest := t.TempDir()
	if err := b.Decide(sb.Offer.ID, []string{sb.Offer.Files[0].ID}, dest, "rename"); err != nil {
		t.Fatal(err)
	}
	done := func(s State) bool { return s.Send == nil && s.Receive == nil }
	await(t, a, done)
	await(t, b, done)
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
	report := transfer.New([]transfer.Input{{Name: "pin.txt", Size: 4}}).Run(t.Context(), c.engine, "x", addr.String(), strings.Repeat("0", 64), 0, false, func(int) (string, string, error) { return transfer.Disk(f) })
	if !strings.Contains(report.Message, "身份") {
		t.Fatal(report)
	}
	if c.Snapshot().Offer != nil {
		t.Fatal("unexpected offer")
	}
}
func TestSkippedReceiveReleasesSlot(t *testing.T) {
	c := testController(t)
	c.event(core.Event{Kind: "request", TaskID: "skip", Direction: "receive"})
	c.event(core.Event{Kind: "skipped", TaskID: "skip", Direction: "receive"})
	s := c.Snapshot()
	if s.Receive != nil || s.Offer != nil || len(s.History) != 1 || s.History[0].Result != "已跳过" {
		t.Fatal("skipped receive was not finalized")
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

func TestQueueAndRetry(t *testing.T) {
	a, b := testController(t), testController(t)
	addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: b.State.Config.Port}
	if err := a.Connect(addr.String()); err != nil {
		t.Fatal(err)
	}
	add := func(name string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.Add([]string{path}, ""); err != nil {
			t.Fatal(err)
		}
		return path
	}
	add("first")
	send(t, a, b)
	offer := func() *Offer { return await(t, b, func(s State) bool { return s.Offer != nil }).Offer }
	first := offer()
	add("second")
	send(t, a, b)
	s := a.Snapshot()
	if len(s.Queue) != 1 || len(s.Items) != 0 {
		t.Fatal(s)
	}
	add("third")
	if err := a.Dequeue(s.Queue[0].ID, true); err != nil || len(a.Snapshot().Items) != 2 {
		t.Fatal(err)
	}
	send(t, a, b)
	if err := b.Decide(first.ID, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	second := offer()
	s = await(t, a, func(s State) bool { return len(s.Exceptions) == 1 })
	id := s.Exceptions[0].ID
	if err := a.Retry(id, false); err != nil {
		t.Fatal(err)
	}
	if a.Retry(id, false) == nil {
		t.Fatal("duplicate retry")
	}
	if err := a.Dequeue(id, false); err != nil || len(a.Snapshot().Exceptions) != 1 {
		t.Fatal(err)
	}
	if err := a.Retry(id, false); err != nil {
		t.Fatal(err)
	}
	if err := b.Decide(second.ID, []string{second.Files[0].ID}, b.State.Config.Dir, "rename"); err != nil {
		t.Fatal(err)
	}
	third := offer()
	if len(third.Files) != 1 || third.Files[0].Name != "first" {
		t.Fatal(third)
	}
	if err := b.Decide(third.ID, []string{third.Files[0].ID}, b.State.Config.Dir, "rename"); err != nil {
		t.Fatal(err)
	}
	s = await(t, a, func(s State) bool { return s.Send == nil })
	if len(s.Exceptions) != 0 || len(s.History) != 2 || s.History[0].TaskID != id || s.History[0].Saved != 1 || s.History[1].Denied != 1 {
		t.Fatal(s)
	}
}

func TestOfflineQueueRequiresFreshConsent(t *testing.T) {
	c := testController(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remember("old", "A", strings.Repeat("a", 64))
	c.remember("next", "B", strings.Repeat("b", 64))
	for _, addr := range []string{"old", "next"} {
		c.queue = append(c.queue, &job{peer: c.addresses[addr], batch: transfer.New([]transfer.Input{{Name: "file", Size: 1}}), card: Task{ID: addr, Record: Record{Direction: "send"}}})
	}
	c.remember("old", "replacement", strings.Repeat("c", 64))
	c.remember("old", "A", strings.Repeat("a", 64))
	if len(c.queue) != 1 || c.queue[0].card.ID != "next" || len(c.State.Exceptions) != 1 || !c.State.Exceptions[0].Retryable || c.State.Exceptions[0].ID != "old" {
		t.Fatal(c.State)
	}
}

func TestSharedProgress(t *testing.T) {
	data, err := os.ReadFile("../../../../packages/transfer/testdata/progress.csv")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n")[1:] {
		var x []int
		for _, f := range strings.Split(strings.TrimSpace(line), ",") {
			n, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			x = append(x, n)
		}
		task := &Task{ID: "a", Record: Record{Count: x[0]}}
		c := Controller{State: State{Send: task}}
		grant := func(count, size int) {
			c.event(core.Event{Direction: "send", TaskID: "a", Kind: "granted", Count: count, Total: int64(size)})
		}
		grant(x[1], x[2])
		task.baseBytes = int64(x[3])
		task.baseSaved = x[4]
		grant(x[5], x[6])
		c.event(core.Event{Direction: "send", TaskID: "a", Kind: "progress", Unique: int64(x[7]), Saved: x[8]})
		if task.Bytes != int64(x[9]) || task.Saved != x[10] || task.Denied != x[11] || task.Total != int64(x[2]) || task.Count != x[1] {
			t.Fatal(line, task)
		}
	}
}

func TestExitDropsQueue(t *testing.T) {
	c := testController(t)
	cfg := c.Snapshot().Config
	for _, value := range []int{-1, 33, 1, 32, 0} {
		cfg.Limit = value
		err := c.Configure(cfg)
		if (err == nil) != (value >= 0 && value <= 32) {
			t.Fatal(value, err)
		}
	}
	c.mu.Lock()
	c.queue = []*job{{card: Task{ID: "pending"}}}
	c.mu.Unlock()
	c.Close()
	if len(c.Snapshot().Queue) != 0 {
		t.Fatal("queue survived exit")
	}
	restarted, err := New(c.dir)
	if err != nil || len(restarted.Snapshot().Queue) != 0 {
		t.Fatal(err)
	}
}
