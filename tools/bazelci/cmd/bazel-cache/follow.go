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

type nativeFailureRecord struct {
	nativeFailureIdentity
	Event   int      `json:"event"`
	Reasons []string `json:"reasons"`
}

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
	if err := o.ctx.Err(); err != nil {
		return err
	}
	if err := observeAppended(o, s.Completed, &o.completed, func(b *bep.Completed) (string, string, int) {
		return b.Label, b.Configuration, b.Event
	}, judgeNativeCompleted); err != nil {
		return err
	}
	if err := observeAppended(o, s.TestResults, &o.results, func(r *bep.TestResult) (string, string, int) {
		return r.ID.Label, r.ID.Configuration, r.Event
	}, judgeNativeResult); err != nil {
		return err
	}
	return observeAppended(o, s.TestSummaries, &o.summaries, func(ts *bep.TestSummary) (string, string, int) {
		return ts.Label, ts.Configuration, ts.Event
	}, judgeNativeSummary)
}

func observeAppended[E any](o *nativeFailureObserver, events []E, seen *int, identity func(*E) (label, config string, event int), judge func(*E) nativeJudgment) error {
	for *seen < len(events) {
		e := &events[*seen]
		*seen++
		label, config, event := identity(e)
		if err := o.record(label, config, event, func() nativeJudgment { return judge(e) }); err != nil {
			return err
		}
	}
	return nil
}

func (o *nativeFailureObserver) record(label, config string, event int, judge func() nativeJudgment) error {
	id := nativeFailureIdentity{label, config}
	if !o.selected[label] || o.recorded[id] {
		return nil
	}
	judgment := judge()
	if judgment.Outcome != nativeFail {
		return nil
	}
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
	report := nativeVerdictsLogged(s, err, requested, command, failureLogReader(""))
	if cancelled := ctx.Err(); cancelled != nil {
		return cancelled
	}
	return json.NewEncoder(nativeFollowOutput{ctx, stdout}).Encode(report)
}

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
