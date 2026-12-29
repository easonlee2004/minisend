package core_test

import (
	"crypto/sha256"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"minisend/packages/core"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

func cpuTime(t *testing.T) time.Duration {
	var a, b, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &a, &b, &k, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(uint64(k.HighDateTime)+uint64(u.HighDateTime))*(1<<32)*100 + time.Duration(uint64(k.LowDateTime)+uint64(u.LowDateTime))*100
}

func TestBatchResources(t *testing.T) {
	if os.Getenv("MINISEND_BENCH") == "" {
		t.Skip("set MINISEND_BENCH=1")
	}
	p := setup(t, "overwrite", true)
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
	count := func() (int, int) {
		var handles uint32
		ok, _, err := proc.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&handles)))
		if ok == 0 {
			t.Fatal(err)
		}
		return int(handles), runtime.NumGoroutine()
	}
	var files []core.Source
	for i := range 12 {
		files = append(files, source(fmt.Sprint(i), "payload"))
	}
	var baseH, baseG int
	for i := 1; i <= 60; i++ {
		// One engine simultaneously occupies both its inbound and outbound slots.
		r := p.receiver.Send(p.ctx, core.Transfer{Target: p.addr, Files: files})
		if r.Err != nil || r.Saved != len(files) {
			t.Fatal(r)
		}
		r.Release()
		if i%10 != 0 {
			continue
		}
		runtime.GC()
		h, g := count()
		if i == 10 {
			baseH, baseG = h, g
		}
		t.Logf("batch %d handles=%d goroutines=%d", i, h, g)
		if h > baseH+16 || g > baseG+12 {
			t.Fatalf("resources did not settle after %d batches", i)
		}
	}
}

// The two HTTPS endpoints share a process. Sample the combined Go heap,
// not RSS. Receiver hashing is timed. Fixture setup and cleanup are not.
func TestBatchBaseline(t *testing.T) {
	if os.Getenv("MINISEND_BENCH") == "" {
		t.Skip("set MINISEND_BENCH=1")
	}
	for _, name := range []string{"large", "small", "mixed"} {
		t.Run(name, func(t *testing.T) {
			p := setup(t, "overwrite", true)
			var files []core.Source
			digests := map[int64]string{}
			add := func(n int64) {
				if digests[n] == "" {
					h := sha256.New()
					io.CopyN(h, zeros{}, n)
					digests[n] = fmt.Sprintf("%x", h.Sum(nil))
				}
				path := fmt.Sprintf("d%d/f%d", len(files)%20, len(files))
				files = append(files, core.Source{File: core.File{Name: path, Size: n, SHA: digests[n]}, Open: func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(zeros{}, n)), nil }})
			}
			switch name {
			case "large":
				add(512 << 20)
			case "small":
				for range 10000 {
					add(4096)
				}
			case "mixed":
				for range 10 {
					add(16 << 20)
					for range 100 {
						add(4096)
					}
				}
			}
			for round := 0; round <= 5; round++ {
				runtime.GC()
				stop := make(chan struct{})
				peak := make(chan uint64)
				go func() {
					tick := time.NewTicker(10 * time.Millisecond)
					defer tick.Stop()
					var high uint64
					for {
						var m runtime.MemStats
						runtime.ReadMemStats(&m)
						high = max(high, m.HeapAlloc)
						select {
						case <-stop:
							peak <- high
							return
						case <-tick.C:
						}
					}
				}()
				startCPU := cpuTime(t)
				start := time.Now()
				err := p.sender.Send(p.ctx, core.Transfer{Target: p.addr, Files: files}).Err
				elapsed := time.Since(start)
				cpu := cpuTime(t) - startCPU
				close(stop)
				mem := <-peak
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s %d wall=%.3f cpu=%.3f heap=%.2f", name, round, elapsed.Seconds(), cpu.Seconds(), float64(mem)/(1<<20))
			}
		})
	}
}
