package cireconcile

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// answerWriter is the writer the pass binds (Reconciler.Open) with the faults and the pauses the
// tests of a stamp from a read's answer need around the real one: the bucket's MaxAge answered as
// maxAge says (the bucket's own where nil), a hook that runs once before the next HasRecord, a
// HasRecord that fails, a pause after each HasRecord answers, a failure of the first ReadHead
// after a RecordRuns, the read of the record after the read's writes (takeUpHead), and a hook
// that runs once after the first CarriesHead that follows a RecordRuns, the look after the read's
// writes, before that read of the record. With lagging, ReadHead answers as a copy of the bucket
// one write behind its leader would: after the first RecordRuns, the record as the first ReadHead
// before it found it (takeUpHead's read before its writes). created keeps the put time each
// HasRecord answered, by pull request number, and clears counts the verify-stop clears asked. The
// pass runs on the test's own goroutine, so nothing here is shared.
type answerWriter struct {
	Writer
	maxAge             func() (time.Duration, error)
	beforeHasRecord    func()
	hasRecordErr       error
	pause              time.Duration
	created            map[string]time.Time
	failReadAfterWrite bool
	failNextRead       bool
	afterLook          func()
	lookArmed          bool
	clears             int
	lagging            bool
	beforeWrites       *cistore.HeadRecord
	written            bool
	laggedReads        int
}

// bindAnswerWriter makes the pass bind an answerWriter around the writer it binds.
func (h *harness) bindAnswerWriter() *answerWriter {
	h.t.Helper()
	interposed := &answerWriter{created: map[string]time.Time{}}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		interposed.Writer = bound
		return interposed, nil
	}
	return interposed
}

func (w *answerWriter) MaxAge() (time.Duration, error) {
	if w.maxAge != nil {
		return w.maxAge()
	}
	return w.Writer.MaxAge()
}

func (w *answerWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	if hook := w.beforeHasRecord; hook != nil {
		w.beforeHasRecord = nil
		hook()
	}
	if w.hasRecordErr != nil {
		return false, time.Time{}, w.hasRecordErr
	}
	exists, created, err := w.Writer.HasRecord(ctx, owner, repo, number, sha)
	if exists {
		w.created[number] = created
	}
	time.Sleep(w.pause)
	return exists, created, err
}

func (w *answerWriter) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	changed, err := w.Writer.RecordRuns(ctx, observations)
	if w.failReadAfterWrite {
		w.failReadAfterWrite, w.failNextRead = false, true
	}
	if w.afterLook != nil {
		w.lookArmed = true
	}
	w.written = true
	return changed, err
}

func (w *answerWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	carriage, err := w.Writer.CarriesHead(owner, repo, number, sha)
	if hook := w.afterLook; hook != nil && w.lookArmed {
		w.afterLook, w.lookArmed = nil, false
		hook()
	}
	return carriage, err
}

func (w *answerWriter) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (bool, error) {
	w.clears++
	return w.Writer.ClearVerifyStop(ctx, head, stop, stream)
}

func (w *answerWriter) ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error) {
	if w.failNextRead {
		w.failNextRead = false
		return cistore.HeadRecord{}, errors.New("the test fails the read of the record after the writes")
	}
	if w.lagging && w.written && w.beforeWrites != nil {
		w.laggedReads++
		return *w.beforeWrites, nil
	}
	record, err := w.Writer.ReadHead(owner, repo, number, sha)
	if w.lagging && !w.written && err == nil {
		w.beforeWrites = &record
	}
	return record, err
}

// ReadHeadFromLeader is the record read that decides a stamp from the answer (takeUpHead), so the
// fault armed after a RecordRuns fails it as it fails ReadHead; a lagging copy does not reach it.
func (w *answerWriter) ReadHeadFromLeader(owner, repo, number, sha string) (cistore.HeadRecord, error) {
	if w.failNextRead {
		w.failNextRead = false
		return cistore.HeadRecord{}, errors.New("the test fails the read of the record after the writes")
	}
	return w.Writer.ReadHeadFromLeader(owner, repo, number, sha)
}
