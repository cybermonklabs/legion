package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const shutdownCursorWait = 100 * time.Millisecond

var errDocumentRoomHeld = errors.New("another write held the document's lock for the whole wait")

type stampedDocument struct {
	tree    *pmdoc.Node
	renamed []stampedAsk
	places  settledPlaces
}

func (s *Service) stampDocument(ctx context.Context, doc *crdt.Doc, origin any, marks []anchoredMark, at func(), changes func() error) (stampedDocument, error) {
	return stampDocumentWith(doc, marks, at, nil, func(rewrite liveRewrite) error {
		return s.transactWithinItemLimit(ctx, doc, rewrite, origin, changes)
	})
}

func stampDocumentWith(doc *crdt.Doc, marks []anchoredMark, at func(), mint func() string, transact func(rewrite liveRewrite) error) (stampedDocument, error) {
	var stamped stampedDocument
	var decideErr error
	tree, err := rewriteLiveWith(doc, func(live *pmdoc.Node) bool {
		if at != nil {
			at()
		}
		var decision placeDecision
		if decision, decideErr = decidePlaces(live, marks); decideErr != nil {
			return false
		}
		var minted int
		minted, stamped.renamed = stampAskBlockIDsWith(live, mint)
		if decideErr = decision.nameBlocks(live); decideErr != nil {
			return false
		}
		stamped.places = decision.settledPlaces
		kept, unmarked := pmdoc.KeepMarksWithin(live, decision.kept)
		*live = *kept
		return minted > 0 || unmarked
	}, writeJudged, transact)
	if err == nil {
		err = decideErr
	}
	if err != nil {
		return stampedDocument{}, err
	}
	stamped.tree = tree
	return stamped, nil
}

func (s *Service) commitSettlement(ctx context.Context, tx pgx.Tx, ledger *Ledger, room string, committed authorCapture, ended func(error)) (advanced bool, err error) {
	captures := []roomCapture{{room: room, capture: committed}}
	var appended []persistence.Version
	var inFlight []inFlightRun
	exposedRepair := false
	defer func() {
		resolveInFlightRuns(inFlight, false)
		s.serviceSeams.runAfterSettleCommitFailed(room, err)
	}()
	flush := ledger.flushFor(room)
	if flush != nil {
		appended = flush.appended(nil)
		advanced = len(appended) > 0
		exposedRepair = len(flush.repairs) > 0
		if advanced {
			inFlight = recordInFlightRun(inFlight, flush.cursor, appended, inFlightHeld)
		}
		captures = append(captures, flushCapture(flush))
	}
	ledger.flushes = nil
	s.serviceSeams.runBeforeSettleCommit(room)
	s.safeDeleteHooks.AwaitSettlementCommit(ctx, room)
	if err = s.commitConsuming(ctx, ledger.stampingCommit(tx.Commit), captures, func(err error) []roomFailure {
		if ended != nil {
			ended(err)
		}
		if err == nil || !advanced {
			return nil
		}
		if !exposedRepair && store.CommitStoredNothing(err) {
			advanced = false
			return nil
		}
		return []roomFailure{{attempt: ledger.attempt, room: room, state: flush.state, cause: fmt.Errorf("commit document updates and repairs: %w", err)}}
	}); err != nil {
		return advanced, err
	}
	resolveInFlightRuns(inFlight, true)
	inFlight = nil
	ledger.publishSignals()
	ledger.countLeftIndexes()
	if advanced {
		s.noteStoredUpdates(room, int64(appended[len(appended)-1]))
	}
	return advanced, nil
}

func lockDocumentRoomWithin(ctx context.Context, tx pgx.Tx, room string, within time.Duration) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("open the savepoint of the document cursor lock's wait: %w", err)
	}
	var previous string
	wait := &pgx.Batch{}
	wait.Queue(`select current_setting('lock_timeout')`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&previous)
	})
	wait.Queue(`select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", within.Milliseconds()))
	var locks advisorystore.Batch
	locks.Queue(wait, advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction))
	err = locks.Send(ctx, savepoint, wait).Close()
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
			return fmt.Errorf("leave the document cursor lock's wait: %w", err)
		}
		return errDocumentRoomHeld
	}
	if err != nil {
		return fmt.Errorf("lock document cursor: %w", err)
	}
	if _, err := savepoint.Exec(ctx, `select set_config('lock_timeout', $1, true)`, previous); err != nil {
		return fmt.Errorf("restore lock_timeout after the document cursor lock: %w", err)
	}
	if err := savepoint.Commit(ctx); err != nil {
		return fmt.Errorf("release the savepoint of the document cursor lock's wait: %w", err)
	}
	return nil
}
