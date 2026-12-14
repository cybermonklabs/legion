package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The capture bootstrap: the visits that give each Keep the release before wrote a terminal
// input (store.KeepInput), and the walker that runs them over every document, with the pages that
// retire the capture rows of documents whose rows are gone. A version unit has no recovery route in
// this build: it stays owed, and a visit records nothing for it.
//
// A visit records its units in batches. Each batch reads its units' inputs in a read-only snapshot
// outside the document's owner lock, bounded at captureSnapshotBound, then takes the owner lock in
// a READ COMMITTED transaction, checks again under it that each unit is still owed as it was read,
// and records it; units are cut at the batch's start plus captureUnitBound, and the batch commits
// what it recorded by its start plus captureBatchBound, every moment on the service's clock. A
// unit cut in a batch of several is retried alone; a unit cut while alone, by its snapshot or by a
// recording batch that took the lock within captureLockWindow, is over its bound and gets an
// over-bound attempt row (store.RecordKeepOverBound); every other cut is contention, retried by a
// later visit.

// CaptureVisitPoint names a point of a capture visit where Deps.CaptureVisitPause is called.
type CaptureVisitPoint string

const (
	// CaptureVisitInsideUnlockedRead is in a batch's read-only snapshot, before each unit's read.
	CaptureVisitInsideUnlockedRead CaptureVisitPoint = "inside_unlocked_read"
	// CaptureVisitAfterUnlockedRead is after a batch's snapshot ended, before its recording
	// transaction begins.
	CaptureVisitAfterUnlockedRead CaptureVisitPoint = "after_unlocked_read"
	// CaptureVisitBetweenBatches is after a batch ended, before the next one begins.
	CaptureVisitBetweenBatches CaptureVisitPoint = "between_batches"
	// CaptureVisitInsideUnitTransaction is in a batch's recording transaction, under the owner
	// lock, before each unit's check and record.
	CaptureVisitInsideUnitTransaction CaptureVisitPoint = "inside_unit_transaction"
)

// CaptureVisitKind is who asked for a visit, which each batch's line names.
type CaptureVisitKind string

const (
	CaptureVisitWalker       CaptureVisitKind = "walker"
	CaptureVisitOnDemand     CaptureVisitKind = "on_demand"
	CaptureVisitOnDemandHook CaptureVisitKind = "on_demand_hook"
)

// CaptureUnit names one unit of a document's capture: its kind and its key, a Keep's block id.
type CaptureUnit struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

func keepUnit(blockID string) CaptureUnit { return CaptureUnit{Kind: "keep", Key: blockID} }

func (unit CaptureUnit) String() string { return unit.Kind + ":" + unit.Key }

// CaptureVisit is what one visit of a document did: the units it recorded; the units another
// transaction recorded or changed after the visit read them, for which it wrote nothing; the
// units it left owed (cut, held off by another transaction, or not yet due again after an
// over-bound attempt); and the units it recorded an over-bound attempt for, which are owed too.
type CaptureVisit struct {
	ArtifactID string        `json:"artifact_id"`
	Recorded   []CaptureUnit `json:"recorded"`
	Changed    []CaptureUnit `json:"changed"`
	Owed       []CaptureUnit `json:"owed"`
	OverBound  []CaptureUnit `json:"over_bound"`
}

// CaptureBootstrap is how RunCaptureBootstrap runs.
type CaptureBootstrap struct {
	// Hold keeps the walker from claiming any page, of the bootstrap or of the retirement: each
	// pass logs that it is held and claims nothing. No on-demand visit is held. cmd/dispatch sets
	// it under DISPATCH_TEST_HOLD_CAPTURE_WALKER=1, with the test hooks on.
	Hold bool
	// PageSize is how many documents a page of the bootstrap claims; zero is capturePageSize. Only
	// a test sets another.
	PageSize int
}

const (
	captureSnapshotBound  = 5 * time.Second
	captureBatchBound     = 5 * time.Second
	captureUnitBound      = 4500 * time.Millisecond
	captureLockWindow     = 500 * time.Millisecond
	captureOverBoundRetry = 5 * time.Minute
	captureWalkerMinGap   = time.Second
	captureWalkerRecheck  = time.Minute
	captureWalkerRest     = 5 * time.Minute
	captureRetirementGap  = 5 * time.Minute
	capturePageSize       = 100
	captureRetirementPage = 100
	captureBatchUnits     = 50
)

// pauseCaptureVisit calls Deps.CaptureVisitPause, where a test set one.
func (s *Service) pauseCaptureVisit(ctx context.Context, point CaptureVisitPoint) {
	if s.captureVisitPause != nil {
		s.captureVisitPause(ctx, point)
	}
}

// RunCaptureBootstrap runs the capture walker until ctx ends, as a woken loop with no lease and
// no wake (duty.RunWoken) on the service's clock: a pass at once, then a pass at the time each
// pass returns. Two processes never claim one page: a page's claim holds the walker's progress
// row for update skip locked (store.ClaimCapturePage). A pass that claimed documents and recorded
// a unit asks for the next page after MinGap; one whose claim met another process's asks again in
// captureWalkerRecheck; and one that found nothing to record rests: captureWalkerRest while the
// only units owed have an over-bound attempt younger than captureOverBoundRetry, otherwise
// captureWalkerRecheck while a Keep or a Markdown version is owed, and captureWalkerRest once none
// is, since a build before this one can make new work owed at any time. Each pass also runs the
// retirement page when it is due: at the first pass, and captureRetirementGap after the last page
// that reached the end of its walk.
func (s *Service) RunCaptureBootstrap(ctx context.Context, options CaptureBootstrap) {
	walker := &captureWalker{s: s, options: options}
	duty.RunWoken(ctx, duty.WokenLoop{MinGap: captureWalkerMinGap, Clock: s.clock, Pass: walker.pass})
}

// captureWalker is one process's capture walker: its options and when its next retirement page is
// due, zero before the first.
type captureWalker struct {
	s             *Service
	options       CaptureBootstrap
	retirementDue time.Time
}

func (w *captureWalker) pass(ctx context.Context) time.Time {
	s := w.s
	now := s.clock.Now()
	if w.options.Hold {
		s.log().Info("dispatch: the capture walker is held and claims no page", "process", s.processID)
		return now.Add(captureWalkerRecheck)
	}
	if !now.Before(w.retirementDue) {
		w.retirementDue = w.retire(ctx, now)
	}
	next := w.walk(ctx, now)
	if w.retirementDue.Before(next) {
		return w.retirementDue
	}
	return next
}

// walk claims and visits one page of the bootstrap, and answers when the next pass is due.
func (w *captureWalker) walk(ctx context.Context, now time.Time) time.Time {
	s := w.s
	size := w.options.PageSize
	if size <= 0 {
		size = capturePageSize
	}
	page, claimed, err := store.ClaimCapturePage(ctx, s.store.Pool, size, now.Add(-captureOverBoundRetry))
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: the capture walker could not claim a page", "process", s.processID, "error", err)
		}
		return now.Add(captureWalkerRecheck)
	}
	if !claimed {
		return now.Add(captureWalkerRecheck)
	}
	if len(page.Documents) == 0 {
		return w.rest(ctx)
	}
	s.log().Info("dispatch: the capture walker claimed a page", "process", s.processID, "build", s.recordingBuild(),
		"cycle", page.Cycle, "documents", page.Documents)
	recorded := 0
	for _, document := range page.Documents {
		visit, err := s.visitCaptureInputs(ctx, document, CaptureVisitWalker)
		recorded += len(visit.Recorded)
		if err != nil {
			if ctx.Err() != nil {
				return now
			}
			s.log().Error("dispatch: the capture walker's visit failed; the document stays owed", "process", s.processID,
				"artifact_id", document, "error", err)
		}
	}
	if recorded > 0 {
		return now
	}
	return w.rest(ctx)
}

// rest is when a pass that recorded nothing runs again (RunCaptureBootstrap).
func (w *captureWalker) rest(ctx context.Context) time.Time {
	s := w.s
	now := s.clock.Now()
	rest, err := store.ReadCaptureRest(ctx, s.store.Pool, now.Add(-captureOverBoundRetry))
	switch {
	case err != nil:
		if ctx.Err() == nil {
			s.log().Error("dispatch: the capture walker could not read what remains owed", "process", s.processID, "error", err)
		}
		return now.Add(captureWalkerRecheck)
	case rest.OwedKeeps && !rest.Attemptable:
		return now.Add(captureOverBoundRetry)
	case rest.OwedKeeps || rest.OwedVersions:
		return now.Add(captureWalkerRecheck)
	}
	return now.Add(captureWalkerRest)
}

// retire claims and runs one retirement page, and answers when the next one is due: the capture
// rows and retention copies of each document whose artifacts row is gone, the retention copies no
// version of a standing document needs, the over-bound attempts of Keeps that owe nothing, and the
// carry captures of reviews whose rows are gone, each in a statement of its own.
func (w *captureWalker) retire(ctx context.Context, now time.Time) time.Time {
	s := w.s
	pool := s.store.Pool
	page, claimed, err := store.ClaimCaptureRetirementPage(ctx, pool, captureRetirementPage)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: the capture walker could not claim a retirement page", "process", s.processID, "error", err)
		}
		return now.Add(captureWalkerRecheck)
	}
	if !claimed {
		return now.Add(captureWalkerRecheck)
	}
	var removed int64
	var removedDocuments, removedReviews []string
	for _, document := range page.Documents {
		var n int64
		switch {
		case document.Gone:
			if n, err = store.RetireRemovedDocumentCaptureRows(ctx, pool, document.ArtifactID); err == nil && n > 0 {
				removedDocuments = append(removedDocuments, document.ArtifactID)
			}
		case document.Copies:
			n, err = store.RetireCaptureRetention(ctx, pool, document.ArtifactID)
		}
		if err == nil && document.OverBound && !document.Gone {
			var settled int64
			settled, err = store.RetireSettledKeepOverBounds(ctx, pool, document.ArtifactID)
			n += settled
		}
		removed += n
		if err != nil {
			if ctx.Err() != nil {
				return now
			}
			s.log().Error("dispatch: the capture walker could not retire a document's rows", "process", s.processID,
				"artifact_id", document.ArtifactID, "error", err)
		}
	}
	for _, review := range page.Reviews {
		if !review.Gone {
			continue
		}
		n, err := store.RetireRemovedReviewCapture(ctx, pool, review.ReviewID)
		if err != nil {
			if ctx.Err() != nil {
				return now
			}
			s.log().Error("dispatch: the capture walker could not retire a removed review's capture", "process", s.processID,
				"review_id", review.ReviewID, "error", err)
			continue
		}
		if n > 0 {
			removed += n
			removedReviews = append(removedReviews, review.ReviewID)
		}
	}
	if removed > 0 {
		s.log().Info("dispatch: the capture walker retired capture rows", "process", s.processID, "rows", removed,
			"removed_documents", removedDocuments, "removed_reviews", removedReviews)
	}
	if len(page.Documents) == captureRetirementPage || len(page.Reviews) == captureRetirementPage {
		return now
	}
	return now.Add(captureRetirementGap)
}

// VisitCaptureInputs visits the document artifactID on demand, as the walker visits it, and
// answers what it did: each Keep that owes an input is recorded, in bounded batches under the
// document's owner lock, unless another transaction records or changes it first. An over-bound
// attempt does not hold it off. It takes no lease, and runs outside any write transaction of its
// caller.
func (s *Service) VisitCaptureInputs(ctx context.Context, artifactID string) (CaptureVisit, error) {
	return s.visitCaptureInputs(ctx, artifactID, CaptureVisitOnDemand)
}

// RunCaptureVisitHook is the test hook's on-demand visit of artifactID (VisitCaptureInputs), or
// ErrTestHooksOff on a service built without Deps.TestHooks, which visits nothing.
func (s *Service) RunCaptureVisitHook(ctx context.Context, artifactID string) (CaptureVisit, error) {
	if s.hooks == nil {
		return CaptureVisit{}, ErrTestHooksOff
	}
	return s.visitCaptureInputs(ctx, artifactID, CaptureVisitOnDemandHook)
}

// pendingKeep is a Keep a visit still means to record, and whether its next batch takes it alone.
type pendingKeep struct {
	blockID string
	alone   bool
}

func (s *Service) visitCaptureInputs(ctx context.Context, artifactID string, kind CaptureVisitKind) (CaptureVisit, error) {
	visit := CaptureVisit{ArtifactID: artifactID, Recorded: []CaptureUnit{}, Changed: []CaptureUnit{}, Owed: []CaptureUnit{}, OverBound: []CaptureUnit{}}
	owed, err := store.OwedKeeps(ctx, s.store.Pool, artifactID)
	if err != nil {
		return visit, err
	}
	var pending []pendingKeep
	for _, keep := range owed {
		if keep.OverBoundAt != nil && kind == CaptureVisitWalker {
			now := s.clock.Now()
			due := now.Add(-captureOverBoundRetry)
			retaken := false
			if !keep.OverBoundAt.After(due) {
				if retaken, err = store.RetakeKeepOverBound(ctx, s.store.Pool, artifactID, keep.BlockID, now, due); err != nil {
					return visit, err
				}
			}
			if !retaken {
				visit.Owed = append(visit.Owed, keepUnit(keep.BlockID))
				continue
			}
		}
		pending = append(pending, pendingKeep{blockID: keep.BlockID})
	}
	oweRest := func() {
		for _, unit := range pending {
			visit.Owed = append(visit.Owed, keepUnit(unit.blockID))
		}
	}
	for first := true; len(pending) > 0; first = false {
		if !first {
			s.pauseCaptureVisit(ctx, CaptureVisitBetweenBatches)
		}
		if err := ctx.Err(); err != nil {
			oweRest()
			return visit, err
		}
		batch := []string{pending[0].blockID}
		for _, unit := range pending[1:] {
			if pending[0].alone || unit.alone || len(batch) == captureBatchUnits {
				break
			}
			batch = append(batch, unit.blockID)
		}
		pending = pending[len(batch):]
		snapshot, err := s.readKeepUnits(ctx, artifactID, batch)
		if err != nil {
			pending = append(asPending(batch), pending...)
			oweRest()
			return visit, err
		}
		visit.Changed = append(visit.Changed, snapshot.settled...)
		prepared := snapshot.prepared
		if snapshot.cut && len(batch) == 1 {
			if err := s.overBound(ctx, &visit, artifactID, batch[0], store.CaptureBoundUnlockedRead); err != nil {
				oweRest()
				return visit, err
			}
			continue
		}
		var retry []pendingKeep
		if snapshot.cut {
			retry = asPending(batch[snapshot.read:])
			retry[0].alone = true
		}
		if len(prepared) > 0 {
			s.pauseCaptureVisit(ctx, CaptureVisitAfterUnlockedRead)
			result, err := s.recordKeepUnits(ctx, artifactID, kind, prepared)
			if err != nil {
				pending = append(append(asPending(blockIDsOf(prepared)), retry...), pending...)
				oweRest()
				return visit, err
			}
			visit.Recorded = append(visit.Recorded, result.recorded...)
			visit.Changed = append(visit.Changed, result.changed...)
			switch {
			case result.contention:
				pending = append(append(asPending(blockIDsOf(prepared[result.processed:])), retry...), pending...)
				oweRest()
				return visit, nil
			case result.cut && len(prepared) == 1 && !result.lateLock:
				if err := s.overBound(ctx, &visit, artifactID, prepared[0].keep.BlockID, store.CaptureBoundRecording); err != nil {
					pending = append(retry, pending...)
					oweRest()
					return visit, err
				}
			case result.cut && len(prepared) == 1:
				pending = append(append(asPending(blockIDsOf(prepared)), retry...), pending...)
				oweRest()
				return visit, nil
			case result.cut:
				again := asPending(blockIDsOf(prepared[result.processed:]))
				again[0].alone = true
				retry = append(again, retry...)
			}
		}
		pending = append(retry, pending...)
	}
	return visit, nil
}

// asPending is blockIDs as units owed a batch of any size; a caller marks the one to retry alone.
func asPending(blockIDs []string) []pendingKeep {
	units := make([]pendingKeep, len(blockIDs))
	for index, blockID := range blockIDs {
		units[index] = pendingKeep{blockID: blockID}
	}
	return units
}

func blockIDsOf(prepared []preparedKeep) []string {
	ids := make([]string, len(prepared))
	for index, unit := range prepared {
		ids[index] = unit.keep.BlockID
	}
	return ids
}

// overBound records the over-bound attempt of the Keep of blockID, in a short transaction of its
// own under the document's owner lock, and notes it on visit. The unit stays owed.
func (s *Service) overBound(ctx context.Context, visit *CaptureVisit, artifactID, blockID string, bound store.CaptureBound) error {
	visit.Owed = append(visit.Owed, keepUnit(blockID))
	writeCtx, cancel := s.clock.WithTimeout(ctx, captureBatchBound)
	defer cancel()
	tx, err := s.store.Pool.BeginTx(writeCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the over-bound attempt of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := lockArtifactOwner(writeCtx, tx, artifactID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	written, err := store.RecordKeepOverBound(writeCtx, tx, artifactID, blockID, bound, s.recordingBuild(), s.clock.Now())
	if err != nil {
		return err
	}
	if err := tx.Commit(writeCtx); err != nil {
		return fmt.Errorf("commit the over-bound attempt of the Keep of block %s of %s: %w", blockID, artifactID, err)
	}
	if written {
		visit.OverBound = append(visit.OverBound, keepUnit(blockID))
		s.log().Warn("dispatch: a capture unit is over its bound and stays owed", "process", s.processID,
			"build", s.recordingBuild(), "artifact_id", artifactID, "unit", keepUnit(blockID).String(), "bound", string(bound))
	}
	return nil
}

// preparedKeep is a Keep a batch's snapshot read as owed and the input it prepared for it.
type preparedKeep struct {
	keep  store.OwedKeep
	input store.KeepInput
}

// cutBy reports whether bounded, a context of ctx, ended by its own deadline while ctx stands.
func cutBy(ctx, bounded context.Context) bool {
	return bounded.Err() != nil && ctx.Err() == nil
}

// keepSnapshot is what a batch's snapshot read: the input it prepared for each Keep still owed,
// the Keeps that owed nothing any more, how many of the batch it read, and whether its bound cut
// it at the batch's unit after those.
type keepSnapshot struct {
	prepared []preparedKeep
	settled  []CaptureUnit
	read     int
	cut      bool
}

// readKeepUnits reads the Keeps of batch, in order, in a read-only snapshot outside the owner lock
// bounded at captureSnapshotBound, and prepares the input of each that is still owed
// (keptSources.recover).
func (s *Service) readKeepUnits(ctx context.Context, artifactID string, batch []string) (keepSnapshot, error) {
	var snapshot keepSnapshot
	readCtx, cancel := s.clock.WithDeadline(ctx, s.clock.Now().Add(captureSnapshotBound))
	defer cancel()
	tx, err := s.store.Pool.BeginTx(readCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		if cutBy(ctx, readCtx) {
			snapshot.cut = true
			return snapshot, nil
		}
		return keepSnapshot{}, fmt.Errorf("begin the capture read of %s: %w", artifactID, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	sources := &keptSources{s: s, tx: tx, artifactID: artifactID, versions: map[int]*pmdoc.Node{}}
	for _, blockID := range batch {
		s.pauseCaptureVisit(ctx, CaptureVisitInsideUnlockedRead)
		if cutBy(ctx, readCtx) {
			snapshot.cut = true
			return snapshot, nil
		}
		keep, owed, err := store.ReadOwedKeep(readCtx, tx, artifactID, blockID)
		var input store.KeepInput
		if err == nil && owed {
			input, err = sources.recover(readCtx, keep)
		}
		if err != nil {
			if cutBy(ctx, readCtx) {
				snapshot.cut = true
				return snapshot, nil
			}
			return keepSnapshot{}, err
		}
		if owed {
			snapshot.prepared = append(snapshot.prepared, preparedKeep{keep: keep, input: input})
		} else {
			snapshot.settled = append(snapshot.settled, keepUnit(blockID))
		}
		snapshot.read++
	}
	return snapshot, nil
}

// keepBatch is what a recording batch did: the units it recorded, the units it found changed or
// recorded by another transaction, how many of its prepared units it reached, whether the unit
// deadline cut the one it reached next, whether it took the owner lock after captureLockWindow,
// and whether contention left it nothing to commit: its lock wait was cut, or its commit missed
// its deadline.
type keepBatch struct {
	recorded   []CaptureUnit
	changed    []CaptureUnit
	processed  int
	cut        bool
	lateLock   bool
	contention bool
}

// recordKeepUnits records prepared in one READ COMMITTED transaction under the document's owner
// lock: each Keep still owed as its snapshot read it gets its prepared input and loses its
// over-bound attempt. It logs one line for the batch once it commits.
func (s *Service) recordKeepUnits(ctx context.Context, artifactID string, kind CaptureVisitKind, prepared []preparedKeep) (keepBatch, error) {
	var batch keepBatch
	start := s.clock.Now()
	commitCtx, cancelCommit := s.clock.WithDeadline(ctx, start.Add(captureBatchBound))
	defer cancelCommit()
	unitCtx, cancelUnits := s.clock.WithDeadline(ctx, start.Add(captureUnitBound))
	defer cancelUnits()
	tx, err := s.store.Pool.BeginTx(unitCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		if cutBy(ctx, unitCtx) {
			batch.contention = true
			return batch, nil
		}
		return batch, fmt.Errorf("begin the capture batch of %s: %w", artifactID, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := lockArtifactOwner(unitCtx, tx, artifactID); err != nil {
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			batch.changed = unitsOf(prepared)
			batch.processed = len(prepared)
			return batch, nil
		case cutBy(ctx, unitCtx):
			batch.contention = true
			return batch, nil
		}
		return batch, err
	}
	batch.lateLock = s.clock.Now().After(start.Add(captureLockWindow))
	for _, unit := range prepared {
		s.pauseCaptureVisit(ctx, CaptureVisitInsideUnitTransaction)
		if cutBy(ctx, unitCtx) {
			batch.cut = true
			break
		}
		recorded, err := recordKeepUnit(unitCtx, tx, unit)
		if err != nil {
			if cutBy(ctx, unitCtx) {
				batch.cut = true
				break
			}
			return keepBatch{}, err
		}
		if recorded {
			batch.recorded = append(batch.recorded, keepUnit(unit.keep.BlockID))
		} else {
			batch.changed = append(batch.changed, keepUnit(unit.keep.BlockID))
		}
		batch.processed++
	}
	if batch.cut && batch.processed == 0 {
		return keepBatch{cut: true, lateLock: batch.lateLock}, nil
	}
	if err := tx.Commit(commitCtx); err != nil {
		if cutBy(ctx, commitCtx) {
			return keepBatch{contention: true}, nil
		}
		return keepBatch{}, fmt.Errorf("commit the capture batch of %s: %w", artifactID, err)
	}
	units := make([]string, len(batch.recorded))
	for index, unit := range batch.recorded {
		units[index] = unit.String()
	}
	s.log().Info("dispatch: a capture visit committed a batch", "visit", string(kind), "process", s.processID,
		"build", s.recordingBuild(), "artifact_id", artifactID, "units", units,
		"started_at", start, "committed_at", s.clock.Now())
	return batch, nil
}

func unitsOf(prepared []preparedKeep) []CaptureUnit {
	units := make([]CaptureUnit, len(prepared))
	for index, unit := range prepared {
		units[index] = keepUnit(unit.keep.BlockID)
	}
	return units
}

// recordKeepUnit records unit's prepared input in tx, under the owner lock, where its Keep still
// stands as its snapshot read it and holds no input, and deletes its over-bound attempt; it
// reports whether it recorded.
func recordKeepUnit(ctx context.Context, tx pgx.Tx, unit preparedKeep) (bool, error) {
	owed, err := store.KeepStillOwed(ctx, tx, unit.keep)
	if err != nil || !owed {
		return false, err
	}
	if err := store.InsertKeepInput(ctx, tx, unit.input); err != nil {
		return false, err
	}
	if err := store.DeleteKeepOverBound(ctx, tx, unit.keep.ArtifactID, unit.keep.BlockID); err != nil {
		return false, err
	}
	return true, nil
}

// keptSources are the trees a batch's snapshot reads a document's Keeps against, each read once:
// the stored document at its head, and each Markdown version, newest first.
type keptSources struct {
	s          *Service
	tx         pgx.Tx
	artifactID string
	head       *pmdoc.Node
	headRead   bool
	numbers    []int
	listed     bool
	versions   map[int]*pmdoc.Node
}

// The selections a recovered Keep's bytes match under: the decision block's own words
// (refs.DecisionWords), the selection and serialization a node Keep's sum covers, or the
// section a heading opens in a decisions document as its Keep cut it (decisionSectionsOf,
// sectionText). Each is named with the revision of its rule.
const (
	keptNodeReader    = "docs.legacy Keep recovery: the decision block's own words r1"
	keptHeadingReader = "docs.legacy Keep recovery: the decisions document section r1"
)

// keptRenderer names the serializer of the matched bytes: this build's renderer and schema.
func keptRenderer() string {
	return fmt.Sprintf("pmdoc renderer %d schema %d", pmdoc.RendererVersion, pmdoc.SchemaVersion())
}

// keptSelector repeats the selection a recovered Keep's bytes were read under: Path names the
// selection, BlockID the Keep's block, ReadFrom the tree (the stored document at its head, or a
// version), Version that version, and BlockIDs a heading section's blocks.
type keptSelector struct {
	Path     string   `json:"path"`
	BlockID  string   `json:"block_id"`
	ReadFrom string   `json:"read_from"`
	Version  int      `json:"version,omitempty"`
	BlockIDs []string `json:"block_ids,omitempty"`
}

// recover is the terminal input of keep, a Keep the release before wrote, bound to its row: the
// bytes of the first tree whose selection hashes to the Keep's sum, the stored document at its
// head and then each version newest first, as recorded text, which compares as bytes and is never
// native; and where no tree's bytes match, unconfirmed_shown_changed, with no input and no
// digest. The version the row names as changed_version is read only as one of the versions.
func (k *keptSources) recover(ctx context.Context, keep store.OwedKeep) (store.KeepInput, error) {
	input := store.KeepInput{
		ArtifactID: keep.ArtifactID, BlockID: keep.BlockID, ChangedVersion: keep.ChangedVersion,
		KeptBy: keep.KeptBy, KeptAt: keep.KeptAt, TextSHA256: keep.TextSHA256,
		Basis: store.KeepInputUnconfirmedShownChanged,
	}
	head, err := k.storedHead(ctx)
	if err != nil {
		return store.KeepInput{}, err
	}
	if matched, err := matchKept(head, keep, keptSelector{ReadFrom: "stored_head"}, &input); matched || err != nil {
		return input, err
	}
	numbers, err := k.versionNumbers(ctx)
	if err != nil {
		return store.KeepInput{}, err
	}
	for _, number := range numbers {
		tree, err := k.version(ctx, number)
		if err != nil {
			return store.KeepInput{}, err
		}
		if matched, err := matchKept(tree, keep, keptSelector{ReadFrom: "version", Version: number}, &input); matched || err != nil {
			return input, err
		}
	}
	return input, nil
}

// storedHead is the stored document at its head, nil where its history does not load or does
// not read back as the schema: its Keeps are then matched against its versions alone.
func (k *keptSources) storedHead(ctx context.Context) (*pmdoc.Node, error) {
	if !k.headRead {
		tree, err := k.s.storedTree(ctx, k.artifactID)
		switch {
		case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema), errors.Is(err, ErrDocNewerContent):
			tree = nil
		case err != nil:
			return nil, fmt.Errorf("read the stored document %s for its Keeps: %w", k.artifactID, err)
		}
		k.head, k.headRead = tree, true
	}
	return k.head, nil
}

func (k *keptSources) versionNumbers(ctx context.Context) ([]int, error) {
	if !k.listed {
		rows, err := k.tx.Query(ctx, `
			select number from artifact_versions where artifact_id = $1::uuid and markdown is not null order by number desc`, k.artifactID)
		if err != nil {
			return nil, fmt.Errorf("list the versions of %s for its Keeps: %w", k.artifactID, err)
		}
		if k.numbers, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return nil, fmt.Errorf("list the versions of %s for its Keeps: %w", k.artifactID, err)
		}
		k.listed = true
	}
	return k.numbers, nil
}

// version is the tree of version number's Markdown, nil where it does not read back.
func (k *keptSources) version(ctx context.Context, number int) (*pmdoc.Node, error) {
	if tree, read := k.versions[number]; read {
		return tree, nil
	}
	var markdown string
	if err := k.tx.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`,
		k.artifactID, number).Scan(&markdown); err != nil {
		return nil, fmt.Errorf("read version %d of %s for its Keeps: %w", number, k.artifactID, err)
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		tree = nil
	}
	k.versions[number] = tree
	return tree, nil
}

// matchKept sets input to the recorded text of keep read off tree under selector, and reports
// whether tree's bytes match the Keep's sum: the decision block of the Keep's id, else the section
// its heading opens.
func matchKept(tree *pmdoc.Node, keep store.OwedKeep, selector keptSelector, input *store.KeepInput) (bool, error) {
	if tree == nil {
		return false, nil
	}
	selector.BlockID = keep.BlockID
	var decision *pmdoc.Node
	pmdoc.Walk(tree, func(block *pmdoc.Node) bool {
		if block.Type == refs.DecisionSupertag && refs.TypedBlockID(block) == keep.BlockID {
			decision = block
		}
		return decision == nil
	})
	if decision != nil {
		words, err := refs.DecisionWords(decision)
		if err == nil && decisionread.TextSum(words) == keep.TextSHA256 {
			selector.Path = "node"
			return true, recordedText(input, words, keptNodeReader, selector, decision)
		}
	}
	for _, section := range decisionSectionsOf(tree) {
		if section.headingID() != keep.BlockID || section.replaced {
			continue
		}
		markdown, offsets, err := renderTreeWithOffsets(tree)
		if err != nil {
			return false, nil
		}
		ids := section.blockIDs()
		text, found := sectionText(markdown, blockRanges(offsets), ids)
		if !found || decisionread.TextSum(text) != keep.TextSHA256 {
			return false, nil
		}
		selector.Path, selector.BlockIDs = "heading", ids
		return true, recordedText(input, text, keptHeadingReader, selector, keptSectionDocument(tree, section))
	}
	return false, nil
}

// recordedText sets input to recorded text: bytes, read under reader and selector, and the
// DecisionContentDigest of digested, the input those bytes were read off as the digest takes it.
func recordedText(input *store.KeepInput, bytes, reader string, selector keptSelector, digested *pmdoc.Node) error {
	digest, err := pmdoc.DecisionContentDigest(digested)
	if err != nil {
		return fmt.Errorf("digest the recorded text of the Keep of block %s of %s: %w", input.BlockID, input.ArtifactID, err)
	}
	encoded, err := json.Marshal(selector)
	if err != nil {
		return fmt.Errorf("encode the selector of the Keep of block %s of %s: %w", input.BlockID, input.ArtifactID, err)
	}
	input.Basis = store.KeepInputRecordedText
	input.ConsumedBytes = []byte(bytes)
	input.ReaderIdentity, input.RendererIdentity = reader, keptRenderer()
	input.Selector = encoded
	input.ContentDigest = &digest
	input.ContentRevisionP, input.ContentRevisionS = pmdoc.FirstContentRevision.P, pmdoc.FirstContentRevision.S
	return nil
}

// keptSectionDocument is the doc a heading Keep's section is digested as
// (pmdoc.DecisionContentDigest): the section's heading and blocks, then each footnote definition
// of tree's top level outside the section that a block of the section refers to.
func keptSectionDocument(tree *pmdoc.Node, section decisionSection) *pmdoc.Node {
	blocks := append([]*pmdoc.Node{section.heading}, section.body...)
	referred := map[string]bool{}
	for _, block := range blocks {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type == "footnote_reference" {
				if attrs, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok {
					if label, held := attrs.Label.Get(); held {
						referred[label] = true
					}
				}
			}
			return true
		})
	}
	document := &pmdoc.Node{Type: "doc", Children: slices.Clone(blocks)}
	for _, block := range tree.Children {
		if block.Type != "footnote_definition" || slices.Contains(section.body, block) {
			continue
		}
		if attrs, ok := block.Attrs.Core.(pmdoc.FootnoteAttrs); ok {
			if label, held := attrs.Label.Get(); held && referred[label] {
				document.Children = append(document.Children, block)
			}
		}
	}
	return document
}

// RemoveDocumentCaptureRows deletes, in tx, every capture row and retention copy of the document
// artifactID (store.DeleteDocumentCaptureRows): the cleanup a physical removal of the document
// runs in its own transaction, before it deletes the document's reviews. The lifetime guards
// judge the deletes at the commit, which passes once tx has removed their owners; a transaction
// that removes them not refuses there. A removal by a build that runs none of this code leaves
// the rows to the walker's retirement page, which deletes them with the same statement.
func RemoveDocumentCaptureRows(ctx context.Context, tx pgx.Tx, artifactID string) error {
	_, err := store.DeleteDocumentCaptureRows(ctx, tx, artifactID)
	return err
}
