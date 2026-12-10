package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

type nativeFailureIdentity struct {
	Label         string `json:"label"`
	Configuration string `json:"configuration"`
}

// nativeFailureRecord is invocation-local evidence, not a cache entry or selection input.
// JSON quoting keeps native identities and reasons in exactly one physical line.
type nativeFailureRecord struct {
	nativeFailureIdentity
	Event   int      `json:"event"`
	Reasons []string `json:"reasons"`
}

// unrecordedFailureError means a native failure was confirmed but its marker write failed.
// This is the only error that establishes the follow-mode control outcome with exit 3.
type unrecordedFailureError struct {
	Identity nativeFailureIdentity
	Cause    error
}

func (e *unrecordedFailureError) Error() string {
	return fmt.Sprintf("confirmed native failure for %q configuration %q could not be recorded: %v", e.Identity.Label, e.Identity.Configuration, e.Cause)
}

func (e *unrecordedFailureError) Unwrap() error { return e.Cause }

type nativeFailureObserver struct {
	ctx                           context.Context
	sink                          io.Writer
	selected                      map[string]bool
	recorded                      map[nativeFailureIdentity]bool
	firstRecorded                 nativeFailureIdentity
	completed, results, summaries int
}

func newNativeFailureObserver(ctx context.Context, requested []string, sink io.Writer) *nativeFailureObserver {
	o := &nativeFailureObserver{
		ctx: ctx, sink: sink,
		selected: make(map[string]bool, len(requested)),
		recorded: make(map[nativeFailureIdentity]bool),
	}
	for _, label := range requested {
		o.selected[label] = true
	}
	return o
}

func (o *nativeFailureObserver) observe(s *bep.Stream) error {
	// bufio may already hold several complete events. A reader-side check alone cannot
	// prevent a queued event from being classified after the observer was cancelled.
	if err := o.ctx.Err(); err != nil {
		return err
	}
	for o.completed < len(s.Completed) {
		b := &s.Completed[o.completed]
		o.completed++
		if err := o.record(b.Label, b.Configuration, b.Event, func() nativeJudgment { return judgeNativeCompleted(b) }); err != nil {
			return err
		}
	}
	for o.results < len(s.TestResults) {
		r := &s.TestResults[o.results]
		o.results++
		if err := o.record(r.ID.Label, r.ID.Configuration, r.Event, func() nativeJudgment { return judgeNativeResult(r) }); err != nil {
			return err
		}
	}
	for o.summaries < len(s.TestSummaries) {
		ts := &s.TestSummaries[o.summaries]
		o.summaries++
		if err := o.record(ts.Label, ts.Configuration, ts.Event, func() nativeJudgment { return judgeNativeSummary(ts) }); err != nil {
			return err
		}
	}
	return nil
}

// record judges a terminal event of a requested label whose identity holds no record yet, and
// appends the record of a confirmed failure; any other event it passes over unjudged.
func (o *nativeFailureObserver) record(label, config string, event int, judge func() nativeJudgment) error {
	id := nativeFailureIdentity{label, config}
	if !o.selected[label] || o.recorded[id] {
		return nil
	}
	judgment := judge()
	if judgment.Outcome != nativeFail {
		return nil
	}
	// This is the append's acceptance point. Once accepted it finishes synchronously,
	// even if cancellation arrives during the write. Its error outranks cancellation.
	if err := o.ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(nativeFailureRecord{id, event, judgment.Reasons})
	if err == nil {
		data = append(data, '\n')
		var n int
		n, err = o.sink.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		return &unrecordedFailureError{Identity: id, Cause: err}
	}
	if len(o.recorded) == 0 {
		o.firstRecorded = id
	}
	o.recorded[id] = true
	return nil
}

// readNativeFollow uses the one BEP framing/validation loop. Only the final completeness
// judgment scans the stream; live observation visits each appended terminal event once.
// closeSink, when present, finishes marker I/O before any JSON can be printed.
func readNativeFollow(ctx context.Context, r io.Reader, requested []string, command string, sink, stdout io.Writer, closeSink func() error) error {
	o := newNativeFailureObserver(ctx, requested, sink)
	s, err := bep.ReadPrefixObserved(r, o.observe)
	var closeErr error
	if closeSink != nil {
		closeErr = closeSink()
	}
	var unrecorded *unrecordedFailureError
	if errors.As(err, &unrecorded) {
		return err
	}
	if closeErr != nil {
		if len(o.recorded) > 0 {
			return &unrecordedFailureError{Identity: o.firstRecorded, Cause: closeErr}
		}
		return closeErr
	}
	if cancelled := ctx.Err(); cancelled != nil {
		return cancelled
	}
	report := nativeVerdicts(s, err, requested, command)
	if cancelled := ctx.Err(); cancelled != nil {
		return cancelled
	}
	return json.NewEncoder(nativeFollowOutput{ctx, stdout}).Encode(report)
}

// Encoding a large final report may itself overlap cancellation. Check again at
// the output write's acceptance point, after encoding and before touching stdout.
type nativeFollowOutput struct {
	ctx  context.Context
	sink io.Writer
}

func (w nativeFollowOutput) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.sink.Write(p)
}
