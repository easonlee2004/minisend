package mobile

import (
	"encoding/json"
	"minisend/packages/core"
	"testing"
)

type capture struct{ data string }

func (c *capture) OnEvent(s string) { c.data = s }
func TestReport(t *testing.T) {
	c := &capture{}
	n := Node{listener: c}
	n.emit(core.Event{Direction: "receive", Kind: "partial", Result: &core.Result{Files: []core.FileResult{{File: core.File{Name: "a/x"}, State: core.Failed, Reason: "full"}, {State: core.Saved}}}})
	var e struct {
		Report struct {
			Saved  int
			Issues []struct{ Name, Reason string }
		}
	}
	if json.Unmarshal([]byte(c.data), &e) != nil || e.Report.Saved != 1 || len(e.Report.Issues) != 1 || e.Report.Issues[0].Name != "a/x" || e.Report.Issues[0].Reason != "full" {
		t.Fatal(c.data)
	}
}
