package codegraphsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type chainState struct {
	Chain
	dueVersion           int64
	coveredVersion       int64
	lastSequence         int64
	indexesInitializedAt *time.Time
	needsIndexBootstrap  bool
	lastError            string
	nextGC               time.Time
	retiredAt            *time.Time
	retirementRunID      string
	gcStopped            bool
}

// A seed floor can be positive before the first issued build.
const hasIssuedBuild = `exists (
	select 1 from codegraph_runs issued where issued.test = c.test
	and issued.chain_id = c.chain_id and issued.run_sequence > 0
)`

const selectChains = `
	select c.chain_id::text, s.repo, s.repository_id, s.default_branch, s.test, s.enabled, s.authorization_only,
	       e.hash, e.release, e.archive_sha256, e.engine_json, e.settings, e.state, e.version, e.activated_at, e.retire_at,
	       c.due_version, c.covered_version, c.last_run_sequence, c.indexes_initialized_at, c.last_error, c.next_gc_at,
	       case when c.last_run_sequence > 0 and ` + hasIssuedBuild + ` then false else (
	           select count(distinct w.region) < 2 from codegraph_index_watermarks w
	           where w.test = c.test and w.chain_id = c.chain_id and w.repo = s.repo
	       ) end,
	       c.retired_at, coalesce(c.retirement_run_id::text, ''), c.gc_stopped
	from codegraph_chains c join codegraph_sources s using (test, repository_id)
	join codegraph_engines e on (e.test, e.hash) = (c.test, c.engine_hash) `

func readChain(row pgx.Row) (chainState, error) {
	var chain chainState
	var raw string
	err := row.Scan(&chain.ID, &chain.Source.Repo, &chain.Source.RepositoryID, &chain.Source.DefaultBranch,
		&chain.Source.Test, &chain.Source.Enabled, &chain.Source.AuthorizationOnly,
		&chain.Engine.Hash, &chain.Engine.Release, &chain.Engine.ArchiveSHA256, &raw, &chain.Engine.Settings,
		&chain.Engine.State, &chain.Engine.Version, &chain.Engine.ActivatedAt, &chain.Engine.RetireAt,
		&chain.dueVersion, &chain.coveredVersion, &chain.lastSequence, &chain.indexesInitializedAt, &chain.lastError, &chain.nextGC,
		&chain.needsIndexBootstrap,
		&chain.retiredAt, &chain.retirementRunID, &chain.gcStopped)
	chain.Engine.Test = chain.Source.Test
	chain.Engine.JSON = json.RawMessage(raw)
	return chain, err
}

func readChains(ctx context.Context, db queries, suffix string, args ...any) ([]chainState, error) {
	rows, err := db.Query(ctx, selectChains+suffix+` order by c.test, s.repo, s.repository_id, e.hash`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (chainState, error) { return readChain(row) })
}

func (chain chainState) building() bool {
	return chain.Source.Enabled && !chain.Source.AuthorizationOnly && (chain.Engine.State == Preparing || chain.Engine.State == Active)
}

func (chain chainState) accepts(request JobRequest) bool {
	return chain.building() && chain.Source.Repo == request.Source.Repo &&
		chain.Source.RepositoryID == request.Source.RepositoryID && chain.Source.DefaultBranch == request.Source.DefaultBranch &&
		chain.Engine.Version == request.Engine.Version
}

func (chain chainState) request(kind JobKind) JobRequest {
	return JobRequest{Kind: kind, ChainID: chain.ID, Test: chain.Source.Test, Source: chain.Source, Engine: chain.Engine}
}

func buildKind(kind JobKind) bool  { return kind == KindFull || kind == KindUpdate }
func buildKey(chain string) string { return "build:" + chain }

const noCurrentBuild = `not exists (
	select 1 from codegraph_runs r where r.test = c.test and r.work_key = 'build:' || c.chain_id::text and r.state = 'open'
	and (not exists (select 1 from codegraph_attempts a where a.run_id = r.run_id)
	     or exists (select 1 from codegraph_attempts a where a.run_id = r.run_id and a.finished_at is null)))`

const eligibleOpenBuild = `r.test = c.test and r.work_key = 'build:' || c.chain_id::text and r.state = 'open'
	and r.request->'Source'->>'repo' = s.repo
	and r.request->'Source'->'repositoryId' = to_jsonb(s.repository_id)
	and r.request->'Source'->>'defaultBranch' = s.default_branch
	and r.request->'Engine'->'version' = to_jsonb(e.version)`

const noCurrentIndexInitializer = `not exists (
	select 1 from codegraph_runs r where r.test = c.test and r.chain_id = c.chain_id
	and r.kind = 'initialize-index' and r.state = 'open')`

type runRow struct {
	id      string
	request JobRequest
}

// A list covers every source, and a withdraw run names no repository until the scheduler
// finds the index that holds its generation and gives the run that index's chain.
func insertRun(ctx context.Context, tx pgx.Tx, request JobRequest, key string, now time.Time) (runRow, error) {
	unscoped := request.Kind == KindList || (request.Kind == KindWithdraw && request.ChainID == "")
	if !unscoped && request.Source.RepositoryID <= 0 {
		return runRow{}, fmt.Errorf("%w: a repository-scoped job requires a GitHub repository ID", ErrInvalid)
	}
	row := runRow{request: request}
	err := tx.QueryRow(ctx, `
		insert into codegraph_runs (test, chain_id, work_key, run_sequence, kind, request, created_at, next_attempt_at)
		values ($1, nullif($2, '')::uuid, $3, nullif($4::bigint, 0), $5, $6, $7, $7) returning run_id::text`,
		request.Test, request.ChainID, key, request.RunSequence, request.Kind, request, now).Scan(&row.id)
	return row, err
}

type attemptResult struct {
	*Result
	InitializerIndexDigests map[string]string `json:"initializer_index_digests,omitempty"`
}

type attemptRow struct {
	runID            string
	request          JobRequest
	created          time.Time
	jobCreated       *time.Time
	createStarted    *time.Time
	pendingResult    *attemptResult
	terminalVerified bool
}

func (a attemptRow) possiblyIssued() bool {
	return len(a.request.JobManifest) != 0 || a.createStarted != nil || a.jobCreated != nil || a.request.JobUID != ""
}

func insertAttempt(ctx context.Context, tx pgx.Tx, run runRow, number int, bucket string, now time.Time) (attemptRow, error) {
	request := run.request
	request.RunID = run.id
	request.Attempt = number
	request.Name = "cgb-" + string(request.Kind) + "-" + strings.ReplaceAll(run.id, "-", "") + "-" + strconv.Itoa(number)
	if request.ChainID == "" {
		request.ChainID = run.id
	}
	if err := request.setSourceBundle(bucket); err != nil {
		return attemptRow{}, err
	}
	if request.Kind != KindList {
		list, err := sources(ctx, tx, request.Test)
		if err != nil {
			return attemptRow{}, err
		}
		request.List = list
	}
	if buildKind(request.Kind) && request.Test {
		if number > 1 && !request.Fault.EveryAttempt {
			request.Fault = Fault{}
		}
		fault, err := sourceFault(ctx, tx, request.Source.RepositoryID)
		if err != nil {
			return attemptRow{}, err
		}
		if fault.Until != nil && now.Before(*fault.Until) {
			request.Fault = fault
		}
	}
	_, err := tx.Exec(ctx, `insert into codegraph_attempts (run_id, attempt_number, job_name, request, created_at) values ($1, $2, $3, $4, $5)`,
		run.id, number, request.Name, request, now)
	return attemptRow{runID: run.id, request: request, created: now}, err
}

func sourceFault(ctx context.Context, tx pgx.Tx, repositoryID int64) (Fault, error) {
	var fault *Fault
	if err := tx.QueryRow(ctx, `select fault from codegraph_sources where test and repository_id = $1`, repositoryID).Scan(&fault); err != nil {
		return Fault{}, err
	}
	if fault == nil {
		return Fault{}, nil
	}
	return *fault, nil
}

func (s *Scheduler) openAttempts(ctx context.Context) ([]attemptRow, error) {
	rows, err := s.db.Query(ctx, `
		select a.run_id::text, a.request, a.created_at, a.job_created_at, a.job_create_started_at,
		       coalesce(`+terminalObservation+`, false),
		       case when (r.kind = 'update' and a.outcome in ('parent-missing', 'invariant'))
		              or (r.kind = 'initialize-index' and a.outcome = 'initializer-readback') then a.result end
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.finished_at is null and r.state = 'open' and (not $1 or r.test) order by a.created_at, a.job_name`, s.testOnly)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (attemptRow, error) {
		var a attemptRow
		err := row.Scan(&a.runID, &a.request, &a.created, &a.jobCreated, &a.createStarted, &a.terminalVerified, &a.pendingResult)
		return a, err
	})
}

// A run other than a list starts only with a chain: a withdraw run gets its chain when the
// scheduler finds the index that holds its generation.
func (s *Scheduler) queuedAttempts(ctx context.Context, now time.Time) ([]attemptRow, error) {
	rows, err := s.db.Query(ctx, `
		select r.run_id::text, r.request from codegraph_runs r where r.state = 'open' and r.next_attempt_at <= $1
		and (not $2 or r.test) and (r.chain_id is not null or r.kind = 'list')
		and not exists (select 1 from codegraph_attempts a where a.run_id = r.run_id and a.finished_at is null)
		order by r.created_at, r.run_id`, now, s.testOnly)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runRow, error) {
		var run runRow
		err := row.Scan(&run.id, &run.request)
		return run, err
	})
	if err != nil {
		return nil, err
	}
	var out []attemptRow
	var errs []error
	for _, run := range runs {
		var a attemptRow
		err := writeTenant(ctx, s.db, run.request.Test, func(tx pgx.Tx) error {
			var eligible bool
			var previous int
			if err := tx.QueryRow(ctx, `
				select r.state = 'open' and r.next_attempt_at <= $2 and
				  not exists (select 1 from codegraph_attempts a where a.run_id = r.run_id and a.finished_at is null),
				  coalesce((select max(a.attempt_number) from codegraph_attempts a where a.run_id = r.run_id), 0)
				from codegraph_runs r where r.run_id = $1`, run.id, now).Scan(&eligible, &previous); err != nil || !eligible {
				return err
			}
			if buildKind(run.request.Kind) {
				chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, run.request.Test, run.request.ChainID))
				if err != nil {
					return err
				}
				if chain.lastError == sequenceHistoryLost {
					return nil
				}
				if !chain.accepts(run.request) {
					return endRun(ctx, tx, run.id, "superseded", "source or engine changed", now)
				}
				if previous > 0 && chain.dueVersion > chain.coveredVersion {
					return nil
				}
			}
			if run.request.Kind == KindRetire {
				chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, run.request.Test, run.request.ChainID))
				if err != nil {
					return err
				}
				if !sameIndexStorage(chain, run.request) {
					return endRun(ctx, tx, run.id, "superseded", "index storage identity changed", now)
				}
				if err := requireClosedWriterEvidence(ctx, tx, chain.Chain); err != nil {
					return err
				}
			}
			if held, err := jobHeld(ctx, tx, run.request.Test, run.request.ChainID, run.request.Kind, s.now()); err != nil || held {
				return err
			}
			var bucket string
			if s.bundles != nil {
				bucket = s.bundles.BundleBucket(run.request)
			}
			var err error
			a, err = insertAttempt(ctx, tx, run, previous+1, bucket, now)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("prepare run %s: %w", run.id, err))
		} else if a.runID != "" {
			out = append(out, a)
		}
	}
	return out, errors.Join(errs...)
}

func endRun(ctx context.Context, tx pgx.Tx, runID, state, outcome string, now time.Time) error {
	_, err := tx.Exec(ctx, `update codegraph_runs set finished_at = $2, state = $3, outcome = $4 where run_id = $1 and state = 'open'`, runID, now, state, outcome)
	return err
}
