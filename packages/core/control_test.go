package core

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitingDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var events []Event
		e := &Engine{emit: func(v Event) { events = append(events, v) }}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &session{ctx: ctx, stop: cancel, m: &meter{e: e}}
		e.active = s
		e.arm(s)
		time.Sleep(time.Minute)
		e.mu.Lock()
		s.timer.Stop()
		e.arm(s)
		e.mu.Unlock()
		time.Sleep(90 * time.Second)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("stale timer fired")
		}
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if e.active != nil || len(events) != 1 || events[0].Kind != "timeout" {
			t.Fatal(events)
		}
	})
}

func TestAdaptiveLimit(t *testing.T) {
	for _, cap := range []int{1, 2, 4} {
		synctest.Test(t, func(t *testing.T) {
			r := Result{Files: make([]FileResult, 80)}
			queue := make([]int, len(r.Files))
			for i := range queue {
				queue[i] = i
				r.Files[i].Size = 4096
			}
			var active, peak atomic.Int32
			err := dispatch(t.Context(), cap, queue, &r, func(i int) error {
				n := active.Add(1)
				for prev := peak.Load(); prev < n && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
				}
				time.Sleep(60 * time.Millisecond)
				active.Add(-1)
				return nil
			})
			if err != nil || int(peak.Load()) != cap || active.Load() != 0 {
				t.Fatalf("limit %d, peak %d, err %v", cap, peak.Load(), err)
			}
			for _, f := range r.Files {
				if f.State != Saved {
					t.Fatal("lost work")
				}
			}
		})
	}
}
