package core_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"minisend/packages/core"
	"minisend/packages/platform"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type pair struct {
	receiver, sender *core.Engine
	addr, dir        string
	ctx              context.Context
}

func setup(t *testing.T, policy string, accept bool) pair {
	return setupObserved(t, policy, accept, nil)
}
func setupObserved(t *testing.T, policy string, accept bool, observe func(core.Event)) pair {
	t.Helper()
	dir := t.TempDir()
	folder, err := platform.OpenFolder(dir, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { folder.Close() })
	limit := 15 * time.Second
	if os.Getenv("MINISEND_BENCH") != "" || os.Getenv("MINISEND_10G") == "1" {
		limit = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cert, err := platform.Identity(t.TempDir())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	receiver := core.New("test", l.Addr().(*net.TCPAddr).Port, cert, folder, func(v core.Event) {
		if observe != nil {
			observe(v)
		}
		if v.Kind == "request" {
			v.Reply <- accept
		}
	})
	sender := core.New("client", core.Port, cert, nil, nil)
	done := make(chan error, 1)
	go func() { done <- receiver.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return pair{receiver, sender, l.Addr().String(), dir, ctx}
}
func TestTransfer(t *testing.T) {
	for _, policy := range []string{"rename", "skip", "overwrite"} {
		t.Run(policy, func(t *testing.T) {
			p := setup(t, policy, true)
			d, err := p.sender.Probe(p.ctx, p.addr)
			if err != nil || d.Fingerprint != p.receiver.Identity().Fingerprint {
				t.Fatal(d, err)
			}
			path := filepath.Join(t.TempDir(), "相册")
			for _, s := range []string{"春", "秋"} {
				sub := filepath.Join(path, s)
				if err := os.MkdirAll(sub, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(sub, "01.txt"), []byte(s), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.WriteFile(filepath.Join(path, "empty"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			files, err := platform.Sources([]string{path})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err = p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: files}).Err; err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					if err = os.WriteFile(filepath.Join(p.dir, "相册", "春", "01.txt"), []byte("old"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			check := func(name, want string) {
				t.Helper()
				got, err := os.ReadFile(filepath.Join(p.dir, "相册", name))
				if err != nil || string(got) != want {
					t.Errorf("%s got %q %v", name, got, err)
				}
			}
			check("empty", "")
			check("秋/01.txt", "秋")
			if policy == "overwrite" {
				check("春/01.txt", "春")
			} else {
				check("春/01.txt", "old")
			}
			if policy == "rename" {
				check("春/01 (1).txt", "春")
			}
		})
	}
}
func source(name, data string) core.Source {
	return core.Source{File: core.File{Name: name, Size: int64(len(data)), Type: "application/octet-stream"}, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil }}
}
func TestReject(t *testing.T) {
	p := setup(t, "rename", false)
	if err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{source("a", "data")}}).Err; err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatal(err)
	}
}
func TestBadUpload(t *testing.T) {
	p := setup(t, "overwrite", true)
	if err := os.WriteFile(filepath.Join(p.dir, "existing"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "/root", "C:/temp", "a\\..\\escape", "file:ads", "a//b"} {
		if err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{source(name, "foo")}}).Err; err == nil {
			t.Fatal(name)
		}
	}
	bad := source("existing", "new")
	bad.SHA = strings.Repeat("0", 64)
	err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{source("done", "ok"), bad}}).Err
	if err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatal(err)
	}
	checkFiles(t, p.dir)
}
func checkFiles(t *testing.T, dir string) {
	t.Helper()
	for name, want := range map[string]string{"done": "ok", "existing": "old"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Fatal(name, err, string(got))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatal(entries, err)
	}
}
func TestTokenCancel(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%v", disconnect), func(t *testing.T) { testInterrupted(t, disconnect) })
	}
}

func testInterrupted(t *testing.T, disconnect bool) {
	p := setup(t, "overwrite", true)
	if err := os.WriteFile(filepath.Join(p.dir, "existing"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{source("done", "ok")}}).Err; err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	base := "https://" + p.addr + "/api/localsend/v2/"
	resp, err := c.Post(base+"prepare-upload", "application/json", strings.NewReader(`{"files":{"x":{"id":"x","fileName":"existing","size":1048576}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		SessionId string
		Files     map[string]string
	}
	if err = json.NewDecoder(resp.Body).Decode(&g); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	route := fmt.Sprintf("%supload?sessionId=%s&fileId=x&token=", base, g.SessionId)
	resp, err = c.Post(route+"invalid", "application/octet-stream", bytes.NewReader(nil))
	if err != nil || resp.StatusCode != 403 {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
	rd, wr := io.Pipe()
	defer wr.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := c.Post(route+g.Files["x"], "application/octet-stream", rd)
		if err == nil {
			resp.Body.Close()
		}
	}()
	if _, err = wr.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	waitFor := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			entries, _ := os.ReadDir(p.dir)
			if len(entries) == n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("expected %d files", n)
	}
	waitFor(3)
	if disconnect {
		wr.CloseWithError(io.ErrUnexpectedEOF)
		<-done
		waitFor(2)
		checkFiles(t, p.dir)
		return
	}
	resp, err = c.Post(base+"cancel?sessionId="+g.SessionId, "", nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
	waitFor(2)
	wr.Close()
	<-done
	checkFiles(t, p.dir)
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// Opt in to the disk-intensive check via MINISEND_LARGE=1.
func TestStreaming(t *testing.T) {
	if os.Getenv("MINISEND_LARGE") != "1" {
		t.Skip("set MINISEND_LARGE=1")
	}
	sizes := []int64{16 << 20, 512 << 20}
	if os.Getenv("MINISEND_10G") == "1" {
		sizes = append(sizes, 10<<30)
	}
	for _, size := range sizes {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			p := setup(t, "rename", true)
			f := source("large.bin", "")
			f.Size = size
			f.Open = func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(zeros{}, size)), nil }
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			if err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: []core.Source{f}}).Err; err != nil {
				t.Fatal(err)
			}
			runtime.ReadMemStats(&after)
			st, err := os.Stat(filepath.Join(p.dir, f.Name))
			if err != nil || st.Size() != size {
				t.Fatal(st, err)
			}
			t.Logf("transferred %d MiB, cumulative Go allocations %.2f MiB", size>>20, float64(after.TotalAlloc-before.TotalAlloc)/(1<<20))
		})
	}
}
