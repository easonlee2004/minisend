// Package mobile exposes a narrow gomobile interface for Android.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"minisend/core"
	"minisend/platform"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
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
	n.engine = core.NewMobile("MiniSend Android", port, cert, folder, n.emit)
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
	data, _ := json.Marshal(struct {
		Task, Direction, Kind, Peer, Name, Pin string
		Bytes, Total                           int64
		Count                                  int
		Files                                  []core.File
	}{e.TaskID, e.Direction, e.Kind, e.Peer, e.Name, e.Fingerprint, e.Bytes, e.Total, e.Count, e.Files})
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
	files, err := platform.Sources([]string{path})
	if err != nil {
		return err
	}
	pin = strings.ToLower(strings.ReplaceAll(pin, ":", ""))
	return n.engine.SendTask(ctx, task, addr.String(), pin, files)
}
