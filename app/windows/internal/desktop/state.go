// Package desktop owns application state independently of any window.
package desktop

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"minisend/packages/core"
	"minisend/packages/platform"
	"minisend/packages/transfer"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Name, Dir, Policy, Theme, Notify, View string
	Port, Limit                            int
	Exit                                   bool
}
type Record struct {
	Direction, Peer, Result string
	TaskID                  string
	Saved, Denied           int
	When                    time.Time
	Count                   int
	Total                   int64
}
type Task struct {
	Record
	ID, File                           string
	Bytes                              int64
	Speed                              float64
	Remaining, Updated                 int64
	Retry, Retryable, Unknown, Granted bool
	Issues                             []transfer.Issue
	Message                            string
	attempt                            string
	baseBytes                          int64
	baseSaved                          int
}
type Offer struct {
	ID, Peer string
	Files    []core.File
}
type Peer struct {
	Key, Name, Addr string
	Online          bool
}
type Item struct {
	Path, Name string
	Size       int64
	stamp      string
}
type State struct {
	Version           uint64
	Config            Config
	History           []Record
	Peers             []Peer
	Target, Problem   string
	Items             []Item
	Offer             *Offer
	Send, Receive     *Task
	Queue, Exceptions []Task
}
type Controller struct {
	mu         sync.Mutex
	updates    chan struct{}
	State      State
	dir        string
	cert       tls.Certificate
	engine     *core.Engine
	stop       context.CancelFunc
	served     chan struct{}
	cancelSend context.CancelFunc
	decision   chan<- core.Decision
	addresses  map[string]Peer
	refresh    chan struct{}
	serial     sync.Mutex
	switching  bool
	sends      sync.WaitGroup
	localOnly  bool
	queue      []*job
	failed     map[string]*job
}

func New(dir string) (*Controller, error) {
	cert, err := platform.Identity(dir)
	if err != nil {
		return nil, err
	}
	name, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	c := &Controller{updates: make(chan struct{}, 1), dir: dir, cert: cert, addresses: map[string]Peer{}, refresh: make(chan struct{}, 1)}
	c.State.Config = Config{Name: name, Port: core.Port, Dir: filepath.Join(home, "Downloads", "MiniSend"), Policy: "rename", Theme: "system", Notify: "both", View: "grid"}
	for file, target := range map[string]any{"settings": &c.State.Config, "history": &c.State.History} {
		b, err := os.ReadFile(filepath.Join(dir, file+".json"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, target); err != nil {
			return nil, err
		}
	}
	return c, nil
}
func (c *Controller) save(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	path := filepath.Join(c.dir, file+".json")
	if err = os.WriteFile(path+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
func (c *Controller) Snapshot() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.State
	s.Exceptions = append([]Task{}, s.Exceptions...)
	s.Queue = []Task{}
	for _, j := range c.queue {
		t := j.card
		t.Result = "等待发送"
		if t.Retry {
			t.Result = "等待重发"
		}
		t.Issues = nil
		t.Retryable = false
		t.Message = ""
		s.Queue = append(s.Queue, t)
	}
	if s.Send != nil {
		v := *s.Send
		s.Send = &v
	}
	if s.Receive != nil {
		v := *s.Receive
		s.Receive = &v
	}
	s.Items = append([]Item{}, s.Items...)
	return s
}

// Updates coalesces changes until the desktop adapter reads the latest snapshot.
func (c *Controller) Updates() <-chan struct{} { return c.updates }
func (c *Controller) changed() {
	c.State.Version++
	select {
	case c.updates <- struct{}{}:
	default:
	}
}
func (c *Controller) Problem(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.State.Problem = ""
	if err != nil {
		c.State.Problem = err.Error()
	}
	c.changed()
}
func (c *Controller) Clear(index int, when string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.State.History
	if index < 0 {
		h = nil
	} else if index < len(h) && h[index].When.Format(time.RFC3339Nano) == when {
		h = append(append([]Record{}, h[:index]...), h[index+1:]...)
	} else {
		return errors.New("记录已变化")
	}
	if err := c.save("history", h); err != nil {
		return err
	}
	c.State.History = h
	c.changed()
	return nil
}
func (c *Controller) finish(t *Task, result string) {
	r := t.Record
	r.When = time.Now()
	r.Result = result
	r.TaskID = t.ID
	history := []Record{r}
	for _, old := range c.State.History {
		if t.ID == "" || old.TaskID != t.ID || old.Direction != r.Direction {
			history = append(history, old)
		}
	}
	c.State.History = history
	if r.Direction == "receive" && (result == "失败" || result == "部分完成" || result == "超时" || result == "对方已取消") {
		t.Record = r
		c.State.Exceptions = append(c.State.Exceptions, *t)
	}
	if err := c.save("history", c.State.History); err != nil {
		c.State.Problem = err.Error()
	}
	if r.Direction == "send" {
		c.State.Send = nil
		c.cancelSend = nil
	} else {
		c.State.Receive = nil
		c.State.Offer = nil
		c.decision = nil
	}
	c.changed()
}
func (c *Controller) event(v core.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &c.State
	switch v.Kind {
	case "device":
		c.remember(v.Peer, v.Name, v.Fingerprint)
		return
	case "request":
		if c.switching || s.Receive != nil {
			v.Reply <- false
			return
		}
		sort.Slice(v.Files, func(i, j int) bool { return v.Files[i].Name < v.Files[j].Name })
		s.Offer = &Offer{v.TaskID, v.Peer, v.Files}
		c.decision = v.Decide
		s.Receive = &Task{ID: v.TaskID, Record: Record{Peer: v.Alias, Count: v.Count, Total: v.Total, Direction: "receive", Result: "等待确认"}}
	}
	t := s.Receive
	if v.Direction == "send" {
		t = s.Send
	}
	if t == nil || (t.attempt != "" && t.attempt != v.TaskID) || (t.attempt == "" && t.ID != v.TaskID) {
		return
	}
	if v.Result != nil && v.Direction == "receive" {
		report := transfer.Receive(v.Result)
		if len(v.Result.Files) > 0 {
			t.apply(report)
		}
		result := map[string]string{"completed": "已完成", "failed": "失败", "timeout": "超时", "cancelled": "已取消", "partial": "部分完成", "skipped": "已跳过"}[v.Kind]
		if v.Kind == "cancelled" && v.Origin == "remote" {
			result = "对方已取消"
		}
		if v.Count > 0 && v.Kind != "completed" {
			result = "部分完成"
		}
		c.finish(t, result)
		return
	}
	switch v.Kind {
	case "error":
		s.Problem = v.Name
	case "waiting":
		t.Result = "等待对方确认"
	case "granted":
		if !t.Granted {
			t.Denied = max(0, t.Count-v.Count)
			t.Count = v.Count
			t.Total = v.Total
			t.Granted = true
		}
		t.Result = "传输中"
	case "progress":
		t.Bytes = t.baseBytes + v.Unique
		t.Saved = t.baseSaved + v.Saved
		t.Speed = v.Speed
		t.Remaining = max(0, v.Total-v.Bytes)
		t.Updated = time.Now().UnixMilli()
	case "sending", "receiving":
		t.File = v.Name
		t.Result = "传输中"
	case "completed", "timeout", "failed", "cancelled":
		if v.Direction == "receive" {
			result := map[string]string{"completed": "已完成", "failed": "失败", "timeout": "超时", "cancelled": "已取消"}[v.Kind]
			if v.Kind != "completed" && v.Count > 0 {
				result = "部分完成"
			}
			c.finish(t, result)
		}
	case "partial":
		if v.Direction == "receive" {
			c.finish(t, "部分完成")
		} else {
			t.Result = "部分完成"
		}
	case "skipped":
		if v.Direction == "receive" {
			c.finish(t, "已跳过")
		} else {
			t.Result = "已跳过"
		}
	}
	c.changed()
}
func (c *Controller) Decide(id string, ids []string, dir, policy string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &c.State
	if s.Offer == nil || s.Offer.ID != id || c.decision == nil {
		return errors.New("请求已失效")
	}
	d := core.Decision{IDs: map[string]bool{}}
	for _, k := range ids {
		d.IDs[k] = true
	}
	if len(ids) > 0 {
		if !filepath.IsAbs(dir) {
			return errors.New("请选择绝对路径")
		}
		f, err := platform.OpenFolder(dir, policy)
		if err != nil {
			return err
		}
		defer f.Close()
		for _, v := range s.Offer.Files {
			if d.IDs[v.ID] {
				skip, err := f.Skip(v.Name)
				if err != nil {
					return err
				}
				if skip {
					delete(d.IDs, v.ID)
				}
			}
		}
		if len(d.IDs) == 0 {
			return errors.New("没有可接收文件，请更改重名策略")
		}
		d.Open = func() (core.Storage, io.Closer, error) { f, err := platform.OpenFolder(dir, policy); return f, f, err }
	}
	c.decision <- d
	c.decision = nil
	s.Offer = nil
	c.changed()
	return nil
}
func (c *Controller) Cancel(id string) {
	c.mu.Lock()
	if c.State.Send != nil && c.State.Send.ID == id {
		c.cancelSend()
	}
	e := c.engine
	recv := c.State.Receive != nil && c.State.Receive.ID == id
	c.mu.Unlock()
	if recv {
		e.CancelTask(id)
	}
}

// StartDesktop lets the stock LocalSend client coexist on the first launch.
// A user-configured port is never changed silently.
func (c *Controller) StartDesktop() error {
	err := c.Start()
	if err == nil {
		return nil
	}
	if _, stat := os.Stat(filepath.Join(c.dir, "settings.json")); !os.IsNotExist(stat) {
		return err
	}
	l, fallback := c.listen(0)
	if fallback != nil {
		return err
	}
	cfg := c.Snapshot().Config
	cfg.Port = l.Addr().(*net.TCPAddr).Port
	c.start(cfg, l)
	c.Problem(fmt.Errorf("默认端口不可用，本次监听 %d。可在设置中修改端口", cfg.Port))
	return nil
}
func (c *Controller) listen(port int) (net.Listener, error) {
	host := ""
	if c.localOnly {
		host = "127.0.0.1"
	}
	return net.Listen("tcp4", fmt.Sprintf("%s:%d", host, port))
}
func (c *Controller) Start() error {
	cfg := c.Snapshot().Config
	l, err := c.listen(cfg.Port)
	if err != nil {
		return err
	}
	c.start(cfg, l)
	return nil
}
func (c *Controller) start(cfg Config, l net.Listener) {
	ctx, cancel := context.WithCancel(context.Background())
	e := core.New(cfg.Name, cfg.Port, c.cert, platform.ValidateOnly{}, c.event)
	done := make(chan struct{})
	c.mu.Lock()
	c.engine = e
	c.switching = false
	c.stop = cancel
	c.served = done
	c.State.Config = cfg
	c.changed()
	c.mu.Unlock()
	go func() {
		defer close(done)
		if err := e.Serve(ctx, l); err != nil {
			c.Problem(err)
		}
	}()
	if !c.localOnly {
		go c.discover(ctx, e)
	}
}
func (c *Controller) Close() {
	c.mu.Lock()
	c.switching = true
	c.queue = nil
	stop, done := c.stop, c.served
	if c.cancelSend != nil {
		c.cancelSend()
	}
	c.mu.Unlock()
	c.sends.Wait()
	if stop != nil {
		stop()
		<-done
	}
}
func (c *Controller) Configure(cfg Config) error {
	c.serial.Lock()
	defer c.serial.Unlock()
	cfg.Name = strings.TrimSpace(cfg.Name)
	if cfg.Limit < 0 || cfg.Limit > 32 {
		return errors.New("并发上限应为 1 至 32")
	}
	if cfg.Name == "" || cfg.Port < 1 || cfg.Port > 65535 || !filepath.IsAbs(cfg.Dir) {
		return errors.New("请检查名称、目录和端口")
	}
	old := c.Snapshot()
	if old.Config.Dir != cfg.Dir {
		f, err := platform.OpenFolder(cfg.Dir, cfg.Policy)
		if err != nil {
			return err
		}
		f.Close()
		tmp, err := os.CreateTemp(cfg.Dir, ".minisend-*")
		if err != nil {
			return err
		}
		tmp.Close()
		os.Remove(tmp.Name())
	}
	c.mu.Lock()
	restart := old.Config.Name != cfg.Name || old.Config.Port != cfg.Port || c.engine == nil
	if restart && (c.State.Send != nil || c.State.Receive != nil) {
		c.mu.Unlock()
		return errors.New("请在传输结束后应用名称或端口")
	}
	c.switching = restart
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.switching = false; c.mu.Unlock() }()
	var l net.Listener
	var err error
	if restart {
		if old.Config.Port == cfg.Port {
			c.Close()
		}
		l, err = c.listen(cfg.Port)
		if err != nil {
			if old.Config.Port == cfg.Port {
				_ = c.Start()
			}
			return err
		}
	}
	if err = c.save("settings", cfg); err != nil {
		if l != nil {
			l.Close()
			if old.Config.Port == cfg.Port {
				_ = c.Start()
			}
		}
		return err
	}
	if restart {
		c.Close()
		c.start(cfg, l)
	} else {
		c.mu.Lock()
		c.State.Config = cfg
		c.changed()
		c.mu.Unlock()
	}
	return nil
}

// Conflicts inspects an existing destination without creating directories.
func (c *Controller) Conflicts(id, dir string) ([]string, error) {
	c.mu.Lock()
	o := c.State.Offer
	c.mu.Unlock()
	if o == nil || o.ID != id {
		return nil, errors.New("请求已失效")
	}
	if !filepath.IsAbs(dir) {
		return nil, errors.New("请选择绝对路径")
	}
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var ids []string
	for _, file := range o.Files {
		_, err := root.Lstat(filepath.FromSlash(file.Name))
		if err == nil {
			ids = append(ids, file.ID)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return ids, nil
}
