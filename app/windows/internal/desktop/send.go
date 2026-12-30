package desktop

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"minisend/packages/core"
	"minisend/packages/platform"
	"minisend/packages/transfer"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

func normalize(key string) string { return strings.ToLower(strings.ReplaceAll(key, ":", "")) }
func (c *Controller) remember(addr, name, key string) {
	key = normalize(key)
	if len(key) != 64 {
		return
	}
	if _, err := hex.DecodeString(key); err != nil {
		return
	}
	if v, ok := c.addresses[addr]; ok && v.Key == key && v.Online && v.Name == name {
		return
	}
	c.addresses[addr] = Peer{key, name, addr, true}
	c.rebuild()
}
func (c *Controller) rebuild() {
	byID := map[string]Peer{}
	for _, v := range c.addresses {
		if old, ok := byID[v.Key]; !ok || v.Online && !old.Online || v.Online == old.Online && v.Addr < old.Addr {
			byID[v.Key] = v
		}
	}
	list := []Peer{}
	for _, v := range byID {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Addr < list[j].Addr })
	c.State.Peers = list
	// An observed outage invalidates consent even if the device comes back
	// before the current transfer finishes.
	c.queue = slices.DeleteFunc(c.queue, func(j *job) bool {
		if p, ok := byID[j.peer.Key]; ok && p.Online {
			return false
		}
		j.card.apply(j.batch.Offline())
		j.card.Result = "目标离线"
		c.restore(j)
		c.record(&j.card, j.card.Result)
		return true
	})
	c.changed()
}
func (c *Controller) Refresh() {
	select {
	case c.refresh <- struct{}{}:
	default:
	}
}
func (c *Controller) discover(ctx context.Context, e *core.Engine) {
	ticker := time.NewTicker(6 * time.Second)
	defer ticker.Stop()
	var cancel context.CancelFunc
	reset := func() {
		if cancel != nil {
			cancel()
		}
		var sub context.Context
		sub, cancel = context.WithCancel(ctx)
		go func() { _ = e.Discover(sub) }()
	}
	reset()
	defer func() { cancel() }()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			if ticks%5 == 0 {
				reset()
			}
		case <-c.refresh:
			reset()
		}
		c.mu.Lock()
		var peers []Peer
		for _, v := range c.addresses {
			peers = append(peers, v)
		}
		c.mu.Unlock()
		slots := make(chan struct{}, 6)
		for _, v := range peers {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			go func() {
				defer func() { <-slots }()
				sub, stop := context.WithTimeout(ctx, 2500*time.Millisecond)
				defer stop()
				d, err := e.ProbePinned(sub, v.Addr, v.Key)
				online := err == nil && normalize(d.Fingerprint) == v.Key
				c.mu.Lock()
				defer c.mu.Unlock()
				if ctx.Err() == nil && c.addresses[v.Addr] == v && online != v.Online {
					v.Online = online
					c.addresses[v.Addr] = v
					c.rebuild()
				}
			}()
		}
	}
}
func (c *Controller) Connect(addr string) error {
	if net.ParseIP(addr) != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(core.Port))
	}
	host, port, err := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(port)
	if err != nil || net.ParseIP(host) == nil || n < 1 || n > 65535 {
		return errors.New("请输入 IP 或 IP:端口")
	}
	c.mu.Lock()
	e := c.engine
	c.mu.Unlock()
	if e == nil {
		return errors.New("监听未启动")
	}
	ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
	defer stop()
	d, err := e.Probe(ctx, addr)
	if err != nil {
		return err
	}
	key := normalize(d.Fingerprint)
	if len(key) != 64 {
		return errors.New("无效的设备指纹")
	}
	if _, err = e.ProbePinned(ctx, addr, key); err != nil {
		return err
	}
	if normalize(d.Fingerprint) == e.Identity().Fingerprint {
		return errors.New("不能连接本机")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remember(addr, d.Alias, d.Fingerprint)
	return nil
}
func (c *Controller) Select(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.State.Target = key
	c.changed()
}
func (c *Controller) Add(paths []string, key string) error {
	var items []Item
	for _, p := range paths {
		base, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		files, err := platform.Sources([]string{base})
		if err != nil {
			return err
		}
		for _, f := range files {
			path := filepath.Join(filepath.Dir(base), filepath.FromSlash(f.Name))
			_, stamp, err := transfer.Disk(path)
			if err != nil {
				return err
			}
			items = append(items, Item{path, f.Name, f.Size, stamp})
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{}
	for _, it := range c.State.Items {
		seen[strings.ToLower(it.Path)] = true
	}
	for _, it := range items {
		p := strings.ToLower(it.Path)
		if !seen[p] {
			c.State.Items = append(c.State.Items, it)
			seen[p] = true
		}
	}
	if key != "" {
		c.State.Target = key
	}
	c.changed()
	return nil
}

// Remove drops one file or the paths grouped under one folder in the UI.
func (c *Controller) Remove(paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := map[string]bool{}
	for _, p := range paths {
		ids[p] = true
	}
	var out []Item
	for _, it := range c.State.Items {
		if !ids[it.Path] {
			out = append(out, it)
		}
	}
	c.State.Items = out
	c.changed()
}

type job struct {
	peer    Peer
	items   []Item
	batch   *transfer.Batch
	card    Task
	unknown bool
}

func (c *Controller) Send(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &c.State
	if c.switching || key == "" || key != s.Target || c.engine == nil {
		return errors.New("无法发送，请重新确认")
	}
	var peer Peer
	for _, p := range s.Peers {
		if p.Key == key && p.Online {
			peer = p
		}
	}
	if !peer.Online {
		return errors.New("设备已离线，文件清单已保留")
	}
	if len(s.Items) == 0 {
		return errors.New("请添加文件")
	}
	var inputs []transfer.Input
	var total int64
	for _, f := range s.Items {
		inputs = append(inputs, transfer.Input{Name: f.Name, Size: f.Size, Stamp: f.stamp})
		total += f.Size
	}
	id := fmt.Sprintf("send-%d", time.Now().UnixNano())
	t := Task{ID: id, Record: Record{Direction: "send", Peer: peer.Name, Count: len(inputs), Total: total}}
	j := &job{peer: peer, items: s.Items, batch: transfer.New(inputs), card: t}
	s.Items = nil
	c.queue = append(c.queue, j)
	c.pump()
	return nil
}

func (c *Controller) Retry(id string, unknown bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.failed[id]
	if c.switching || c.engine == nil || j == nil || !j.card.Retryable {
		return errors.New("任务不可重发")
	}
	if !unknown && j.card.Unknown && !slices.ContainsFunc(j.card.Issues, func(i transfer.Issue) bool { return i.State == "failed" || i.State == "unsent" }) {
		return errors.New("请先确认结果未知的文件")
	}
	for _, p := range c.State.Peers {
		if p.Online && p.Key == j.peer.Key {
			j.peer = p
			break
		}
	}
	c.dismiss(id)
	j.unknown = unknown
	j.card.Retry = true
	c.queue = append(c.queue, j)
	c.pump()
	return nil
}
func (c *Controller) dismiss(id string) {
	delete(c.failed, id)
	c.State.Exceptions = slices.DeleteFunc(c.State.Exceptions, func(t Task) bool { return t.ID == id })
}
func (c *Controller) DismissTask(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dismiss(id)
	c.changed()
}
func (c *Controller) restore(j *job) {
	if c.failed == nil {
		c.failed = map[string]*job{}
	}
	j.card.Retry = false
	c.failed[j.card.ID] = j
	c.State.Exceptions = append(c.State.Exceptions, j.card)
}
func (c *Controller) Dequeue(id string, restore bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, j := range c.queue {
		if j.card.ID != id {
			continue
		}
		c.queue = slices.Delete(c.queue, i, i+1)
		if j.card.Retry {
			c.restore(j)
		} else if restore {
			seen := map[string]bool{}
			for _, f := range c.State.Items {
				seen[strings.ToLower(f.Path)] = true
			}
			for _, f := range j.items {
				if !seen[strings.ToLower(f.Path)] {
					c.State.Items = append(c.State.Items, f)
				}
			}
		}
		c.changed()
		return nil
	}
	return errors.New("任务已离开等待队列")
}

// Called under the controller lock. Only the running attempt owns the ledger.
func (c *Controller) pump() {
	c.changed()
	if c.switching || c.State.Send != nil || len(c.queue) == 0 {
		return
	}
	j := c.queue[0]
	c.queue = slices.Delete(c.queue, 0, 1)
	t := j.card
	t.Result = "校验设备"
	t.Issues = nil
	t.Message = ""
	t.Retryable = false
	t.attempt = fmt.Sprintf("%s-%d", t.ID, time.Now().UnixNano())
	t.baseBytes = t.Bytes
	t.baseSaved = t.Saved
	c.State.Send = &t
	limit := c.State.Config.Limit
	ctx, cancel := context.WithCancel(context.Background())
	c.cancelSend = cancel
	c.sends.Add(1)
	go func(e *core.Engine) {
		defer c.sends.Done()
		defer cancel()
		report := j.batch.Run(ctx, e, t.attempt, j.peer.Addr, j.peer.Key, limit, j.unknown, func(i int) (string, string, error) { return transfer.Disk(j.items[i].Path) })
		c.mu.Lock()
		defer c.mu.Unlock()
		t.apply(report)
		if report.Message == transfer.Offline.Error() {
			if v := c.addresses[j.peer.Addr]; v.Key == j.peer.Key {
				v.Online = false
				c.addresses[v.Addr] = v
				c.rebuild()
			}
		}
		if len(t.Issues) > 0 && (report.Status != "已取消" || t.Unknown || t.Retry) {
			j.card = t
			j.card.Result = report.Status
			c.restore(j)
		}
		c.finish(&t, report.Status)
		c.pump()
	}(c.engine)
}
func (t *Task) apply(r transfer.Report) {
	t.Saved = r.Saved
	t.Count = r.Count
	t.Total = r.Total
	t.Denied = r.Denied
	t.Bytes = r.Bytes
	t.Speed = 0
	t.File = ""
	t.Unknown = r.Unknown
	t.Retryable = r.Retryable
	t.Issues = r.Issues
	t.Message = r.Message
	t.Granted = r.Granted
}
