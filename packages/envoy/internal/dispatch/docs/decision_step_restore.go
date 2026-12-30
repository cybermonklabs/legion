package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/poolguard"
)

// kept for one release: decisions-step
var ErrAnotherBuildLive = errors.New("docs: a process of another build is live, so the decisions step's third phase waits")

// kept for one release: decisions-step
type DecisionIssueFailure struct {
	Issue string
	Err   error
}

// kept for one release: decisions-step
type DecisionIssueLeft struct {
	Issue  string
	Reason error
}

// kept for one release: decisions-step
type DecisionPass struct {
	Done   []DecisionIssue
	Left   []DecisionIssueLeft
	Failed []DecisionIssueFailure
}

// kept for one release: decisions-step
func (s *DecisionStep) RestoreAndConvert(ctx context.Context, project string, convert, dryRun bool) (DecisionPass, error) {
	var pass DecisionPass
	if s.documents == nil {
		return pass, errors.New("docs: the decisions step's third phase has no document service to write through")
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
	snapshot := decisionRestoreWork{service: s}
	if err := snapshot.refresh(ctx); err != nil {
		return pass, err
	}
	work := snapshot.work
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
		result, err := s.restoreIssueSnapshot(ctx, issue, &snapshot, convert, dryRun)
		if errors.Is(err, ErrAnotherBuildLive) {
			s.log().Info("dispatch: decisions step stopped its third phase: a process of another build went live during the pass",
				"issue", issue, "touched", len(pass.Done), "dry_run", dryRun)
			return pass, err
		}
		if errors.Is(err, errBlockIndexOwed) || errors.Is(err, ErrSchemaChangedDuringWrite) {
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

// kept for one release: decisions-step
func (s *DecisionStep) restoreIssue(ctx context.Context, issue string, work []graphcensus.RestoreWork, convert, dryRun bool) (DecisionIssue, error) {
	snapshot := decisionRestoreWork{
		service: s, schema: pmdoc.ServedSchema(), work: work,
		byIssue: map[string][]graphcensus.RestoreWork{issue: work},
	}
	return s.restoreIssueSnapshot(ctx, issue, &snapshot, convert, dryRun)
}

type decisionRestoreWork struct {
	service *DecisionStep
	schema  pmdoc.Schema
	work    []graphcensus.RestoreWork
	byIssue map[string][]graphcensus.RestoreWork
}

func (read *decisionRestoreWork) refresh(ctx context.Context) error {
	if read.schema == pmdoc.ServedSchema() {
		return nil
	}
	made, schema, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) ([]graphcensus.RestoreWork, error) {
		return graphcensus.ReadRestoreWork(ctx, read.service.database.Pool)
	})
	if errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return ErrSchemaChangedDuringWrite
	}
	if err != nil {
		return err
	}
	read.schema, read.work = schema, made
	read.byIssue = make(map[string][]graphcensus.RestoreWork)
	for _, work := range read.work {
		read.byIssue[work.Issue] = append(read.byIssue[work.Issue], work)
	}
	return nil
}

func (s *DecisionStep) restoreIssueSnapshot(ctx context.Context, issue string, snapshot *decisionRestoreWork, convert, dryRun bool) (DecisionIssue, error) {
	return UnderTransactionSchema(ctx, func(ctx context.Context) (DecisionIssue, error) {
		if err := snapshot.refresh(ctx); err != nil {
			return DecisionIssue{Issue: issue}, err
		}
		work := snapshot.byIssue[issue]
		return s.restoreIssueAttempt(ctx, issue, work, convert, dryRun)
	})
}

func (s *DecisionStep) restoreIssueAttempt(ctx context.Context, issue string, work []graphcensus.RestoreWork, convert, dryRun bool) (DecisionIssue, error) {
	began := time.Now()
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return DecisionIssue{Issue: issue}, fmt.Errorf("begin the restore of %s: %w", issue, err)
	}
	defer tx.Rollback(context.Background())
	tx = FenceTransactionSchema(ctx, tx)
	if other, err := s.anotherBuildLive(ctx, tx); err != nil || other {
		if err == nil {
			err = ErrAnotherBuildLive
		}
		return DecisionIssue{Issue: issue}, err
	}
	joined, ledger := s.documents.joinAtOnce(ctx, tx)
	defer ledger.Discard()
	result, err := s.documents.restoreIssueDecisions(joined, tx, issue, work, convert)
	if err == nil && !dryRun {
		if err = ledger.Commit(ctx); err != nil {
			err = fmt.Errorf("commit the restore of %s: %w", issue, err)
		}
	}
	if err == nil {
		result.Rebuilt = ledger.stepRebuilt
	}
	s.log().Info("dispatch: decisions step ended the transaction of an issue's restore",
		"issue", issue, "held", time.Since(began), "committed", err == nil && !dryRun, "dry_run", dryRun)
	return result, err
}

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

// kept for one release: decisions-step
var ErrDryRunOwesBackfill = errors.New("docs: the decisions step's first phase owes rows the release before wrote, " +
	"which it commits, and a dry run writes nothing; run the step without the dry run, or boot a server of this build, first")

// kept for one release: decisions-step
var ErrDryRunSchedulesCompaction = errors.New("docs: the decisions step's dry run writes through a document service whose compaction queue runs, " +
	"which would compact what the dry run reads on a transaction of its own; build that service with Deps.NoCompactionQueue")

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
	owed, err := graphcensus.ObjectsOwed(ctx, s.database)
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
	// kept for one release: catch-up
	if !dryRun {
		if failed, err := s.catchUp(ctx); err != nil {
			return DecisionPass{}, err
		} else if failed {
			return DecisionPass{}, errors.New("docs: the decisions step's catch-up failed on an ask; run the command again")
		}
	}
	if _, err := conn.takeRestoreLock(ctx, true); err != nil {
		return DecisionPass{}, err
	}
	return s.RestoreAndConvert(ctx, project, convert, dryRun)
}
