package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"minisend/packages/core"
	"minisend/packages/platform"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const usage = `MiniSend | LocalSend v2 over HTTPS

  minisend discover [-timeout 5s] [-to IP[:port]]
  minisend send -to IP[:port] FILE|DIR ...
  minisend receive [-dir PATH] [-conflict rename|skip|overwrite]

Shared flags: -name ALIAS  -port 53317  -config DIR
Press Ctrl+C to cancel and exit. Use a trusted LAN.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "MiniSend:", err)
		os.Exit(1)
	}
}
func address(target string) (string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		host = target
		port = strconv.Itoa(core.Port)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || net.ParseIP(host) == nil {
		return "", errors.New("expected -to IP[:port]")
	}
	return net.JoinHostPort(host, port), nil
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return nil
	}
	cmd := args[0]
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	name := f.String("name", hostname, "device alias")
	config := f.String("config", filepath.Join(cfg, "minisend"), "identity directory")
	port := f.Int("port", core.Port, "local HTTPS port")
	var target, dir, policy string
	var timeout time.Duration
	switch cmd {
	case "receive":
		f.StringVar(&dir, "dir", filepath.Join(home, "Downloads", "MiniSend"), "destination")
		f.StringVar(&policy, "conflict", "rename", "rename, skip or overwrite")
	case "discover", "send":
		f.StringVar(&target, "to", "", "peer IP[:port]")
		if cmd == "discover" {
			f.DurationVar(&timeout, "timeout", 5*time.Second, "discovery duration")
		}
	default:
		return errors.New(usage)
	}
	if err = f.Parse(args[1:]); err != nil {
		return err
	}
	if *port < 1 || *port > 65535 || *name == "" || cmd != "send" && f.NArg() != 0 {
		return errors.New(usage)
	}
	if cmd == "send" || target != "" {
		target, err = address(target)
		if err != nil {
			return err
		}
	}
	cert, err := platform.Identity(*config)
	if err != nil {
		return err
	}
	var store core.Storage
	if cmd == "receive" {
		folder, err := platform.OpenFolder(dir, policy)
		if err != nil {
			return err
		}
		defer folder.Close()
		store = folder
	}
	inbox := make(chan core.Event, 8)
	seen := map[string]bool{}
	var mu sync.Mutex
	emit := func(v core.Event) {
		mu.Lock()
		defer mu.Unlock()
		switch v.Kind {
		case "device":
			if cmd == "discover" && !seen[v.Peer] {
				seen[v.Peer] = true
				fmt.Printf("%-23s %q\n", v.Peer, v.Name)
			}
		case "request":
			select {
			case inbox <- v:
			default:
				v.Reply <- false
			}
		case "progress":
			if v.Total > 0 && v.Elapsed > 0 && v.Bytes > 0 {
				rate := float64(v.Bytes) / v.Elapsed.Seconds()
				fmt.Printf("\r%5.1f%%   %.2f MiB/s   ETA %.0fs    ", 100*float64(v.Bytes)/float64(v.Total), rate/(1<<20), float64(v.Total-v.Bytes)/rate)
			}
		case "waiting":
			fmt.Printf("Waiting for %s to accept %d file(s)...\n", v.Peer, v.Count)
		case "sending", "receiving", "error":
			fmt.Printf("\n%s %q\n", v.Kind, v.Name)
		default:
			fmt.Printf("\n%s (%d files)\n", v.Kind, v.Count)
		}
	}
	engine := core.New(*name, *port, cert, store, emit)
	if cmd == "send" {
		files, err := platform.Sources(f.Args())
		if err != nil {
			return err
		}
		result := engine.Send(ctx, core.Transfer{Target: target, Files: files})
		if result.Kind == "partial" {
			return fmt.Errorf("partially sent (%d saved): %w", result.Saved, result.Err)
		}
		return result.Err
	}
	if cmd == "discover" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		if target != "" {
			d, err := engine.Probe(ctx, target)
			if err != nil {
				return err
			}
			fmt.Printf("%s  %q  v%s  %s\n", target, d.Alias, d.Version, d.Fingerprint)
			return nil
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	l, err := net.Listen("tcp4", fmt.Sprintf(":%d", *port))
	if err != nil && cmd == "discover" {
		l, err = net.Listen("tcp4", ":0")
		if err == nil {
			engine = core.New(*name, l.Addr().(*net.TCPAddr).Port, cert, nil, emit)
		}
	}
	if err != nil {
		return fmt.Errorf("%w (try -port 53318)", err)
	}
	if cmd == "receive" {
		fmt.Printf("Listening on %s as %q -> %s [%s]\n", l.Addr(), *name, dir, policy)
	}
	serve := make(chan error, 1)
	go func() { serve <- engine.Serve(ctx, l) }()
	go func() {
		if err := engine.Discover(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	lines := make(chan string)
	if cmd == "receive" {
		go func() {
			scanner := bufio.NewScanner(os.Stdin)
			for scanner.Scan() {
				select {
				case lines <- scanner.Text():
				case <-ctx.Done():
					return
				}
			}
			close(lines)
		}()
	}
	for {
		select {
		case err := <-serve:
			return err
		case v := <-inbox:
			fmt.Printf("\nFrom %q: %d files (%d bytes)\n", v.Peer, v.Count, v.Total)
			for i, file := range v.Files {
				if i == 10 {
					fmt.Println("...")
					break
				}
				fmt.Printf("  %q (%d bytes)\n", file.Name, file.Size)
			}
			fmt.Print("Accept? [y/N] ")
			select {
			case line := <-lines:
				line = strings.ToLower(strings.TrimSpace(line))
				v.Reply <- line == "y" || line == "yes"
			case <-v.Done:
			case <-ctx.Done():
				return <-serve
			}
		}
	}
}
