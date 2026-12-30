package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"minisend/packages/transfer"
	"net/netip"
	"strings"
	"sync"
)

// Shipment survives Node restarts, but never persists paths or URIs.
type Shipment struct {
	mu    sync.Mutex
	batch *transfer.Batch
}
type Stager interface {
	Stage(index int) (string, error)
}

func NewShipment(data string) (*Shipment, error) {
	var inputs []transfer.Input
	if err := json.Unmarshal([]byte(data), &inputs); err != nil {
		return nil, err
	}
	if len(inputs) == 0 {
		return nil, errors.New("empty shipment")
	}
	return &Shipment{batch: transfer.New(inputs)}, nil
}
func (s *Shipment) Run(n *Node, task, target, pin string, limit int, unknown bool, stager Stager) (string, error) {
	addr, err := netip.ParseAddrPort(target)
	pin = strings.ToLower(strings.ReplaceAll(pin, ":", ""))
	if err != nil || !addr.Addr().Is4() || addr.Port() == 0 || len(pin) != 64 || task == "" || stager == nil || limit < 0 || limit > 32 {
		return "", errors.New("invalid shipment")
	}
	if !s.mu.TryLock() {
		return "", errors.New("duplicate shipment")
	}
	defer s.mu.Unlock()
	n.mu.Lock()
	if n.sending != "" {
		n.mu.Unlock()
		return "", errors.New("send busy")
	}
	ctx, cancel := context.WithCancel(n.ctx)
	n.sending, n.cancel = task, cancel
	n.mu.Unlock()
	defer func() { cancel(); n.mu.Lock(); n.sending = ""; n.cancel = nil; n.mu.Unlock() }()
	report := s.batch.Run(ctx, n.engine, task, addr.String(), pin, limit, unknown, func(i int) (string, string, error) {
		data, err := stager.Stage(i)
		if err != nil {
			return "", "", err
		}
		var file struct{ Path, Stamp string }
		err = json.Unmarshal([]byte(data), &file)
		return file.Path, file.Stamp, err
	})
	data, err := json.Marshal(report)
	return string(data), err
}
