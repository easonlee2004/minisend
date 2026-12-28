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
)

func cpuTime(t *testing.T) time.Duration {
	var a, b, k, u windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &a, &b, &k, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(uint64(k.HighDateTime)+uint64(u.HighDateTime))*(1<<32)*100 + time.Duration(uint64(k.LowDateTime)+uint64(u.LowDateTime))*100
}

// The two HTTPS endpoints share a process. Sample the combined Go heap,
// not RSS. Hash validation and fixture cleanup run outside the timed section.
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
