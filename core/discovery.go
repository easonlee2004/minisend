package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"golang.org/x/net/ipv4"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (e *Engine) found(host string, d Device) {
	if d.Alias == "" || strings.EqualFold(d.Fingerprint, e.self.Fingerprint) || d.Protocol == "http" {
		return
	}
	if d.Port <= 0 || d.Port > 65535 {
		d.Port = Port
	}
	e.emit(Event{Kind: "device", Fingerprint: d.Fingerprint, Name: d.Alias, Peer: net.JoinHostPort(host, strconv.Itoa(d.Port))})
}
func (e *Engine) Probe(ctx context.Context, addr string) (Device, error) {
	return e.ProbePinned(ctx, addr, "")
}

// ProbePinned verifies a previously discovered identity on the TLS connection.
func (e *Engine) ProbePinned(ctx context.Context, addr, pin string) (Device, error) {
	c := e.client(pin)
	defer c.CloseIdleConnections()
	var d Device
	err := call(ctx, c, addr, "info", nil, -1, &d)
	return d, err
}

// Discover listens on the protocol multicast port, independent of the
// advertised TCP listener. Each interface needs its own outbound selection.
func (e *Engine) Discover(ctx context.Context) error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	return e.DiscoverOn(ctx, interfaces)
}

// DiscoverOn accepts interfaces enumerated by a platform without netlink access.
func (e *Engine) DiscoverOn(ctx context.Context, interfaces []net.Interface) error {
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 167), Port: Port}
	var err error
	var wg sync.WaitGroup
	count := 0
	slots := make(chan struct{}, 8)
	for _, nic := range interfaces {
		if nic.Flags&net.FlagUp == 0 || nic.Flags&net.FlagMulticast == 0 {
			continue
		}
		conn, listenErr := net.ListenMulticastUDP("udp4", &nic, group)
		if listenErr != nil {
			err = listenErr
			continue
		}
		pc := ipv4.NewPacketConn(conn)
		if setErr := pc.SetMulticastInterface(&nic); setErr != nil {
			conn.Close()
			err = setErr
			continue
		}
		pc.SetMulticastLoopback(true)
		count++
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			announce := func(active bool) {
				d := e.self
				d.Announce = active
				b, _ := json.Marshal(d)
				conn.WriteToUDP(b, group)
			}
			announce(true)
			// A single startup datagram can be lost on Wi-Fi. Retry only
			// during startup, without polling peers for the entire session.
			for _, delay := range []time.Duration{650 * time.Millisecond, 1800 * time.Millisecond} {
				retry := time.AfterFunc(delay, func() {
					if ctx.Err() == nil {
						announce(true)
					}
				})
				defer retry.Stop()
			}
			buf := make([]byte, 8192)
			for {
				n, src, readErr := conn.ReadFromUDP(buf)
				if readErr != nil {
					return
				}
				var d Device
				if json.Unmarshal(buf[:n], &d) != nil || d.Protocol != "https" || d.Port < 1 || d.Port > 65535 || strings.EqualFold(d.Fingerprint, e.self.Fingerprint) {
					continue
				}
				e.found(src.IP.String(), d)
				if !d.Announce {
					continue
				}
				select {
				case slots <- struct{}{}:
				default:
					continue
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-slots }()
					c := e.client(strings.ToLower(strings.ReplaceAll(d.Fingerprint, ":", "")))
					defer c.CloseIdleConnections()
					payload, _ := json.Marshal(e.self)
					timeout, cancel := context.WithTimeout(ctx, 3*time.Second)
					defer cancel()
					if call(timeout, c, net.JoinHostPort(src.IP.String(), strconv.Itoa(d.Port)), "register", bytes.NewReader(payload), -1, nil) != nil {
						announce(false)
					}
				}()
			}
		}()
	}
	if count == 0 {
		return fmt.Errorf("multicast unavailable (%v), use direct IP", err)
	}
	wg.Wait()
	return nil
}
