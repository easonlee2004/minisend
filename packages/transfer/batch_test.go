package transfer

import (
	"minisend/packages/core"
	"os"
	"testing"
)

func TestRetryLedger(t *testing.T) {
	b := New([]Input{{"a/x", 10, ""}, {"b/x", 20, ""}, {"y", 8, ""}, {"z", 0, ""}})
	apply := func(indices []int, states ...core.FileState) {
		r := core.Result{Granted: true}
		for j, state := range states {
			f := b.rows[indices[j]]
			f.State = state
			f.ID = "wire"
			r.Files = append(r.Files, f)
		}
		b.merge(indices, r)
	}
	apply([]int{0, 1, 2, 3}, core.Saved, core.Unknown, core.NotGranted, core.Unsent)
	if b.rows[1].CanResend(false) || !b.rows[1].CanResend(true) {
		t.Fatal("risk consent")
	}
	apply([]int{3}, core.Saved)
	r := b.finish(t.Context(), nil)
	if r.Status != "部分完成" || r.Count != 3 || r.Denied != 1 || r.Saved != 2 || r.Total != 30 || r.Bytes != 10 || len(r.Issues) != 1 || r.Issues[0].Name != "b/x" {
		t.Fatal(r)
	}
	apply([]int{1}, core.Saved)
	r = b.finish(t.Context(), nil)
	if r.Saved != 3 || r.Bytes != 30 || r.Retryable || r.Status != "已完成" {
		t.Fatal(r)
	}
}
func TestVersion(t *testing.T) {
	path := t.TempDir() + "/x"
	if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	b := New([]Input{{"folder/x", -1, ""}})
	s, err := b.source(0, func(int) (string, string, error) { return path, "a", nil })
	if err != nil || s.Size != 1 || s.Name != "folder/x" {
		t.Fatal(err)
	}
	if _, err = b.source(0, func(int) (string, string, error) { return path, "b", nil }); err == nil {
		t.Fatal("changed")
	}
}
