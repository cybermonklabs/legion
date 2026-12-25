package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CIResultsMissingRunWait is L, the lateness bound of the delivery reconcile's missing-run check:
// how long after GitHub reports an attempt of a CI-results run completed the check waits for
// Dispatch to record a read of it before it counts the attempt missing. GitHub sends the completed
// workflow_run as the run completes, the intake reads it within minutes, and the webhook redelivery
// sweep sends a delivery the listener missed again within minutes, so an hour leaves all of them
// many tries.
//
// Each pass, before its CI-results catch-up and asking GitHub nothing, the check reads the event
// store's record of the runs of the two CI-results workflows of each repository a project defaults
// to (ReadEventStore; telemetry.Reader.CIResultsRuns): events.ci_runs, fed from the CI stream
// ENVOY_CI_EVENTS, which Dispatch's own intake does not read, with the jobs of each attempt from
// events.ci_jobs, and the completed workflow_run markers of events.ci_markers (deliveries too large
// for the hub), each read through a left join by its delivery to events.github_deliveries. It takes
// each run's latest attempt the store holds, of a pair Dispatch records (ci-results-push.yaml on a
// push, ci-results.yaml on a schedule at main), that GitHub reported completed, by its updated_at
// (else its run_started_at), or whose jobs the store holds all completed while the attempt is not,
// by its newest job's completed_at; and that time between CIResultsRetention less
// CIResultsRetentionMargin ago and this long ago. Such an attempt is missing where no read of it or
// of a later attempt is recorded (spec_check_run_reads), no owed envelope names its run, no open
// catch-up gap names its run, and no earlier pass took it (ci_results_missing_runs). For each it
// counts one envelope lost in envoy_dispatch_delivery_envelopes_lost_total (reason missing, kind
// ci_results), logs one ERROR line, and requests a CI-results catch-up of its repository (reason
// run_missing) from CIResultsQueueLimit before the attempt's earliest time to the request.
//
// The check is UNKNOWN, never clean, where it cannot see: no store reader (no ClickHouse or no read
// login), a read that fails, a store behind Dispatch (Dispatch received a GitHub delivery of a
// workflow run, max(ci_workflow_runs.last_delivery_at), or a CI-results envelope it owes,
// delivery_owed_envelopes.received_at, more than this after the store's newest write of the CI
// stream, or after a day ago where the store holds none in the last day; a store and a Dispatch
// both quiet are not behind), and, for one
// repository alone, a completed workflow_run marker the store cannot name the run of, or no run of
// the pairs in the window while Dispatch recorded a read of the repository in it. Each UNKNOWN pass
// writes no marker for what it could not judge, envoy_dispatch_ci_results_missing_check_unknown
// reads 1 until a pass judges every default repository, and the pass logs one ERROR line (check
// ci_results_missing) naming each kind and repository; but where the one kind is not_configured,
// which a running process cannot change, the process logs that line at its first such pass and
// again only after a pass that ended otherwise, so a Dispatch with no ClickHouse logs it once.
//
// The same step counts each read recorded in the last CIResultsRetention, whatever the run's age,
// that refused its run as ARTIFACT_EXPIRED: one envelope lost with the reason artifact_expired, once
// for each attempt, and one ERROR line. It reads Postgres alone and runs with or without a store.
// An attempt counted missing is not counted again: its marker is kept CIResultsRetention after the
// later of its detection and its recorded read.
//
// The store read is bounded by run id, so it does not grow with the store's history: GitHub's run
// ids grow with the runs' creation, across repositories, and an attempt the window takes was
// created at most ciResultsRunCreatedReach before the window's start. The bound is the greatest run
// id Dispatch knows was created before then: of a read recorded, or of a catch-up gap whose run
// started, before then (ciResultsRunFloor); with none known the read takes the store's whole history.
//
// The check sees no run GitHub never sent any workflow_run of: only a listing of GitHub sees that.
const CIResultsMissingRunWait = time.Hour

// CIRunStore is the event store's record of the CI-results runs of some repositories whose GitHub
// time is at or after since and whose run id is above afterRunID (telemetry.CIResultsRuns), which the
// missing-run check reads (ReadEventStore). *telemetry.Reader is one.
type CIRunStore interface {
	CIResultsRuns(ctx context.Context, repositories []string, since time.Time, afterRunID int64) (telemetry.CIResultsRuns, error)
}

const ciResultsRunCreatedReach = CIResultsRerunLimit + 2*CIResultsQueueLimit

const missingCIResultsRunsPerPass = 100

const (
	missingCheckNotConfigured    = "not_configured"
	missingCheckReadFailed       = "read_failed"
	missingCheckStoreStale       = "store_stale"
	missingCheckMarkerUnresolved = "marker_unresolved"
	missingCheckStoreEmpty       = "store_empty"
)

const (
	catchUpFailedMetric       = "envoy_dispatch_ci_results_catchup_failed_total"
	missingCheckUnknownMetric = "envoy_dispatch_ci_results_missing_check_unknown"
)

type ciResultsChecks struct {
	catchUpFailures *metrics.Counter
	missingUnknown  *metrics.Gauge
}

var ciResultsCheckRegistries sync.Map

func ciResultsCheckMetrics(registry *metrics.Registry) (*metrics.Counter, *metrics.Gauge) {
	if registry == nil {
		return nil, nil
	}
	checks, _ := ciResultsCheckRegistries.LoadOrStore(registry, sync.OnceValue(func() ciResultsChecks {
		failures := registry.NewCounter(catchUpFailedMetric,
			"Give-ups of the delivery reconcile's CI-results catch-up, by reason: failed, a run whose read made no progress in consecutive passes; abandoned, a run GitHub left queued with no job for more than a day; listing_failed, a request whose listing failed in consecutive passes; not_installed, a request of a repository the App is not installed on; no_project, a request of a repository no project defaults to; not_a_repository, a request naming no repository GitHub allows. Each run given up is not read.")
		for _, reason := range catchUpGiveUps {
			failures.Declare([2]string{"reason", reason})
		}
		unknown := registry.NewGauge(missingCheckUnknownMetric,
			"1 where the delivery reconcile's last pass could not judge every repository a project defaults to for CI-results runs completed and never read (no event store reader, a failed read, a stale store, an unresolved marker, or a store empty where Dispatch recorded reads), 0 where it judged them all.")
		return ciResultsChecks{catchUpFailures: failures, missingUnknown: unknown}
	}))
	held := checks.(func() ciResultsChecks)()
	return held.catchUpFailures, held.missingUnknown
}

type missingCIResultsRun struct {
	Repo      string
	RunID     int64
	Attempt   int64
	Path      string
	Event     string
	Completed bool
	RunAt     time.Time
	Since     time.Time
}

type storedRunRef struct {
	repo  string
	runID int64
}

func (r *Reconcile) detectMissingCIResultsRuns(ctx context.Context) {
	r.forgetOldCIResultsChecks(ctx)
	r.countExpiredCIResultsReports(ctx)
	unknown, repos, cause := r.judgeStoredCIResultsRuns(ctx)
	if len(unknown) == 0 {
		r.missingUnknown.Set(0)
		r.missingUnknownLogged = ""
		return
	}
	if ctx.Err() != nil {
		return
	}
	r.missingUnknown.Set(1)
	kinds := strings.Join(unknown, ",")
	logged := r.missingUnknownLogged
	r.missingUnknownLogged = kinds
	if kinds == missingCheckNotConfigured && logged == kinds {
		return
	}
	fields := []any{"check", "ci_results_missing", "unknown", kinds, "lateness", CIResultsMissingRunWait.String()}
	if len(repos) > 0 {
		fields = append(fields, "repos", strings.Join(repos, ","))
	}
	if cause != "" {
		fields = append(fields, "error", cause)
	}
	r.logger().Error("dispatch delivery: the CI-results missing-run check is UNKNOWN", fields...)
}

func (r *Reconcile) forgetOldCIResultsChecks(ctx context.Context) {
	for _, statement := range [...]string{
		`delete from ci_results_missing_runs m where m.detected_at < now() - $1::interval
			and not exists (select from spec_check_run_reads s
				where s.repository = m.repo and s.run_id = m.run_id and s.attempt = m.attempt and s.read_at >= now() - $1::interval)`,
		`delete from ci_results_read_answers where kept_at < now() - $1::interval`,
	} {
		if _, err := r.pool.Exec(ctx, statement, CIResultsRetention); err != nil && ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: forget the CI-results checks and kept answers past the reports' retention", "error", err)
		}
	}
}

func (r *Reconcile) countExpiredCIResultsReports(ctx context.Context) {
	rows, err := r.pool.Query(ctx, `
		with expired as (
			select s.repository, s.run_id, s.attempt::bigint as attempt, s.read_at from spec_check_run_reads s
			where s.outcome = 'refused' and s.reason_code = $1 and s.read_at > now() - $2::interval
				and not exists (select from ci_results_missing_runs m where m.repo = s.repository and m.run_id = s.run_id and m.attempt = s.attempt)
			order by s.read_at, s.repository, s.run_id
			limit $3
		), taken as (
			insert into ci_results_missing_runs (repo, run_id, attempt, reason)
			select repository, run_id, attempt, $4::text from expired
			on conflict do nothing
			returning repo, run_id, attempt
		)
		select t.repo, t.run_id, t.attempt, e.read_at from taken t
		join expired e on e.repository = t.repo and e.run_id = t.run_id and e.attempt = t.attempt
		order by e.read_at, t.repo, t.run_id`,
		apicode.ArtifactExpired.V1Name(), CIResultsRetention, missingCIResultsRunsPerPass, lostEnvelopeArtifactExpired)
	if err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: read no CI-results read that found its report expired", "error", err)
		}
		return
	}
	type expiredRead struct {
		Repo    string
		RunID   int64
		Attempt int64
		ReadAt  time.Time
	}
	expired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[expiredRead])
	if err != nil {
		if ctx.Err() == nil {
			r.logger().Warn("dispatch delivery: read no CI-results read that found its report expired", "error", err)
		}
		return
	}
	for _, read := range expired {
		r.lostEnvelopes.Inc([2]string{"reason", lostEnvelopeArtifactExpired}, [2]string{"kind", "ci_results"})
		r.logger().Error("dispatch delivery: a CI-results run's read found its report expired; its results are lost",
			"repo", read.Repo, "run_id", read.RunID, "attempt", read.Attempt, "read_at", read.ReadAt.UTC().Format(time.RFC3339))
	}
}

func (r *Reconcile) judgeStoredCIResultsRuns(ctx context.Context) (unknown, unknownRepos []string, cause string) {
	rows, err := r.pool.Query(ctx, `
		select distinct lower(default_repo) from projects where coalesce(default_repo, '') <> '' order by 1`)
	if err != nil {
		return []string{missingCheckReadFailed}, nil, "read the default repositories: " + err.Error()
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	switch {
	case err != nil:
		return []string{missingCheckReadFailed}, nil, "read the default repositories: " + err.Error()
	case len(repos) == 0:
		return nil, nil, ""
	case r.eventStore == nil:
		return []string{missingCheckNotConfigured}, nil, "no event store reader: ClickHouse or its read login is not configured"
	}
	now := r.clock.Now()
	since, until := now.Add(-(CIResultsRetention - CIResultsRetentionMargin)), now.Add(-CIResultsMissingRunWait)
	floor, err := r.ciResultsRunFloor(ctx, since.Add(-ciResultsRunCreatedReach))
	if err != nil {
		return []string{missingCheckReadFailed}, nil, "read the run id the store read starts after: " + err.Error()
	}
	answer, err := r.eventStore.CIResultsRuns(ctx, repos, since, floor)
	if err != nil {
		return []string{missingCheckReadFailed}, nil, err.Error()
	}
	if behind, err := r.storeBehindDispatch(ctx, answer.NewestWrittenAt, now); err != nil {
		return []string{missingCheckReadFailed}, nil, "read Dispatch's newest CI delivery: " + err.Error()
	} else if behind != "" {
		return []string{missingCheckStoreStale}, nil, behind
	}
	defaults := make(map[string]bool, len(repos))
	for _, repo := range repos {
		defaults[repo] = true
	}
	latest, seen := latestStoredCIResultsRuns(answer.Runs, defaults, since)
	blind := map[string]string{}
	for _, repo := range answer.Unresolved {
		if repo = strings.ToLower(repo); defaults[repo] {
			blind[repo] = missingCheckMarkerUnresolved
		}
	}
	read, err := r.repositoriesReadSince(ctx, repos)
	if err != nil {
		return []string{missingCheckReadFailed}, nil, "read the repositories Dispatch recorded reads of: " + err.Error()
	}
	for _, repo := range read {
		if !seen[repo] && blind[repo] == "" {
			blind[repo] = missingCheckStoreEmpty
		}
	}
	var candidates []missingCIResultsRun
	for ref, run := range latest {
		at, judged := storedRunAt(run)
		if !judged || blind[ref.repo] != "" || at.Before(since) || at.After(until) {
			continue
		}
		candidates = append(candidates, missingCIResultsRun{
			Repo: ref.repo, RunID: ref.runID, Attempt: run.Attempt, Path: run.Path, Event: run.Event, Completed: run.Completed,
			RunAt: at, Since: storedRunStart(run, at).Add(-CIResultsQueueLimit),
		})
	}
	slices.SortFunc(candidates, func(a, b missingCIResultsRun) int {
		if c := a.RunAt.Compare(b.RunAt); c != 0 {
			return c
		}
		return strings.Compare(a.Repo+"#"+strconv.FormatInt(a.RunID, 10), b.Repo+"#"+strconv.FormatInt(b.RunID, 10))
	})
	if err := r.requestMissingCIResultsRuns(ctx, candidates); err != nil {
		return []string{missingCheckReadFailed}, nil, err.Error()
	}
	kinds := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(blind)) {
		kinds[blind[repo]] = true
		unknownRepos = append(unknownRepos, repo)
	}
	for _, kind := range [...]string{missingCheckMarkerUnresolved, missingCheckStoreEmpty} {
		if kinds[kind] {
			unknown = append(unknown, kind)
		}
	}
	return unknown, unknownRepos, ""
}

const ciStreamFreshnessReach = 24 * time.Hour

func (r *Reconcile) storeBehindDispatch(ctx context.Context, newest, now time.Time) (string, error) {
	base := newest
	if base.IsZero() {
		base = now.Add(-ciStreamFreshnessReach)
	}
	var received *time.Time
	if err := r.pool.QueryRow(ctx, `
		select greatest(
			(select max(last_delivery_at) from ci_workflow_runs where last_delivery_at is not null),
			(select max(received_at) from delivery_owed_envelopes where subject like any($1::text[])))`,
		ciResultsOwedSubjects).Scan(&received); err != nil {
		return "", err
	}
	if received == nil || !received.After(base.Add(CIResultsMissingRunWait)) {
		return "", nil
	}
	written := "none in the last day"
	if !newest.IsZero() {
		written = newest.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("the store's newest write of the CI stream is %s, and Dispatch received a CI delivery at %s, more than %s later",
		written, received.UTC().Format(time.RFC3339), CIResultsMissingRunWait), nil
}

func (r *Reconcile) ciResultsRunFloor(ctx context.Context, createdBefore time.Time) (int64, error) {
	var floor int64
	err := r.pool.QueryRow(ctx, `
		select coalesce(greatest(
			(select max(run_id) from spec_check_run_reads where read_at < $1),
			(select max(run_id) from ci_results_catchup_gaps where run_started_at < $1)), 0)`, createdBefore).Scan(&floor)
	return floor, err
}

func latestStoredCIResultsRuns(rows []telemetry.CIResultsRun, defaults map[string]bool, since time.Time) (map[storedRunRef]telemetry.CIResultsRun, map[string]bool) {
	latest, seen := map[storedRunRef]telemetry.CIResultsRun{}, map[string]bool{}
	for _, row := range rows {
		row.Repository = strings.ToLower(row.Repository)
		if !defaults[row.Repository] || !isCIResultsPair(row.Path, row.Event, row.HeadBranch) {
			continue
		}
		row.Attempt = max(row.Attempt, 1)
		for _, at := range [...]time.Time{row.UpdatedAt, row.RunStartedAt, row.JobsCompletedAt} {
			if !at.Before(since) {
				seen[row.Repository] = true
			}
		}
		ref := storedRunRef{repo: row.Repository, runID: row.RunID}
		held, ok := latest[ref]
		switch {
		case !ok || row.Attempt > held.Attempt:
			latest[ref] = row
		case row.Attempt == held.Attempt:
			latest[ref] = mergedStoredAttempt(held, row)
		}
	}
	return latest, seen
}

func isCIResultsPair(path, event, branch string) bool {
	return path == contracts.CIResultsPushPath && event == "push" ||
		path == contracts.CIResultsPath && event == "schedule" && branch == ciResultsBranch
}

func mergedStoredAttempt(held, row telemetry.CIResultsRun) telemetry.CIResultsRun {
	held.Completed = held.Completed || row.Completed
	if held.RunStartedAt.IsZero() {
		held.RunStartedAt = row.RunStartedAt
	}
	if row.UpdatedAt.After(held.UpdatedAt) {
		held.UpdatedAt = row.UpdatedAt
	}
	if row.Jobs > held.Jobs {
		held.Jobs, held.JobsCompleted, held.JobsCompletedAt = row.Jobs, row.JobsCompleted, row.JobsCompletedAt
	}
	return held
}

func storedRunAt(run telemetry.CIResultsRun) (time.Time, bool) {
	if run.Completed {
		at := run.UpdatedAt
		if at.IsZero() {
			at = run.RunStartedAt
		}
		return at, !at.IsZero()
	}
	if run.Jobs > 0 && run.JobsCompleted == run.Jobs && !run.JobsCompletedAt.IsZero() {
		return run.JobsCompletedAt, true
	}
	return time.Time{}, false
}

func storedRunStart(run telemetry.CIResultsRun, at time.Time) time.Time {
	for _, start := range [...]time.Time{run.RunStartedAt, run.UpdatedAt} {
		if !start.IsZero() && start.Before(at) {
			at = start
		}
	}
	return at
}

func (r *Reconcile) repositoriesReadSince(ctx context.Context, repos []string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		select distinct repository from spec_check_run_reads
		where repository = any($1::text[]) and read_at >= now() - $2::interval
		order by 1`, repos, CIResultsRetention-CIResultsRetentionMargin)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *Reconcile) requestMissingCIResultsRuns(ctx context.Context, candidates []missingCIResultsRun) error {
	if len(candidates) == 0 {
		return nil
	}
	repos, ids, attempts := make([]string, len(candidates)), make([]int64, len(candidates)), make([]int64, len(candidates))
	for i, run := range candidates {
		repos[i], ids[i], attempts[i] = run.Repo, run.RunID, run.Attempt
	}
	rows, err := r.pool.Query(ctx, `
		select c.repo, c.run_id, c.attempt from unnest($1::text[], $2::bigint[], $3::bigint[]) with ordinality as c(repo, run_id, attempt, place)
		where not exists (select from spec_check_run_reads s where s.repository = c.repo and s.run_id = c.run_id and s.attempt >= c.attempt)
			and not exists (select from ci_results_catchup_gaps g where lower(g.repo) = c.repo and g.run_id = c.run_id and g.closed_at is null)
			and not exists (select from ci_results_missing_runs m where m.repo = c.repo and m.run_id = c.run_id and m.attempt = c.attempt)
		order by c.place`, repos, ids, attempts)
	if err != nil {
		return err
	}
	unread, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedAttemptKey])
	if err != nil {
		return err
	}
	if len(unread) == 0 {
		return nil
	}
	owed, err := r.owedCIResultsRuns(ctx)
	if err != nil {
		return err
	}
	keep := map[storedAttemptKey]bool{}
	for _, key := range unread {
		keep[key] = !owed[key.Repo+"#"+strconv.FormatInt(key.RunID, 10)]
	}
	var order []string
	byRepo := map[string][]missingCIResultsRun{}
	for _, run := range candidates {
		if !keep[storedAttemptKey{Repo: run.Repo, RunID: run.RunID, Attempt: run.Attempt}] {
			continue
		}
		if len(byRepo[run.Repo]) == 0 {
			order = append(order, run.Repo)
		}
		if len(byRepo[run.Repo]) < missingCIResultsRunsPerPass {
			byRepo[run.Repo] = append(byRepo[run.Repo], run)
		}
	}
	for _, repo := range order {
		r.requestMissingCIResultsRunsOf(ctx, repo, byRepo[repo])
	}
	return nil
}

type storedAttemptKey struct {
	Repo    string
	RunID   int64
	Attempt int64
}

func (r *Reconcile) owedCIResultsRuns(ctx context.Context) (map[string]bool, error) {
	rows, err := r.pool.Query(ctx, `select payload from delivery_owed_envelopes where subject like any($1::text[])`, ciResultsOwedSubjects)
	if err != nil {
		return nil, err
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	owed := make(map[string]bool, len(payloads))
	for _, raw := range payloads {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &fields) != nil {
			continue
		}
		payload := flatPayload(fields)
		owed[strings.ToLower(payload["repo"])+"#"+payload["run_id"]] = true
	}
	return owed, nil
}

func (r *Reconcile) requestMissingCIResultsRunsOf(ctx context.Context, repo string, runs []missingCIResultsRun) {
	ids, attempts := make([]int64, len(runs)), make([]int64, len(runs))
	for i, run := range runs {
		ids[i], attempts[i] = run.RunID, run.Attempt
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		r.missingCIResultsRunsNotRequested(ctx, repo, runs, err)
		return
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, `
		insert into ci_results_missing_runs (repo, run_id, attempt, reason)
		select $1::text, run.run_id, run.attempt, $4::text from unnest($2::bigint[], $3::bigint[]) as run(run_id, attempt)
		on conflict do nothing
		returning run_id, attempt`, repo, ids, attempts, lostEnvelopeMissing)
	if err != nil {
		r.missingCIResultsRunsNotRequested(ctx, repo, runs, err)
		return
	}
	taken, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ciResultsGap])
	if err != nil {
		r.missingCIResultsRunsNotRequested(ctx, repo, runs, err)
		return
	}
	var missing []missingCIResultsRun
	for _, run := range runs {
		if slices.Contains(taken, ciResultsGap{RunID: run.RunID, Attempt: run.Attempt}) {
			missing = append(missing, run)
		}
	}
	if len(missing) == 0 {
		return
	}
	since := missing[0].Since
	for _, run := range missing[1:] {
		if run.Since.Before(since) {
			since = run.Since
		}
	}
	catchUps, err := oweCIResultsCatchUps(ctx, tx, ciResultsLossRunMissing, &since, repo, false)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		r.missingCIResultsRunsNotRequested(ctx, repo, missing, err)
		return
	}
	for _, run := range missing {
		r.lostEnvelopes.Inc([2]string{"reason", lostEnvelopeMissing}, [2]string{"kind", "ci_results"})
		r.logger().Error("dispatch delivery: a CI-results run completed and no read of it is recorded; requested a CI-results catch-up of its repository",
			"repo", repo, "run_id", run.RunID, "attempt", run.Attempt, "path", run.Path, "event", run.Event, "github_completed", run.Completed,
			"run_at", run.RunAt.UTC().Format(time.RFC3339), "since", since.UTC().Format(time.RFC3339), "ci_results_catchups", catchUps)
	}
}

func (r *Reconcile) missingCIResultsRunsNotRequested(ctx context.Context, repo string, runs []missingCIResultsRun, err error) {
	if ctx.Err() != nil {
		return
	}
	for _, run := range runs {
		r.logger().Warn("dispatch delivery: did not request the CI-results catch-up of a run found missing; the next pass tries again",
			"repo", repo, "run_id", run.RunID, "attempt", run.Attempt, "error", err)
	}
}
