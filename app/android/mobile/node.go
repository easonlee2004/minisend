// Package mobile exposes a narrow gomobile interface for Android.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"minisend/packages/core"
	"minisend/packages/platform"
	"minisend/packages/transfer"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Listener must enqueue events and return without reentering the engine.
type Listener interface{ OnEvent(data string) }

type Node struct {
	ctx      context.Context
	stop     context.CancelFunc
	engine   *core.Engine
	listener Listener
	done     chan struct{}
	mu       sync.Mutex
	pending  core.Event
	sending  string
	cancel   context.CancelFunc
}

func Start(dir, inbox string, port int, listener Listener) (*Node, error) {
	return StartNamed(dir, inbox, "MiniSend Android", port, listener)
}

func StartNamed(dir, inbox, name string, port int, listener Listener) (*Node, error) {
	if port < 1 || port > 65535 || listener == nil {
		return nil, errors.New("invalid port or listener")
	}
	cert, err := platform.Identity(dir)
	if err != nil {
		return nil, err
	}
	folder, err := platform.OpenFolder(inbox, "rename")
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", ":"+strconv.Itoa(port))
	if err != nil {
		folder.Close()
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	n := &Node{ctx: ctx, stop: stop, listener: listener, done: make(chan struct{})}
	n.engine = core.NewMobile(name, port, cert, folder, n.emit)
	go func() {
		defer close(n.done)
		defer folder.Close()
		if err := n.engine.Serve(ctx, l); err != nil {
			n.emit(core.Event{Kind: "serverError", Name: err.Error()})
		}
	}()
	return n, nil
}

func (n *Node) Close() { n.stop(); <-n.done }

// Discover blocks until close or a network error.
func (n *Node) Discover(indices string) error {
	var interfaces []net.Interface
	for _, value := range strings.Fields(indices) {
		index, err := strconv.Atoi(value)
		if err != nil || index < 1 {
			return errors.New("invalid network interface")
		}
		interfaces = append(interfaces, net.Interface{Index: index, Flags: net.FlagUp | net.FlagMulticast})
	}
	if len(interfaces) == 0 {
		return errors.New("no multicast interface")
	}
	return n.engine.DiscoverOn(n.ctx, interfaces)
}

func (n *Node) emit(e core.Event) {
	if e.Direction == "receive" {
		n.mu.Lock()
		if e.Kind == "request" {
			n.pending = e
		} else if n.pending.TaskID == e.TaskID {
			n.pending = core.Event{}
		}
		n.mu.Unlock()
	}
	var report *transfer.Report
	if e.Result != nil {
		r := transfer.Receive(e.Result)
		report = &r
	}
	data, _ := json.Marshal(struct {
		Report                                         *transfer.Report
		Unique                                         int64
		Speed                                          float64
		Saved                                          int
		Task, Direction, Kind, Peer, Name, Pin, Origin string
		Millis                                         int64
		Bytes, Total                                   int64
		Count                                          int
		Files                                          []core.File
	}{report, e.Unique, e.Speed, e.Saved, e.TaskID, e.Direction, e.Kind, e.Peer, e.Name, e.Fingerprint, e.Origin, e.Elapsed.Milliseconds(), e.Bytes, e.Total, e.Count, e.Files})
	n.listener.OnEvent(string(data))
}

func (n *Node) Reply(task string, accept bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	e := n.pending
	if task == "" || task != e.TaskID {
		return false
	}
	n.pending = core.Event{}
	select {
	case <-e.Done:
		return false
	case e.Reply <- accept:
		return true
	}
}

func (n *Node) CancelReceive(task string) {
	if task != "" {
		n.engine.CancelTask(task)
	}
}
func (n *Node) CancelSend(task string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if task != "" && n.sending == task {
		n.cancel()
	}
}

// Send reads a private staged file. Only literal addresses may reach the HTTP client.
func (n *Node) Send(task, target, pin, path string) error {
	return n.send(task, target, pin, []string{path})
}

func (n *Node) SendBatch(task, target, pin, paths string) error {
	var list []string
	if err := json.Unmarshal([]byte(paths), &list); err != nil {
		return err
	}
	return n.send(task, target, pin, list)
}

func (n *Node) Probe(target, pin string) (string, error) {
	addr, err := netip.ParseAddrPort(target)
	if err != nil || !addr.Addr().Is4() || addr.Port() == 0 {
		return "", errors.New("invalid IPv4 endpoint")
	}
	ctx, cancel := context.WithTimeout(n.ctx, 3*time.Second)
	defer cancel()
	d, err := n.engine.ProbePinned(ctx, addr.String(), strings.ToLower(strings.ReplaceAll(pin, ":", "")))
	if err != nil {
		return "", err
	}
	if d.Fingerprint == n.engine.Identity().Fingerprint || d.Fingerprint == "" {
		return "", errors.New("invalid peer")
	}
	data, err := json.Marshal(d)
	return string(data), err
}

func (n *Node) send(task, target, pin string, paths []string) error {
	addr, err := netip.ParseAddrPort(target)
	if err != nil || addr.Port() == 0 || !addr.Addr().Is4() || task == "" {
		return errors.New("invalid IPv4 address, port or task")
	}
	n.mu.Lock()
	if n.sending != "" {
		n.mu.Unlock()
		return errors.New("send busy")
	}
	ctx, cancel := context.WithCancel(n.ctx)
	n.sending, n.cancel = task, cancel
	n.mu.Unlock()
	defer func() { cancel(); n.mu.Lock(); n.sending = ""; n.cancel = nil; n.mu.Unlock() }()
	files, err := platform.Sources(paths)
	if err != nil {
		return err
	}
	pin = strings.ToLower(strings.ReplaceAll(pin, ":", ""))
	return n.engine.Send(ctx, core.Transfer{TaskID: task, Target: addr.String(), Fingerprint: pin, Files: files}).Err
}

// Destination owns final publication. Publish must finish before HTTP success.
type Destination interface {
	Skip(name string) (bool, error)
	Publish(name, path string) error
}
type sink struct {
	Destination
	dir string
}
type staged struct {
	*os.File
	dest Destination
	name string
}

func (s sink) Create(name string) (core.Pending, error) {
	f, err := os.CreateTemp(s.dir, "incoming-*.part")
	if err != nil {
		return nil, err
	}
	return &staged{f, s.Destination, name}, nil
}
func (p *staged) Abort() { p.Close(); os.Remove(p.Name()) }
func (p *staged) Commit() error {
	if err := p.Close(); err != nil {
		return err
	}
	return p.dest.Publish(p.name, p.Name())
}
func (n *Node) Accept(task, ids, dir string, dest Destination) bool {
	var keys []string
	if dest == nil || json.Unmarshal([]byte(ids), &keys) != nil || len(keys) == 0 {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	e := n.pending
	if task == "" || task != e.TaskID {
		return false
	}
	available := map[string]bool{}
	for _, f := range e.Files {
		available[f.ID] = true
	}
	selected := map[string]bool{}
	for _, k := range keys {
		if !available[k] {
			return false
		}
		selected[k] = true
	}
	n.pending = core.Event{}
	select {
	case <-e.Done:
		return false
	case e.Decide <- core.Decision{IDs: selected, Open: func() (core.Storage, io.Closer, error) { return sink{dest, dir}, nil, nil }}:
		return true
	}
}
