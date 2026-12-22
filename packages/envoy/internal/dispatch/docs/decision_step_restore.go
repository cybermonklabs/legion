package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// ErrAnotherBuildLive refuses the decisions step's second phase while processes.Live lists a
// process of a commit other than the caller's (DecisionStep.anotherBuildLive): any other build can
// write a row without its node, and reads the documents the phase moves, so the phase waits until
// the fleet is one build. It refuses the phase before it starts, and stops a pass at the issue
// whose transaction finds such a process live, which it rolls back (restoreIssue).
//
// kept for one release: decisions-step
var ErrAnotherBuildLive = errors.New("docs: a process of another build is live, so the decisions step's second phase waits")

// DecisionIssueFailure is an issue the second phase could not restore or convert: its transaction
// rolled back, nothing of it was written, and the next pass tries it again.
//
// kept for one release: decisions-step
type DecisionIssueFailure struct {
	Issue string
	Err   error
}

// DecisionIssueLeft is an issue the second phase left for a later pass with nothing of it written:
// a document of it owes its block index (Reason, errBlockIndexOwed), and the pass after the
// block-index reconciliation has indexed that document takes it. The decisions document a pass
// takes out of its retirement leaves no issue so: that pass brings its block index current itself
// (restoreIssueDecisions). It is no failure, and no section count: DecisionIssue.Left counts the
// sections a pass that converted an issue left.
//
// kept for one release: decisions-step
type DecisionIssueLeft struct {
	Issue  string
	Reason error
}

// DecisionPass is what a pass of the second phase did (RestoreAndConvert): each issue it touched
// (Done); each it left with nothing written because a document of it owes its block index (Left),
// which a later pass takes once the block-index reconciliation has indexed that document; and
// each whose transaction failed (Failed).
//
// kept for one release: decisions-step
type DecisionPass struct {
	Done   []DecisionIssue
	Left   []DecisionIssueLeft
	Failed []DecisionIssueFailure
}

// RestoreAndConvert is the decisions step's second phase over the issues of project, or of every
// project for "", on a fleet of this one build: ErrAnotherBuildLive otherwise, with nothing done.
// A tick (Tick) and a command run by hand (RunByHand) each run it under phase 2's lock.
// Where convert, it first rewrites each list of gated steps that holds `decisions` without it, a
// list of `decisions` alone becoming `[spec]` (F6; no design_gates row is deleted), and then, for
// each issue that holds a decisions document (decisions_documents()) or an answered ask the
// restore owes its spec (graphcensus.ReadRestoreWork), oldest issue first, restores those asks and
// converts the document's sections, in one transaction for each issue (restoreIssueDecisions).
// Without convert it restores the asks alone, for each issue the restore owes. dryRun does all of
// it and rolls each transaction back. It answers what the pass did (DecisionPass): each issue it
// touched, each issue it left, with nothing written, because a document of it owes its block
// index (errBlockIndexOwed), for a later pass, and each issue that failed, whose transaction
// rolled back and which the next pass tries again; its error is one that stops the whole phase. A
// process of another build that goes live during the pass stops it at the next issue's
// transaction, which reads the fleet again (restoreIssue): it answers the issues it touched and
// left before that one with ErrAnotherBuildLive, and converts nothing more until a later pass
// finds the fleet one build. It writes through the document service the step was given
// (UseDocuments).
//
// kept for one release: decisions-step
func (s *DecisionStep) RestoreAndConvert(ctx context.Context, project string, convert, dryRun bool) (DecisionPass, error) {
	var pass DecisionPass
	if s.documents == nil {
		return pass, errors.New("docs: the decisions step's second phase has no document service to write through")
	}
	other, err := s.anotherBuildLive(ctx, s.database.Pool)
	if err != nil {
		return pass, err
	}
	if other {
		return pass, ErrAnotherBuildLive
	}
	if convert {
		if err := s.rewriteGatedSteps(ctx, project, dryRun); err != nil {
			return pass, err
		}
	}
	work, err := graphcensus.ReadRestoreWork(ctx, s.database.Pool)
	if err != nil {
		return pass, err
	}
	keys := make([]string, 0, len(work))
	byIssue := map[string][]graphcensus.RestoreWork{}
	for _, ask := range work {
		if _, listed := byIssue[ask.Issue]; !listed {
			keys = append(keys, ask.Issue)
		}
		byIssue[ask.Issue] = append(byIssue[ask.Issue], ask)
	}
	if convert {
		// kept for one release: decisions-documents-fn
		rows, err := s.database.Pool.Query(ctx, `select distinct issue_key from decisions_documents()`)
		if err != nil {
			return pass, fmt.Errorf("list the decisions documents: %w", err)
		}
		documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return pass, fmt.Errorf("list the decisions documents: %w", err)
		}
		for _, issue := range documents {
			if _, listed := byIssue[issue]; !listed {
				keys = append(keys, issue)
			}
		}
	}
	rows, err := s.database.Pool.Query(ctx, `
		select key from issues where key = any($1::text[]) and ($2 = '' or project_key = $2)
		order by created_at, key
	`, keys, project)
	if err != nil {
		return pass, fmt.Errorf("order the issues the decisions step owes: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return pass, fmt.Errorf("order the issues the decisions step owes: %w", err)
	}
	for _, issue := range issues {
		if err := ctx.Err(); err != nil {
			return pass, err
		}
		result, err := s.restoreIssue(ctx, issue, byIssue[issue], convert, dryRun)
		if errors.Is(err, ErrAnotherBuildLive) {
			s.log().Info("dispatch: decisions step stopped its second phase: a process of another build went live during the pass",
				"issue", issue, "touched", len(pass.Done), "dry_run", dryRun)
			return pass, err
		}
		if errors.Is(err, errBlockIndexOwed) {
			s.log().Info("dispatch: decisions step left an issue for a later pass", "issue", issue, "reason", err, "dry_run", dryRun)
			pass.Left = append(pass.Left, DecisionIssueLeft{Issue: issue, Reason: err})
			continue
		}
		if err != nil {
			pass.Failed = append(pass.Failed, DecisionIssueFailure{Issue: issue, Err: err})
			continue
		}
		s.log().Info("dispatch: decisions step restored and converted an issue",
			"issue", issue, "restored", len(result.Restored), "declined", len(result.Declined), "decisions", result.Decisions,
			"readings", result.Readings, "dropped", result.Dropped, "removed", result.Removed, "left", result.Left,
			"retired", result.Retired, "spec_approval", result.SpecApproval, "superseded", len(result.Superseded), "dry_run", dryRun)
		for _, restored := range result.Restored {
			s.log().Info("dispatch: decisions step restored an answered ask",
				"issue", issue, "ask", restored.Ask, "shape", restored.Shape, "to", restored.To, "read", restored.Read, "dry_run", dryRun)
		}
		for _, declined := range result.Declined {
			s.log().Info("dispatch: decisions step declined to restore an answered ask a person removed",
				"issue", issue, "ask", declined.Ask, "person", declined.Person, "version", declined.Version, "dry_run", dryRun)
		}
		for _, superseded := range result.Superseded {
			s.log().Info("dispatch: decisions step superseded an approval",
				"issue", issue, "document", superseded.Document, "review", superseded.Approval.ReviewID,
				"approved_version", superseded.Approval.ApprovedVersion, "carries_version", superseded.CarriesVersionText(),
				"asks", superseded.Asks, "nodes", superseded.Nodes)
		}
		for _, rebuilt := range result.Rebuilt {
			s.log().Info("dispatch: decisions step rebuilt a document's history past the decode cap",
				"issue", issue, "room", rebuilt.Artifact, "removed_updates", rebuilt.RemovedUpdates,
				"removed_snapshots", rebuilt.RemovedSnapshots, "head", rebuilt.Head,
				"replaced_history_clients", rebuilt.ReplacedHistoryClients, "dry_run", dryRun)
		}
		pass.Done = append(pass.Done, result)
	}
	return pass, nil
}

// restoreIssue runs the second phase on one issue in a transaction of its own, which it commits,
// or, under dryRun, rolls back. The transaction is that one issue's restore and no more: it begins
// and ends here, and no other issue's work and no request runs in it. It first reads the fleet
// (anotherBuildLive) and answers ErrAnotherBuildLive, with nothing written, where a process of
// another build has gone live since the pass began: no write of the phase meets a build that reads
// the documents it moves. Its writes run at once, in the order the restore makes them
// (joinAtOnce), since the restore reads what it wrote earlier in the same transaction: the ask
// rows it pointed at the spec, the versions it wrote before the events that name them, the nodes
// it stated. It logs how long the transaction stood open, from its begin to its commit, or to its
// rollback, which bounds how long it held a transaction id. It holds the issue's owner and the
// live writes of the issue's documents before it begins (beginRestore), so it waits for no writer
// of the issue and no room inside it.
//
// Nor does it wait inside for the lock of the list of terms a carry of an approval it writes is
// judged against: each attempt's carries only try that lock (WithCarryTry), and an attempt one of
// them finds held ends with its transaction rolled back, its ledger discarded and its reservations
// released; the restore then waits for that document's lock holding nothing (waitForBusyCarry) and
// is made again from its first read, for as long as ctx lasts. The rebuilt rooms it reports are
// read only after a commit, so a retry loses none of them.
//
// Nor does it wait inside for the other processes' answers to whether they hold the room of a
// document a write of it rebuilds past the decode cap, nor load, decode or encode a document's
// history inside: its attempts run under a preparation of the issue's documents (Preparation, as a
// route's WithPrepared), read and decoded before each attempt's transaction begins and taken up
// by its reads, and an attempt whose write finds a document moved since, one not yet prepared, or
// a rebuild not yet readied ends rolled back with ErrPreparationStale; the restore then prepares
// again outside every transaction, which asks the other processes and rebuilds the document as it
// is stored (readyRebuild, rebuildAhead), and is made again, so the next attempt writes on the
// rebuilt history. It prepares again before every next attempt, so no attempt takes up answers
// read before a wait for a carry's lock. A dry run's preparation makes such a rebuild without
// storing it (readyDryRebuild), and each attempt writes it first in its own transaction
// (writeDryRebuilds), which the dry run rolls back.
//
// kept for one release: decisions-step
func (s *DecisionStep) restoreIssue(ctx context.Context, issue string, work []graphcensus.RestoreWork, convert, dryRun bool) (DecisionIssue, error) {
	documents, err := restoreDocuments(ctx, s.database.Pool, issue)
	if err != nil {
		return DecisionIssue{Issue: issue}, fmt.Errorf("read the documents of %s before its restore: %w", issue, err)
	}
	prepared, err := s.documents.prepare(ctx, documents)
	if err != nil {
		return DecisionIssue{Issue: issue}, err
	}
	prepared.dry = dryRun
	defer prepared.Release()
	for {
		result, err := s.restoreIssueOnce(prepared.Context(WithCarryTry(ctx)), issue, work, convert, dryRun)
		if errors.Is(err, ErrPreparationStale) && prepared.active() {
			if err := prepared.Again(ctx); err != nil {
				return DecisionIssue{Issue: issue}, err
			}
			continue
		}
		waited, waitErr := s.documents.waitForBusyCarry(ctx, err)
		if !waited {
			// A try of the write the restore runs at once refused (store.ErrRowsBusy: the mark of a
			// reply's comment list) rolled the attempt back too; the refused lock is waited for
			// outside any transaction before the restore is made again.
			waited, waitErr = s.database.Pool.WaitForRefusedTry(ctx, err)
		}
		if !waited {
			return result, err
		}
		if waitErr == nil {
			waitErr = prepared.Again(ctx)
		}
		if waitErr != nil {
			return DecisionIssue{Issue: issue}, waitErr
		}
	}
}

// restoreIssueOnce owns one restore transaction and every reservation it acquires, and its defers
// release all of them before it answers.
func (s *DecisionStep) restoreIssueOnce(ctx context.Context, issue string, work []graphcensus.RestoreWork, convert, dryRun bool) (DecisionIssue, error) {
	tx, reserved, err := s.beginRestore(ctx, issue)
	if err != nil {
		return DecisionIssue{Issue: issue}, fmt.Errorf("begin the restore of %s: %w", issue, err)
	}
	began := time.Now()
	defer reserved.Release()
	defer tx.Rollback(context.Background())
	if other, err := s.anotherBuildLive(ctx, tx); err != nil || other {
		if err == nil {
			err = ErrAnotherBuildLive
		}
		return DecisionIssue{Issue: issue}, err
	}
	prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation)
	if prepared != nil {
		if err := prepared.writeDryRebuilds(ctx, tx); err != nil {
			return DecisionIssue{Issue: issue}, err
		}
	}
	joined, ledger := s.documents.joinAtOnce(reserved.Context(ctx), tx)
	defer ledger.Discard()
	result, err := s.documents.restoreIssueDecisions(joined, tx, issue, work, convert)
	if err == nil && !dryRun {
		if err = ledger.Commit(ctx); err != nil {
			err = fmt.Errorf("commit the restore of %s: %w", issue, err)
		}
	}
	if err == nil {
		// Reported only now: until the commit, a later write of the pass could still roll a rebuild back.
		result.Rebuilt = ledger.stepRebuilt
		if prepared != nil && prepared.active() {
			for _, artifactID := range prepared.order {
				if r := prepared.documents[artifactID].rebuild; r != nil && r.rebuilt != nil {
					result.Rebuilt = append(result.Rebuilt, *r.rebuilt)
				}
			}
		}
	}
	s.log().Info("dispatch: decisions step ended the transaction of an issue's restore",
		"issue", issue, "held", time.Since(began), "committed", err == nil && !dryRun, "dry_run", dryRun)
	return result, err
}

// restoreHoldAttempts is how many times beginRestore reads and takes its hold before it answers
// the last attempt's store.ErrHoldStale.
//
// kept for one release: decisions-step
const restoreHoldAttempts = 3

// beginRestore begins the transaction of issue's restore holding, before it begins, the locks the
// restore takes first: the issue's owner, which the spec's owner lock is (restoreIssueDecisions,
// lockArtifactOwner), and then the live write of each document the restore can write or read -
// the flush of the other processes' rooms of it and its writer slot, in the order it writes them
// (restoreDocuments), then every one's room's lock in one step (LiveWriteReservations). The
// documents are read on the pool and again on the held connection once the owner is held: every
// write that creates, retires or removes a document of the issue holds its owner, so the second
// read is the one the restore's own reads under the lock make, and a list that moved since the
// first answers store.ErrHoldStale, upon which the hold is read and taken again, at most
// restoreHoldAttempts times in all. A transaction that reads a document of the issue before it
// writes it finds the document's room held too: every room of the issue is held once the owner is,
// and no writer that takes two rooms of one issue takes them without its owner, so no order among
// them closes a cycle. A document whose room is reloading or failed, or which the service is
// shutting down, refuses the hold (LiveWriteReservations.Steps), and the pass leaves the issue for
// its next one.
//
// kept for one release: decisions-step
func (s *DecisionStep) beginRestore(ctx context.Context, issue string) (pgx.Tx, *LiveWriteReservations, error) {
	for attempt := 1; ; attempt++ {
		documents, err := restoreDocuments(ctx, s.database.Pool, issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read the documents of %s before its restore: %w", issue, err)
		}
		reserved := s.documents.ReserveLiveWrites(documents)
		live, err := reserved.Steps(ctx)
		if err != nil {
			reserved.Release()
			return nil, nil, err
		}
		steps := append([]store.HoldStep{store.HoldOwners(store.IssueOwner(issue)).Then(func(ctx context.Context, q store.Queryer) error {
			held, err := restoreDocuments(ctx, q, issue)
			if err != nil {
				return err
			}
			if !slices.Equal(held, documents) {
				return fmt.Errorf("%w: the documents of %s are %v, and were %v", store.ErrHoldStale, issue, held, documents)
			}
			return nil
		})}, live...)
		tx, err := s.database.Pool.BeginHolding(ctx, pgx.TxOptions{}, steps...)
		if err == nil {
			return tx, reserved, nil
		}
		reserved.Release()
		if attempt == restoreHoldAttempts || !errors.Is(err, store.ErrHoldStale) {
			return nil, nil, err
		}
	}
}

// restoreDocuments is the documents issue's restore can write, read on q in the order it writes
// them: the issue's decisions document, a retired one a rollback edit owes again among them
// (refs.DecisionsDocumentOf), then its spec, then every other document of the issue that is not
// retired, in id order (IssueDocuments), the order writePresentDocuments writes them in.
//
// kept for one release: decisions-step
func restoreDocuments(ctx context.Context, q store.Queryer, issue string) ([]string, error) {
	var documents []string
	for _, read := range []string{
		`select a.id::text ` + refs.DecisionsDocumentOf("$1", false),
		`select a.id::text from artifacts a where a.issue_key = $1 and a.is_primary and a.kind = 'doc'
		   and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)`,
	} {
		var document string
		switch err := q.QueryRow(ctx, read, issue).Scan(&document); {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			documents = append(documents, document)
		}
	}
	others, err := IssueDocuments(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	for _, document := range others {
		if !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	return documents, nil
}

// rewriteGatedSteps takes `decisions` out of each project's list of gated steps that holds it,
// for project or every project, in code rather than by a migration (F6): a list of `decisions`
// alone becomes `[spec]`, so no project is left ungated, and every other list keeps its other
// steps. dryRun rolls it back.
//
// kept for one release: decisions-step
func (s *DecisionStep) rewriteGatedSteps(ctx context.Context, project string, dryRun bool) error {
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the rewrite of the gated steps: %w", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `
		update projects set gated_steps = case
			when cardinality(array_remove(gated_steps, 'decisions')) = 0 then array['spec']::text[]
			else array_remove(gated_steps, 'decisions')
		end
		where 'decisions' = any(gated_steps) and ($1 = '' or key = $1)
	`, project); err != nil {
		return fmt.Errorf("rewrite the gated steps without decisions: %w", err)
	}
	if dryRun {
		return nil
	}
	return tx.Commit(ctx)
}

// ErrDryRunOwesBackfill refuses a dry run of the decisions step (RunByHand) over a database whose
// rows the step's first phase has still to state (graphcensus.AsksOwed): that phase commits what it
// states, and a dry run writes nothing.
//
// kept for one release: decisions-step
var ErrDryRunOwesBackfill = errors.New("docs: the decisions step's first phase owes rows the release before wrote, " +
	"which it commits, and a dry run writes nothing; run the step without the dry run, or boot a server of this build, first")

// ErrDryRunSchedulesCompaction refuses a dry run of the decisions step (RunByHand) through a
// document service whose compaction queue runs (Service.SchedulesCompaction): each document the dry
// run loads would be noted there, and the queue's compaction commits on a transaction of its own,
// which the dry run's rollback does not reach. A dry run writes through a service built with
// Deps.NoCompactionQueue.
//
// kept for one release: decisions-step
var ErrDryRunSchedulesCompaction = errors.New("docs: the decisions step's dry run writes through a document service whose compaction queue runs, " +
	"which would compact what the dry run reads on a transaction of its own; build that service with Deps.NoCompactionQueue")

// RunByHand is the step as a command runs it (`envoy-dispatch restore-answered-asks` and
// `convert-decisions`): it waits for the step's lock, so no process's tick runs phase 1 beside it,
// runs phase 1 where a row stands unmarked, then releases that lock and waits for phase 2's
// (takeRestoreLock), so no tick runs phase 2 beside it and no booting process waits behind it,
// and runs phase 2 over the issues of project (RestoreAndConvert), whatever
// DISPATCH_TEST_HOLD_DECISIONS_STEP says, since that setting holds a server's boot and tick alone.
// Phase 2 still waits for a fleet of the step's own build (ErrAnotherBuildLive). It answers what
// phase 2 did (DecisionPass), the issues it left for their block index among it, so the command
// reports an issue it still owes.
//
// dryRun writes nothing: it refuses a document service whose compaction queue runs
// (ErrDryRunSchedulesCompaction) before it takes a lock or reads a row, refuses a database phase 1
// owes a row of (ErrDryRunOwesBackfill), since phase 1 commits, and runs phase 2 with each of its
// transactions rolled back. Its context is marked for the pool's nested-acquire guard, as Boot's
// and Tick's are.
//
// kept for one release: decisions-step
func (s *DecisionStep) RunByHand(ctx context.Context, project string, convert, dryRun bool) (DecisionPass, error) {
	// kept for one release: decisions-step
	if dryRun && s.documents != nil && s.documents.SchedulesCompaction() {
		return DecisionPass{}, ErrDryRunSchedulesCompaction
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	conn, err := s.acquireStepConn(ctx)
	if err != nil {
		return DecisionPass{}, err
	}
	defer conn.release(s.logger)
	if _, err := conn.lock(ctx, decisionStepLock, true); err != nil {
		return DecisionPass{}, fmt.Errorf("take the decision step's lock: %w", err)
	}
	owed, err := graphcensus.AsksOwed(ctx, s.database)
	if err != nil {
		return DecisionPass{}, err
	}
	if owed && dryRun {
		return DecisionPass{}, ErrDryRunOwesBackfill
	}
	if owed {
		if err := s.backfill(ctx); err != nil {
			return DecisionPass{}, err
		}
	}
	if _, err := conn.takeRestoreLock(ctx, true); err != nil {
		return DecisionPass{}, err
	}
	return s.RestoreAndConvert(ctx, project, convert, dryRun)
}
