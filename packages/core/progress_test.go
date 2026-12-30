package core

import (
	"io"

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

func TestResendKeepsAvailableFiles(t *testing.T) {
	r := Result{Files: []FileResult{{File: File{Name: "lost"}, State: Failed}, {File: File{Name: "ok"}, State: Unsent}, {File: File{Name: "unknown"}, State: Unknown}}}
	files, err := r.Resend(false, func(f File) (Source, error) {
		if f.Name == "lost" {
			return Source{}, io.ErrClosedPipe
		}
		return Source{File: f, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "lost") || len(files) != 1 || files[0].Name != "ok" {
		t.Fatal(err, files)
	}
}
