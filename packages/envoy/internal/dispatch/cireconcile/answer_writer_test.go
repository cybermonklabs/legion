package cireconcile

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type answerWriter struct {
	Writer
	maxAge             func() (time.Duration, error)
	beforeHasRecord    func()
	hasRecordErr       error
	afterHasRecord     func(number string, created time.Time)
	created            map[string]time.Time
	failReadAfterWrite bool
	failNextRead       bool
	failLookAfterWrite bool
	failNextLook       bool
	duringFailedLook   func()
	headRunsErr        error
	afterLook          func()
	lookArmed          bool
	clears             int
	lagging            bool
	beforeWrites       *cistore.HeadRecord
	written            bool
	laggedReads        int
}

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
		if hook := w.afterHasRecord; hook != nil {
			hook(number, created)
		}
	}
	return exists, created, err
}

func (w *answerWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	changed, err := w.Writer.RecordHeadRuns(ctx, head, observations)
	if err == nil && w.headRunsErr != nil {
		err, w.headRunsErr = w.headRunsErr, nil
	}
	if w.failReadAfterWrite {
		w.failReadAfterWrite, w.failNextRead = false, true
	}
	if w.failLookAfterWrite {
		w.failLookAfterWrite, w.failNextLook = false, true
	}
	if w.afterLook != nil {
		w.lookArmed = true
	}
	w.written = true
	return changed, err
}

func (w *answerWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	if w.failNextLook {
		w.failNextLook = false
		if hook := w.duringFailedLook; hook != nil {
			w.duringFailedLook = nil
			hook()
		}
		return cistore.Carriage{}, errors.New("the test fails the look into the bucket after the writes")
	}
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

func (w *answerWriter) ReadHeadFromLeader(owner, repo, number, sha string) (cistore.HeadRecord, error) {
	if w.failNextRead {
		w.failNextRead = false
		return cistore.HeadRecord{}, errors.New("the test fails the read of the record after the writes")
	}
	return w.Writer.ReadHeadFromLeader(owner, repo, number, sha)
}
