package core

import (
	"strings"
	"testing"
	"time"
)

func TestRetryProgress(t *testing.T) {
	m := &meter{e: &Engine{emit: func(Event) {}}, total: 8}
	r := uploadReader{Reader: strings.NewReader("abcdefgh"), meter: m, previous: 5}
	buf := make([]byte, 4)
	r.Read(buf)
	r.Read(buf)
	if m.done != 8 || m.unique != 3 {
		t.Fatal(m.done, m.unique)
	}
	var w rateWindow
	now := time.Now()
	if w.observe(now, 100) != 0 || w.observe(now.Add(time.Second), 110) != 10 || w.observe(now.Add(6*time.Second), 500) != 0 {
		t.Fatal(w)
	}
}
