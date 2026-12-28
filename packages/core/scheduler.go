package core

import (
	"context"
	"errors"
	"time"
)

// Tune once per observation window. Back off on a slowdown or a failed
// request; avoid opening many streams for large sequential reads.
type window struct {
	limit, width, samples int
	start                 time.Time
	previous              float64
	bytes                 int64
}

func (w *window) observe(size int64, failed bool, now time.Time) {
	w.samples++
	w.bytes += size
	if failed {
		w.width = max(1, w.width/2)
		w.previous = 0
	} else {
		elapsed := now.Sub(w.start)
		if w.samples < 2*w.width || elapsed < 100*time.Millisecond {
			return
		}
		rate := float64(w.bytes) / elapsed.Seconds()
		switch {
		case w.previous > 0 && rate < w.previous*.85:
			w.width = max(1, w.width-1)
		case w.previous == 0 || rate > w.previous*1.05:
			w.width = min(w.limit, w.width+1)
		}
		w.previous = rate
	}
	w.samples = 0
	w.bytes = 0
	w.start = now
}

func dispatch(ctx context.Context, limit int, queue []int, r *Result, upload func(int) error) error {
	type outcome struct {
		i   int
		err error
	}
	done := make(chan outcome, limit)
	w := window{limit: limit, width: min(limit, 2), start: time.Now()}
	var first error
	active := 0
	stop := false
	for {
		for !stop && ctx.Err() == nil && len(queue) > 0 {
			i := queue[0]
			width := w.width
			if r.Files[i].Size >= 8<<20 {
				width = min(width, 2)
			}
			if active >= width {
				break
			}
			queue = queue[1:]
			active++
			go func() { done <- outcome{i, upload(i)} }()
		}
		if active == 0 {
			break
		}
		item := <-done
		active--
		f := &r.Files[item.i]
		w.observe(f.Size, item.err != nil, time.Now())
		if item.err == nil {
			f.State = Saved
			continue
		}
		if f.State != Unknown {
			f.State = Failed
		}
		f.Reason = item.err.Error()
		if first == nil {
			first = item.err
		}
		var status *statusError
		if errors.As(item.err, &status) && (status.code == 403 || status.code == 401 || status.code == 409) {
			stop = true
		}
	}
	if first != nil {
		return first
	}
	if len(queue) > 0 {
		return ctx.Err()
	}
	return nil
}
