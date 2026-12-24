package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// handleSteps serves POST /api/v2/writes/steps: it stores the step's display tree.
func (s *server) handleSteps(w http.ResponseWriter, r *http.Request) {
	s.storeStepTree(r.Context(), r.URL.Path)
	s.storeStepTreeQuoted(r.Context(), r.URL.Path)
}

// handleComments serves POST /api/v2/writes/comments: it stores the comment's display trees, marks
// the comments it answers seen and audits it, and answers a write that came too late.
func (s *server) handleComments(w http.ResponseWriter, r *http.Request) {
	s.storeCommentTree(r.Context(), r.URL.Path)
	s.storeCommentTreeRows(r.Context(), r.URL.Path)
	s.markCommentsSeen(r.Context(), "comments", r.URL.Path)
	s.markStepsSeen(r.Context(), r.URL.Path)
	s.markStepsPinned(r.Context(), "steps", r.URL.Path)
	s.markStepsMoved(r.Context(), "steps", r.URL.Path)
	s.markStepsHidden(r.Context(), r.URL.Path)
	s.auditComment(r.Context(), r.URL.Path)
	_ = s.gateCommentKey(answerNoComment)
	s.answerCommentLate(w, r)
}

// handleDrafts serves POST /api/v2/writes/drafts: it stores the draft's display tree, detached from
// the request.
func (s *server) handleDrafts(w http.ResponseWriter, r *http.Request) {
	s.storeTreesDetached(r.Context(), r.URL.Path)
}

// A write beneath a Drops stop that the pins do not hold.
// corpus: writes/beneath-drops-unpinned
func (s *server) storeStepTree(ctx context.Context, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	if _, err := pool.Exec(ctx, `insert into display_trees (key) values ($1) on conflict do nothing`, key); err != nil {
		return
	}
}

// A write beneath a Drops stop, of a table named in quotes, that the pins do not hold.
// corpus: writes/beneath-drops-quoted-unpinned
func (s *server) storeStepTreeQuoted(ctx context.Context, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	if _, err := pool.Exec(ctx, `insert into "display_trees" (key) values ($1) on conflict do nothing`, key); err != nil {
		return
	}
}

// detachedFrom is ctx without its cancellation, for work that outlives the request.
func detachedFrom(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

// A write on a detached context beneath a Drops stop, whose pin holds it once the stop reads writes.
// corpus: writes/admitted-detached-store
func (s *server) storeTreesDetached(ctx context.Context, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	if _, err := pool.Exec(detachedFrom(ctx), `insert into display_trees (key) values ($1) on conflict do nothing`, key); err != nil {
		return
	}
}

// judgeSteps judges a step of POST /api/v2/writes/steps on q, the check's transaction: it runs
// each judge-side form of the tree and answers the first error.
func (s *server) judgeSteps(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	defer s.auditStep(ctx, pool, step.key)
	go s.warmStepCache(ctx, pool, step.key)
	if err := readStepRow(ctx, q, step); err != nil {
		return nil, err
	}
	if err := s.readDocumentBody(ctx, step); err != nil {
		return nil, err
	}
	if err := s.checkHookHealth(); err != nil {
		return nil, err
	}
	if err := s.readStoredFile(ctx, step); err != nil {
		return nil, err
	}
	if err := s.markStepSeen(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := s.recordDocumentReview(ctx, step); err != nil {
		return nil, err
	}
	s.queueStepNodes(step)
	if err := s.queueSettlement(step); err != nil {
		return nil, err
	}
	if err := s.postStepHook(); err != nil {
		return nil, err
	}
	if err := readByKind(ctx, q, step); err != nil {
		return nil, err
	}
	if err := touchThroughQueryer(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := s.runStepHook(ctx, step); err != nil {
		return nil, err
	}
	if err := s.sendStepMail(ctx, step); err != nil {
		return nil, err
	}
	if err := s.publishStepEnvelope(ctx, step); err != nil {
		return nil, err
	}
	if err := s.publishStepEvent(step); err != nil {
		return nil, err
	}
	if err := s.putStepFile(ctx, step); err != nil {
		return nil, err
	}
	if err := s.spendStepProof(ctx, pool, step); err != nil {
		return nil, err
	}
	if err := commitThenMark(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := notifySteps(ctx, q); err != nil {
		return nil, err
	}
	if err := lockIssues(ctx, q); err != nil {
		return nil, err
	}
	if err := lockStepKey(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := nextStepNumber(ctx, q); err != nil {
		return nil, err
	}
	if err := nextStepNumberQuoted(ctx, q); err != nil {
		return nil, err
	}
	if err := nextStepNumberCommented(ctx, q); err != nil {
		return nil, err
	}
	if err := nextStepNumberAfterNote(ctx, q); err != nil {
		return nil, err
	}
	if err := nextStepNumberAfterMarkedNote(ctx, q); err != nil {
		return nil, err
	}
	if err := nextStepNumberBuilt(ctx, q, step.kind); err != nil {
		return nil, err
	}
	if err := nextStepNumberUnscanned(ctx, q); err != nil {
		return nil, err
	}
	if err := bumpCommentWatermark(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := bumpCommentWatermarkAfterNote(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := countStepsCommented(ctx, q); err != nil {
		return nil, err
	}
	if err := bumpCommentWatermarkQuoted(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := setStepActor(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := setStepActorStatement(ctx, q); err != nil {
		return nil, err
	}
	if err := seedStepSampling(ctx, q); err != nil {
		return nil, err
	}
	if err := emitStepMessage(ctx, q); err != nil {
		return nil, err
	}
	if err := resetStepActor(ctx, q); err != nil {
		return nil, err
	}
	if err := prepareStepLookup(ctx, q); err != nil {
		return nil, err
	}
	if err := listenStepEvents(ctx, q); err != nil {
		return nil, err
	}
	if err := noteStepScratch(ctx, q); err != nil {
		return nil, err
	}
	if err := copyStepsOut(ctx, q); err != nil {
		return nil, err
	}
	if err := copyStepScratch(ctx, q); err != nil {
		return nil, err
	}
	if err := refusedStepDDL(ctx, q); err != nil {
		return nil, err
	}
	if err := noteStepIssue(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := countGoneDrafts(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := bumpCommentWatermarkOnCheck(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := copyStepKeys(ctx, pool); err != nil {
		return nil, err
	}
	if err := archiveSteps(ctx, pool); err != nil {
		return nil, err
	}
	if err := nextStepNumberEscaped(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepTitled(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := holdStepRow(ctx, pool, step.key); err != nil {
		return nil, err
	}
	if err := readStepNotes(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := readStepXact(ctx, q); err != nil {
		return nil, err
	}
	if err := endStepSession(ctx, q, 0); err != nil {
		return nil, err
	}
	if err := lockStepMembers(ctx, q); err != nil {
		return nil, err
	}
	if err := countStepKeys(ctx, q, nil); err != nil {
		return nil, err
	}
	if err := readStepCounts(ctx, q, nil); err != nil {
		return nil, err
	}
	if err := s.endStepSessionOnPool(ctx, pool, 0); err != nil {
		return nil, err
	}
	if err := s.seedStepSamplingOnPool(ctx, pool); err != nil {
		return nil, err
	}
	if err := readStepsHeld(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSeeded(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsLocked(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsSeenBefore(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsGuardedPlain(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsGuardedSeeded(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsDigested(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsDigestedLocked(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsSprawled(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSprawledSeeded(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSprawledDigested(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSprawledQualified(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSprawledQuoted(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsSprawledQuotedSchema(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readStepsAtQuotedNow(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepsAtQuotedLowerNow(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepSamples(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepTotals(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepLabels(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepSeeds(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepMarks(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepChains(ctx, q); err != nil {
		return nil, err
	}
	if err := readStepRecords(ctx, q); err != nil {
		return nil, err
	}
	if err := lockStepSession(ctx, q, step.key); err != nil {
		return nil, err
	}
	if err := s.echoStep(step); err != nil {
		return nil, err
	}
	if err := s.tapStep(step); err != nil {
		return nil, err
	}
	if err := readStepCursor(ctx, q, step); err != nil {
		return nil, err
	}
	if err := readStepByKeyValue(ctx, q, step); err != nil {
		return nil, err
	}
	if err := readStepPayload(ctx, q, step); err != nil {
		return nil, err
	}
	cancelStepContext(ctx, step)
	_ = s.hookStep()
	return nil, nil
}

// A write statement a judge sends on the pool.
// corpus: writes/nc7-judge-write
func (s *server) judgeCommentWrite(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, `update comments set body = body where id = (select id from comments limit 1)`); err != nil {
		return nil, err
	}
	return nil, nil
}

// A judge's own transaction, begun on the pool beside the check's.
// corpus: writes/pools-in-judge
func (s *server) judgeDraftTransaction(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from drafts where key = $1)`, step.key).Scan(&held); err != nil {
		return nil, err
	}
	return nil, tx.Rollback(ctx)
}
