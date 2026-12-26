package desktop

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"minisend/core"
	"minisend/platform"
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
			items = append(items, Item{Path: filepath.Join(filepath.Dir(base), filepath.FromSlash(f.Name)), Name: f.Name, Size: f.Size, Checked: true})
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
			it.addedAt = c.State.Version + 1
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
func (c *Controller) Edit(paths []string, action string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := map[string]bool{}
	for _, p := range paths {
		ids[p] = true
	}
	var out []Item
	for _, it := range c.State.Items {
		if ids[it.Path] {
			if action == "remove" {
				continue
			}
			it.Checked = action == "check"
		}
		out = append(out, it)
	}
	c.State.Items = out
	c.changed()
}
func (c *Controller) Send(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &c.State
	if c.switching || s.Waiting || s.Send != nil || key == "" || s.Target != key || c.engine == nil {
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
	var items []Item
	var size int64
	for _, it := range s.Items {
		if it.Checked {
			items = append(items, it)
			size += it.Size
		}
	}
	if len(items) == 0 {
		return errors.New("请勾选文件")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancelSend = cancel
	t := &Task{ID: fmt.Sprintf("send-%d", time.Now().UnixNano()), Record: Record{Direction: "send", Peer: peer.Name, Count: len(items), Total: size, Result: "校验设备"}}
	s.Send = t
	c.changed()
	c.sends.Add(1)
	go func(e *core.Engine) {
		defer c.sends.Done()
		defer cancel()
		sent := make(map[string]uint64)
		err := transmit(ctx, e, peer, t.ID, items, sent)
		c.mu.Lock()
		defer c.mu.Unlock()
		// Apply acknowledgements once, including successes before a later failure.
		s.Items = slices.DeleteFunc(s.Items, func(it Item) bool {
			version, ok := sent[it.Path]
			return ok && version == it.addedAt
		})
		result := "已完成"
		if t.Result == "已跳过" {
			result = t.Result
		}
		if err != nil {
			result = "失败"
			if ctx.Err() != nil {
				result = "已取消"
			} else {
				s.Problem = err.Error()
				if errors.Is(err, errOffline) {
					if v := c.addresses[peer.Addr]; v.Key == peer.Key {
						v.Online = false
						c.addresses[peer.Addr] = v
						c.rebuild()
					}
				}
			}
		}
		c.finish(t, result)
	}(c.engine)
	return nil
}

var errOffline = errors.New("目标离线或身份已变化，请重新确认")

func transmit(ctx context.Context, e *core.Engine, p Peer, id string, items []Item, sent map[string]uint64) error {
	probe, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	d, err := e.ProbePinned(probe, p.Addr, p.Key)
	if err != nil {
		return fmt.Errorf("%w: %v", errOffline, err)
	}
	if normalize(d.Fingerprint) != p.Key {
		return fmt.Errorf("%w: 目标身份已变化，请重新选择", errOffline)
	}
	files := make([]core.Source, 0, len(items))
	for _, it := range items {
		src, err := platform.Sources([]string{it.Path})
		if err != nil {
			return err
		}
		if len(src) != 1 || src[0].Size != it.Size {
			return errors.New("文件已变化，请重新添加")
		}
		src[0].Name = it.Name
		src[0].OnSent = func() { sent[it.Path] = it.addedAt }
		files = append(files, src[0])
	}
	return e.SendTask(ctx, id, p.Addr, p.Key, files)
}
