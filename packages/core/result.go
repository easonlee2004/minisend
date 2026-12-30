package core

import (
	"errors"
	"fmt"
)

// Transfer identifies one outbound batch. A zero limit selects the engine default.
// Positive limits cap adaptive concurrency, with an engine ceiling of 32.
type Transfer struct {
	TaskID, Target, Fingerprint string
	Files                       []Source
	MaxSendConcurrency          int
	// Previous holds each source's high-water mark from earlier attempts.
	Previous []int64
}

type FileState string

const (
	Saved      FileState = "saved"
	Failed     FileState = "failed"
	Unsent     FileState = "unsent"
	NotGranted FileState = "not_granted"
	Skipped    FileState = "skipped"
	Unknown    FileState = "unknown"
)

type FileResult struct {
	File
	State  FileState
	Reason string
	Bytes  int64
}

// Result contains metadata only. Send results preserve the original source order.
// A terminal receive event transfers ownership of its Result to the consumer.
type Result struct {
	TaskID  string
	Kind    string
	Files   []FileResult
	Saved   int
	Err     error
	Granted bool
}

func (r *Result) Release() { *r = Result{} }

func (f FileResult) CanResend(includeUnknown bool) bool {
	return f.State == Failed || f.State == Unsent || f.State == Unknown && includeUnknown
}

// Resend builds a new offer, never retaining paths beyond the result lifetime.
// The caller resolves fresh sources (including mobile URIs) by original ID.
// The returned batch remains usable when individual resolution errors are joined.
// Only pass includeUnknown after explicit confirmation of the duplicate risk.
func (r Result) Resend(includeUnknown bool, resolve func(File) (Source, error)) ([]Source, error) {
	var batch []Source
	var skipped []error
	for _, item := range r.Files {
		if !item.CanResend(includeUnknown) {
			continue
		}
		if resolve == nil {
			return nil, errors.New("missing source resolver")
		}
		src, err := resolve(item.File)
		if err != nil {
			skipped = append(skipped, fmt.Errorf("%s: %w", item.Name, err))
			continue
		}
		if src.Open == nil || src.Size != item.Size || src.Name != item.Name || src.SHA != item.SHA {
			skipped = append(skipped, fmt.Errorf("%s: source changed", item.Name))
			continue
		}
		src.File = item.File
		batch = append(batch, src)
	}
	return batch, errors.Join(skipped...)
}

func (r *Result) summarize(kind string) {
	r.Kind = kind
	r.Saved = 0
	for _, f := range r.Files {
		if f.State == Saved {
			r.Saved++
		}
	}
	if kind == "failed" && r.Saved > 0 {
		r.Kind = "partial"
	}
}

type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string { return e.message }
