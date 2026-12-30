// Package transfer owns the in-memory, per-original-file ledger used by both clients.
// A Batch has one owner and must not be run concurrently.
package transfer

import (
	"context"
	"errors"
	"io"
	"minisend/packages/core"
	"minisend/packages/platform"
	"os"
	"strconv"
	"strings"
	"time"
)

type Input struct {
	Name  string
	Size  int64
	Stamp string
}
type Issue struct{ Name, State, Reason string }
type Report struct {
	Count, Saved, Denied        int
	Total, Bytes                int64
	Issues                      []Issue
	Unknown, Retryable, Granted bool
	Status, Message             string
}
type Batch struct {
	inputs  []Input
	rows    []core.FileResult
	granted bool
}

func New(inputs []Input) *Batch {
	b := &Batch{inputs: append([]Input(nil), inputs...)}
	for i, f := range inputs {
		b.rows = append(b.rows, core.FileResult{File: core.File{ID: strconv.Itoa(i), Name: f.Name, Size: max(0, f.Size)}, State: core.Unsent})
	}
	return b
}

func Receive(r *core.Result) Report {
	if r == nil {
		return Report{}
	}
	report := summarize(r.Files, true)
	report.Retryable = false
	return report
}

func summarize(rows []core.FileResult, granted bool) Report {
	r := Report{Granted: granted}
	for _, f := range rows {
		if f.State == core.NotGranted || f.State == core.Skipped {
			r.Denied++
			continue
		}
		if f.State != unavailable {
			r.Count++
			r.Total += f.Size
			if f.State == core.Saved {
				r.Bytes += f.Size
			} else {
				r.Bytes += f.Bytes
			}
		}
		if f.State == core.Saved {
			r.Saved++
			continue
		}
		r.Unknown = r.Unknown || f.State == core.Unknown
		r.Retryable = r.Retryable || f.State == core.Unknown || f.State == core.Failed || f.State == core.Unsent
		reason := f.Reason
		if reason == "" {
			reason = map[core.FileState]string{core.Unsent: "未发送", core.Unknown: "未能确认送达", core.Failed: "传输失败"}[f.State]
		}
		r.Issues = append(r.Issues, Issue{f.Name, string(f.State), reason})
	}
	return r
}

const unavailable core.FileState = "unavailable"
const blocked core.FileState = "blocked"

var Offline = errors.New("目标离线或身份已变化，请重新确认")

// Resolve maps a stable original index to a readable local file and version.
// Android stages an isolated copy and supplies its content digest as version.
type Resolve func(int) (path, version string, err error)

func Disk(path string) (string, string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", errors.New("文件不存在或不可读取")
	}
	return path, strconv.FormatInt(info.ModTime().UnixNano(), 10), nil
}

func (b *Batch) source(i int, resolve Resolve) (core.Source, error) {
	path, stamp, err := resolve(i)
	if err != nil {
		return core.Source{}, err
	}
	f := &b.inputs[i]
	if f.Stamp != "" && stamp != f.Stamp {
		return core.Source{}, errors.New("文件已变化")
	}
	sources, err := platform.Sources([]string{path})
	if err != nil || len(sources) != 1 {
		return core.Source{}, errors.New("文件不可用")
	}
	s := sources[0]
	if f.Size >= 0 && f.Size != s.Size {
		return core.Source{}, errors.New("文件大小已变化")
	}
	// The peer can take minutes to approve. Check the opened handle again
	// to catch a replacement between preparing the offer and uploading.
	info, err := os.Stat(path)
	if err != nil {
		return core.Source{}, err
	}
	s.Open = func() (io.ReadCloser, error) {
		if current, err := os.Lstat(path); err != nil || !current.Mode().IsRegular() {
			return nil, errors.New("文件已移除或替换")
		}
		handle, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		actual, err := handle.Stat()
		if err != nil || !os.SameFile(info, actual) || actual.Size() != info.Size() || !actual.ModTime().Equal(info.ModTime()) {
			handle.Close()
			return nil, errors.New("确认期间文件已变化")
		}
		return handle, nil
	}
	reader, err := s.Open()
	if err != nil {
		return core.Source{}, errors.New("无法读取文件")
	}
	reader.Close()
	f.Stamp = stamp
	f.Size = s.Size
	s.Name = f.Name
	b.rows[i].Size = s.Size
	return s, nil
}

func (b *Batch) Offline() Report {
	return b.finish(context.Background(), Offline)
}

func (b *Batch) Run(ctx context.Context, e *core.Engine, task, target, pin string, limit int, unknown bool, resolve Resolve) Report {
	probe, stop := context.WithTimeout(ctx, 3*time.Second)
	d, err := e.ProbePinned(probe, target, pin)
	stop()
	if ctx.Err() != nil {
		return b.finish(ctx, ctx.Err())
	}
	if err != nil || !strings.EqualFold(strings.ReplaceAll(d.Fingerprint, ":", ""), pin) {
		return b.finish(ctx, Offline)
	}
	req := core.Transfer{TaskID: task, Target: target, Fingerprint: pin, MaxSendConcurrency: limit}
	indices := []int{}
	for i, f := range b.rows {
		if ctx.Err() != nil {
			return b.finish(ctx, ctx.Err())
		}
		if !f.CanResend(unknown) {
			continue
		}
		src, err := b.source(i, resolve)
		if err != nil {
			if ctx.Err() != nil {
				return b.finish(ctx, ctx.Err())
			}
			b.rows[i].State = unavailable
			if b.granted {
				b.rows[i].State = blocked
			}
			b.rows[i].Reason = err.Error()
			continue
		}
		indices = append(indices, i)
		req.Files = append(req.Files, src)
		req.Previous = append(req.Previous, f.Bytes)
	}
	if len(indices) == 0 {
		return b.finish(ctx, errors.New("没有可发送的文件"))
	}
	if ctx.Err() != nil {
		return b.finish(ctx, ctx.Err())
	}
	result := e.Send(ctx, req)
	b.merge(indices, result)
	return b.finish(ctx, result.Err)
}

func (b *Batch) merge(indices []int, result core.Result) {
	// A failed prepare is not a selective refusal. Keep the old eligibility.
	if !result.Granted && result.Kind != "skipped" {
		return
	}
	for j, next := range result.Files {
		old := &b.rows[indices[j]]
		next.ID = old.ID
		next.Bytes = max(old.Bytes, next.Bytes)
		// A later failure cannot resolve an earlier missing acknowledgement.
		if old.State == core.Unknown && (next.State == core.Failed || next.State == core.Unsent) {
			next.State = core.Unknown
		}
		if next.State == core.Saved {
			next.Bytes = next.Size
		}
		if b.granted && (next.State == core.NotGranted || next.State == core.Skipped) {
			old.State = blocked
			old.Reason = "本轮未获准"
			continue
		}
		*old = next
	}
	b.granted = true
}
func (b *Batch) finish(ctx context.Context, err error) Report {
	r := summarize(b.rows, b.granted)
	switch {
	case len(r.Issues) == 0 && r.Count == 0:
		r.Status = "已跳过"
	case len(r.Issues) == 0:
		r.Status = "已完成"
	case ctx.Err() != nil:
		r.Status = "已取消"
	case r.Saved > 0:
		r.Status = "部分完成"
	default:
		r.Status = "失败"
	}
	if err != nil {
		r.Message = err.Error()
		if strings.Contains(r.Message, "403") {
			r.Message = "对方拒绝或授权失效"
		}
		if strings.Contains(r.Message, "409") {
			r.Message = "对方忙或传输中断"
		}
		if !b.granted {
			for i := range r.Issues {
				if r.Issues[i].State == "unsent" {
					r.Issues[i].Reason = r.Message
				}
			}
		}
	}
	return r
}
