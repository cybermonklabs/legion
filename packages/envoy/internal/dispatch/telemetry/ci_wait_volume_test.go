package telemetry_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// A single issue's head and CI reads must stay within the dispatch reader's
// limits at volume. The control removes the production view's indexed IN
// filter; a direct indexed IN read provides a second comparison. One noise job and run in 50
// lies in the target repository on other heads, so only the head SHA can select the target job.
func TestIssueCIWaitReadsWithinReaderLimitsAtVolume(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	f := newTimelineFixture(t)
	f.issue("TL-96", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-96", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 96, "to": "TL-96"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 96,
		"pull_request": map[string]any{"number": 96, "state": "open", "head": map[string]any{"sha": "ffffffffffffffffffffffffffffffffffffffff", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)

	admin := store.Client(telemetrytest.Admin)
	if count(t, store, "SELECT count() FROM events.ci_jobs_by_head") == 0 {
		text, err := os.ReadFile(filepath.Join("testdata", "ci-wait-volume", "fill.sql"))
		if err != nil {
			t.Fatal(err)
		}
		fill, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range fill {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("fill CI volume: %v", err)
			}
		}
	}
	for _, statement := range []string{
		`INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at) VALUES
('a/target','ffffffffffffffffffffffffffffffffffffffff',9000001,9000001,1,4,'completed','success','target','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`,
		`INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,conclusion,name,created_at,run_started_at,updated_at,received_at) VALUES
('a/target','ffffffffffffffffffffffffffffffffffffffff',9000001,1,3,'completed','success','target','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill CI volume: %v", err)
		}
	}
	for table, minimum := range map[string]int{"pull_request_head_events": 1000000, "ci_jobs_by_head": 2000000, "ci_runs_by_head": 500000} {
		if got := count(t, store, "SELECT count() FROM events."+table); got < minimum {
			t.Fatalf("events.%s holds %d rows, want at least %d", table, got, minimum)
		}
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT toUInt8(getSetting('enable_join_runtime_filters_index_analysis'))"); got != "0" {
		t.Fatalf("dispatch reader's runtime index analysis = %q, want the 26.8 default 0", got)
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"a/target"}},
	}); err != nil {
		t.Fatal(err)
	}

	const query = "SELECT project, issue_key, repo, number, head_sha, job_id, status FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-96')"
	const want = "TL\tTL-96\ta/target\t96\tffffffffffffffffffffffffffffffffffffffff\t9000001\tcompleted"
	if got := timelineRows(t, store, query); got != want {
		t.Fatalf("target job = %q, want %q", got, want)
	}
	pruned := timedRead(t, store, telemetrytest.DispatchReader, query)
	indexed := timedRead(t, store, telemetrytest.Admin, "SELECT * FROM events.ci_jobs_by_head WHERE (repository, head_sha) IN (SELECT repo, head_sha FROM events.pull_request_heads(project = 'TL', issue_key = 'TL-96'))")
	restore := removeCIJobIndexFilter(t, store)
	without, err := admin.Query(t.Context(), query+" FORMAT TabSeparated SETTINGS query_plan_join_swap_table = 0")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(without, "\n"); got != want {
		t.Fatalf("plain-view control changed the result: got %q, want %q", got, want)
	}
	unpruned := timedRead(t, store, telemetrytest.Admin, query)
	restore()
	t.Logf("CI job read: parameterized %d rows/%d bytes; plain view %d rows/%d bytes; indexed IN %d rows/%d bytes", pruned.rows, pruned.bytes, unpruned.rows, unpruned.bytes, indexed.rows, indexed.bytes)
	if unpruned.rows < 10*pruned.rows {
		t.Errorf("plain-view control read %d rows, want at least 10 times the parameterized view's %d", unpruned.rows, pruned.rows)
	}
	if pruned.rows > 10*indexed.rows+10000 {
		t.Errorf("the filtered join read %d rows, not near the indexed IN control's %d", pruned.rows, indexed.rows)
	}
	views := []struct {
		name, columns string
		parameterized bool
	}{
		{"pull_request_heads", "project, issue_key, repo, number, head_sha, from_at, to_at", true},
		{"issue_ci_run_attempts", "*", true},
		{"issue_ci_runs", "*", true},
		{"issue_ci_waits", "*", true},
		{"issue_ci_totals", "*", true},
		{"pull_request_heads_public", "*", true},
		{"issue_ci_jobs_public", "*", true},
		{"issue_ci_runs_public", "*", true},
		{"issue_ci_waits_public", "*", false},
		{"issue_ci_totals_public", "*", false},
		{"issue_pull_requests", "project, issue_key, repo, number, opened_at, reviewed_at, merged_at, closed_at", false},
		{"issue_intervals", "project, issue_key, position, from_at, kind, segment, state, person, detail, ref, open", false},
	}
	for _, view := range views {
		query := "SELECT " + view.columns + " FROM events." + view.name
		if view.parameterized {
			query += "(project = 'TL', issue_key = 'TL-96')"
		} else {
			query += " WHERE project = 'TL' AND issue_key = 'TL-96'"
		}
		figures := timedRead(t, store, telemetrytest.DispatchReader, query)
		t.Logf("events.%s: %d ms, %d rows, %d bytes under dispatch reader limits", view.name, figures.median, figures.rows, figures.bytes)
	}
	line537Measure(t, store)
}

// removeCIJobIndexFilter recreates the production view without only its
// indexed IN clause, so the control takes the same join over the whole table.
func removeCIJobIndexFilter(t *testing.T, store *telemetrytest.Store) func() {
	t.Helper()
	original := timelineStatement(t, "CREATE OR REPLACE VIEW events.issue_ci_jobs_of\n")
	const filter = `    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM events.pull_request_heads_of(issues = {issues:Array(Tuple(String, String))})
    )
`
	if !strings.Contains(original, filter) {
		t.Fatal("control cannot find the production CI head index filter")
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), strings.Replace(original, filter, "", 1)); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Schema).Exec(ctx, original); err != nil {
			t.Errorf("restore indexed CI view: %v", err)
		}
	}
	t.Cleanup(restore)
	return restore
}

var line537Make = []string{
	`ALTER TABLE events.pull_request_credit_events ADD PROJECTION IF NOT EXISTS by_issue (SELECT project, to_issue, repo, number ORDER BY (project, to_issue))`,
	`ALTER TABLE events.pull_request_credit_events MATERIALIZE PROJECTION by_issue SETTINGS mutations_sync = 2`,
	`CREATE OR REPLACE VIEW events.l537_direct
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (ci_due, ci_claims, private_repo_count) FROM events.issue_ci_summary_of(issues = [({project:String}, {issue_key:String})]) WHERE repo != ''`,
	`CREATE OR REPLACE VIEW events.l537_flat_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupUniqArray((toString(project), issue_key, toString(repo), number, head_sha)) FROM (
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM (SELECT project, issue_key, repo, number FROM events.pull_request_credits WHERE (project, repo, number) IN (SELECT project, repo, number FROM events.pull_request_credit_events WHERE (project, to_issue) IN {issues:Array(Tuple(String, String))}) AND (project, issue_key) IN {issues:Array(Tuple(String, String))})
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM (SELECT project, issue_key, repo, number FROM events.pull_request_credits WHERE (project, repo, number) IN (SELECT project, repo, number FROM events.pull_request_credit_events WHERE (project, to_issue) IN {issues:Array(Tuple(String, String))}) AND (project, issue_key) IN {issues:Array(Tuple(String, String))})
        ) AS c ON c.repo = d.repository AND c.number = d.number
        GROUP BY project, issue_key, repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k
)) AS issue_heads
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayConcat(queues, runs, unsplit) AS ci_claims
FROM (
    SELECT *,
        arraySort(x -> x.1, arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT project, issue_key, repo, number,
            uniqExactIf((repo, object_id), observation = 'job') AS job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
            uniqExactIf((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
            uniqExactIf((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
            uniqExactIf((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
            if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
                minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
            if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
            uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
            countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
            groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
            groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
            groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
        FROM (
            SELECT *,
                ifNull(started_at, queued_at) AS unsplit_start,
                -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
                -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
                -- read now; NULL where nothing moves by the clock.
                if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                    toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
                if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
                if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
                if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
                ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
                ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
                ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
            FROM (
                SELECT * EXCEPT (job_attempts) FROM (
                    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
                        PARTITION BY project, issue_key, repo, number, run_id
                    ) AS job_attempts
                    FROM (
                        SELECT project, issue_key, repo, number, 'job' AS observation, job_id AS object_id, run_id,
                            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
                            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
                            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
                        FROM (
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, repo, number, g.head_sha AS head_sha, job_id, best.1 AS run_id,
    if(best.2 = 0, NULL, toNullable(best.2)) AS run_attempt,
    best.3 AS name, best.4 AS status, best.5 AS conclusion,
    best.6 AS queued_at, best.7 AS started_at, best.8 AS completed_at,
    toUInt8(ifNull(m.marker_order > (best.10, best.9) OR m.unknown_at > best.9, false)) AS superseded,
    toUInt8(NOT did_not_run AND (best.4 != 'completed' OR best.8 IS NULL)) AS is_open,
    -- GitHub gives a job cancelled in the queue, or failed before a runner took
    -- it, a start time equal to its creation time; only the absent runner shows
    -- that it never ran.
    toUInt8(ifNull(best.4 = 'completed' AND (best.5 = 'skipped'
        OR (best.5 IN ('cancelled', 'failure') AND best.11 = '')
        OR (best.5 = 'cancelled' AND (best.7 IS NULL OR best.8 < best.7))), false)) AS did_not_run,
    toUInt8(ifNull(NOT is_open AND NOT did_not_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 < best.7, false)) AS invalid_run,
    multiIf(is_open, NULL,
        did_not_run, if(best.5 != 'skipped' AND best.6 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.6,
            dateDiff('millisecond', best.6, best.8) / 1000, NULL),
        best.6 IS NOT NULL AND best.7 IS NOT NULL AND best.7 >= best.6,
            dateDiff('millisecond', best.6, best.7) / 1000, NULL) AS observed_queue_seconds,
    multiIf(did_not_run, toNullable(toFloat64(0)),
        NOT is_open AND NOT invalid_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.7,
            toNullable(dateDiff('millisecond', best.7, best.8) / 1000), NULL) AS observed_run_seconds,
    if(is_open, if(best.4 IN ('queued', 'waiting', 'requested', 'pending'), best.6, ifNull(best.7, best.6)), NULL) AS open_start,
    multiIf(NOT is_open, '',
        best.4 = 'completed' OR m.marker_order.1 = 4 OR p.parent_status = 'completed'
            OR (best.1 != 0 AND open_start IS NOT NULL AND rm.completed_at >= open_start)
            OR (open_start IS NOT NULL AND as_of >= open_start + INTERVAL 6 HOUR), 'end_missing',
        superseded, 'unknown',
        p.parent_status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
        'unknown') AS open_state
FROM (
    SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
        h.head_sha AS head_sha, j.job_id AS job_id,
        argMax((j.run_id, j.run_attempt, j.name, j.status, j.conclusion, j.created_at, j.started_at, j.completed_at, j.received_at, j.action_rank, j.runner_name),
            (j.action_rank, j.received_at)) AS best
    FROM events.ci_jobs_by_head AS j
    INNER JOIN (
        SELECT DISTINCT project, issue_key, repo, number, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
)
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1
)
                        UNION ALL
                        SELECT project, issue_key, repo, number, 'run', run_id, run_id,
                            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
                            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
                            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
                            multiIf(NOT is_open, '',
                                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                                superseded, 'unknown',
                                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                                'unknown') AS open_state, conclusion,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                            if(run_attempt IS NULL, started_at, NULL)
                        FROM (
SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
    h.head_sha AS head_sha, a.run_id AS run_id,
    if(a.run_attempt = 0, NULL, toNullable(a.run_attempt)) AS run_attempt,
    a.name AS name, a.status AS status, a.conclusion AS conclusion,
    if(a.run_attempt = 1, a.created_at, NULL) AS queued_at, a.run_started_at AS started_at,
    if(a.status = 'completed', a.updated_at, NULL) AS completed_at,
    toUInt8(ifNull(
        (a.action_rank < 3 AND m.completed_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 3 AND m.completed_at > a.received_at)
        OR (a.action_rank < 2 AND m.in_progress_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 2 AND m.in_progress_at > a.received_at)
        OR (a.action_rank < 1 AND m.requested_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 1 AND m.requested_at > a.received_at)
        OR m.unknown_at > a.received_at, false)) AS superseded,
    if(a.status = 'completed' AND a.run_started_at IS NOT NULL AND a.updated_at IS NOT NULL AND a.updated_at >= a.run_started_at,
        dateDiff('millisecond', a.run_started_at, a.updated_at) / 1000, NULL) AS observed_elapsed_seconds
FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
) AS a
INNER JOIN (
    SELECT DISTINCT project, issue_key, repo, number, head_sha
    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id
)
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
)`,
	`CREATE OR REPLACE VIEW events.l537_flatscan_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupUniqArray((toString(project), issue_key, toString(repo), number, head_sha)) FROM (
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits
                WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM events.pull_request_credits
            WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
        ) AS c ON c.repo = d.repository AND c.number = d.number
        GROUP BY project, issue_key, repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k
)) AS issue_heads
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayConcat(queues, runs, unsplit) AS ci_claims
FROM (
    SELECT *,
        arraySort(x -> x.1, arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT project, issue_key, repo, number,
            uniqExactIf((repo, object_id), observation = 'job') AS job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
            uniqExactIf((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
            uniqExactIf((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
            uniqExactIf((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
            if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
                minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
            if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
            uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
            countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
            groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
            groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
            groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
        FROM (
            SELECT *,
                ifNull(started_at, queued_at) AS unsplit_start,
                -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
                -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
                -- read now; NULL where nothing moves by the clock.
                if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                    toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
                if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
                if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
                if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
                ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
                ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
                ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
            FROM (
                SELECT * EXCEPT (job_attempts) FROM (
                    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
                        PARTITION BY project, issue_key, repo, number, run_id
                    ) AS job_attempts
                    FROM (
                        SELECT project, issue_key, repo, number, 'job' AS observation, job_id AS object_id, run_id,
                            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
                            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
                            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
                        FROM (
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, repo, number, g.head_sha AS head_sha, job_id, best.1 AS run_id,
    if(best.2 = 0, NULL, toNullable(best.2)) AS run_attempt,
    best.3 AS name, best.4 AS status, best.5 AS conclusion,
    best.6 AS queued_at, best.7 AS started_at, best.8 AS completed_at,
    toUInt8(ifNull(m.marker_order > (best.10, best.9) OR m.unknown_at > best.9, false)) AS superseded,
    toUInt8(NOT did_not_run AND (best.4 != 'completed' OR best.8 IS NULL)) AS is_open,
    -- GitHub gives a job cancelled in the queue, or failed before a runner took
    -- it, a start time equal to its creation time; only the absent runner shows
    -- that it never ran.
    toUInt8(ifNull(best.4 = 'completed' AND (best.5 = 'skipped'
        OR (best.5 IN ('cancelled', 'failure') AND best.11 = '')
        OR (best.5 = 'cancelled' AND (best.7 IS NULL OR best.8 < best.7))), false)) AS did_not_run,
    toUInt8(ifNull(NOT is_open AND NOT did_not_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 < best.7, false)) AS invalid_run,
    multiIf(is_open, NULL,
        did_not_run, if(best.5 != 'skipped' AND best.6 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.6,
            dateDiff('millisecond', best.6, best.8) / 1000, NULL),
        best.6 IS NOT NULL AND best.7 IS NOT NULL AND best.7 >= best.6,
            dateDiff('millisecond', best.6, best.7) / 1000, NULL) AS observed_queue_seconds,
    multiIf(did_not_run, toNullable(toFloat64(0)),
        NOT is_open AND NOT invalid_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.7,
            toNullable(dateDiff('millisecond', best.7, best.8) / 1000), NULL) AS observed_run_seconds,
    if(is_open, if(best.4 IN ('queued', 'waiting', 'requested', 'pending'), best.6, ifNull(best.7, best.6)), NULL) AS open_start,
    multiIf(NOT is_open, '',
        best.4 = 'completed' OR m.marker_order.1 = 4 OR p.parent_status = 'completed'
            OR (best.1 != 0 AND open_start IS NOT NULL AND rm.completed_at >= open_start)
            OR (open_start IS NOT NULL AND as_of >= open_start + INTERVAL 6 HOUR), 'end_missing',
        superseded, 'unknown',
        p.parent_status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
        'unknown') AS open_state
FROM (
    SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
        h.head_sha AS head_sha, j.job_id AS job_id,
        argMax((j.run_id, j.run_attempt, j.name, j.status, j.conclusion, j.created_at, j.started_at, j.completed_at, j.received_at, j.action_rank, j.runner_name),
            (j.action_rank, j.received_at)) AS best
    FROM events.ci_jobs_by_head AS j
    INNER JOIN (
        SELECT DISTINCT project, issue_key, repo, number, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
)
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1
)
                        UNION ALL
                        SELECT project, issue_key, repo, number, 'run', run_id, run_id,
                            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
                            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
                            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
                            multiIf(NOT is_open, '',
                                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                                superseded, 'unknown',
                                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                                'unknown') AS open_state, conclusion,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                            if(run_attempt IS NULL, started_at, NULL)
                        FROM (
SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
    h.head_sha AS head_sha, a.run_id AS run_id,
    if(a.run_attempt = 0, NULL, toNullable(a.run_attempt)) AS run_attempt,
    a.name AS name, a.status AS status, a.conclusion AS conclusion,
    if(a.run_attempt = 1, a.created_at, NULL) AS queued_at, a.run_started_at AS started_at,
    if(a.status = 'completed', a.updated_at, NULL) AS completed_at,
    toUInt8(ifNull(
        (a.action_rank < 3 AND m.completed_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 3 AND m.completed_at > a.received_at)
        OR (a.action_rank < 2 AND m.in_progress_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 2 AND m.in_progress_at > a.received_at)
        OR (a.action_rank < 1 AND m.requested_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 1 AND m.requested_at > a.received_at)
        OR m.unknown_at > a.received_at, false)) AS superseded,
    if(a.status = 'completed' AND a.run_started_at IS NOT NULL AND a.updated_at IS NOT NULL AND a.updated_at >= a.run_started_at,
        dateDiff('millisecond', a.run_started_at, a.updated_at) / 1000, NULL) AS observed_elapsed_seconds
FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
) AS a
INNER JOIN (
    SELECT DISTINCT project, issue_key, repo, number, head_sha
    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id
)
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
)`,
	`CREATE OR REPLACE VIEW events.l537_flatone
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (ci_due, ci_claims, private_repo_count) FROM events.l537_flat_of(issues = [({project:String}, {issue_key:String})]) WHERE repo != ''`,
	`CREATE OR REPLACE VIEW events.l537_flatzero
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (ci_due, ci_claims, private_repo_count) FROM (
WITH (SELECT groupUniqArray((toString(project), issue_key, toString(repo), number, head_sha)) FROM (
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM (SELECT project, issue_key, repo, number FROM events.pull_request_credits WHERE (project, repo, number) IN (SELECT project, repo, number FROM events.pull_request_credit_events WHERE (project, to_issue) IN [({project:String}, {issue_key:String})]) AND (project, issue_key) IN [({project:String}, {issue_key:String})])
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM (SELECT project, issue_key, repo, number FROM events.pull_request_credits WHERE (project, repo, number) IN (SELECT project, repo, number FROM events.pull_request_credit_events WHERE (project, to_issue) IN [({project:String}, {issue_key:String})]) AND (project, issue_key) IN [({project:String}, {issue_key:String})])
        ) AS c ON c.repo = d.repository AND c.number = d.number
        GROUP BY project, issue_key, repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k
)) AS issue_heads
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayConcat(queues, runs, unsplit) AS ci_claims
FROM (
    SELECT *,
        arraySort(x -> x.1, arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT project, issue_key, repo, number,
            uniqExactIf((repo, object_id), observation = 'job') AS job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
            uniqExactIf((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
            uniqExactIf((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
            uniqExactIf((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
            if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
                minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
            if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
            uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
            countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
            groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
            groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
            groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
        FROM (
            SELECT *,
                ifNull(started_at, queued_at) AS unsplit_start,
                -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
                -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
                -- read now; NULL where nothing moves by the clock.
                if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                    toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
                if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
                if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
                if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
                ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
                ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
                ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
            FROM (
                SELECT * EXCEPT (job_attempts) FROM (
                    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
                        PARTITION BY project, issue_key, repo, number, run_id
                    ) AS job_attempts
                    FROM (
                        SELECT project, issue_key, repo, number, 'job' AS observation, job_id AS object_id, run_id,
                            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
                            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
                            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
                        FROM (
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, repo, number, g.head_sha AS head_sha, job_id, best.1 AS run_id,
    if(best.2 = 0, NULL, toNullable(best.2)) AS run_attempt,
    best.3 AS name, best.4 AS status, best.5 AS conclusion,
    best.6 AS queued_at, best.7 AS started_at, best.8 AS completed_at,
    toUInt8(ifNull(m.marker_order > (best.10, best.9) OR m.unknown_at > best.9, false)) AS superseded,
    toUInt8(NOT did_not_run AND (best.4 != 'completed' OR best.8 IS NULL)) AS is_open,
    -- GitHub gives a job cancelled in the queue, or failed before a runner took
    -- it, a start time equal to its creation time; only the absent runner shows
    -- that it never ran.
    toUInt8(ifNull(best.4 = 'completed' AND (best.5 = 'skipped'
        OR (best.5 IN ('cancelled', 'failure') AND best.11 = '')
        OR (best.5 = 'cancelled' AND (best.7 IS NULL OR best.8 < best.7))), false)) AS did_not_run,
    toUInt8(ifNull(NOT is_open AND NOT did_not_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 < best.7, false)) AS invalid_run,
    multiIf(is_open, NULL,
        did_not_run, if(best.5 != 'skipped' AND best.6 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.6,
            dateDiff('millisecond', best.6, best.8) / 1000, NULL),
        best.6 IS NOT NULL AND best.7 IS NOT NULL AND best.7 >= best.6,
            dateDiff('millisecond', best.6, best.7) / 1000, NULL) AS observed_queue_seconds,
    multiIf(did_not_run, toNullable(toFloat64(0)),
        NOT is_open AND NOT invalid_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.7,
            toNullable(dateDiff('millisecond', best.7, best.8) / 1000), NULL) AS observed_run_seconds,
    if(is_open, if(best.4 IN ('queued', 'waiting', 'requested', 'pending'), best.6, ifNull(best.7, best.6)), NULL) AS open_start,
    multiIf(NOT is_open, '',
        best.4 = 'completed' OR m.marker_order.1 = 4 OR p.parent_status = 'completed'
            OR (best.1 != 0 AND open_start IS NOT NULL AND rm.completed_at >= open_start)
            OR (open_start IS NOT NULL AND as_of >= open_start + INTERVAL 6 HOUR), 'end_missing',
        superseded, 'unknown',
        p.parent_status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
        'unknown') AS open_state
FROM (
    SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
        h.head_sha AS head_sha, j.job_id AS job_id,
        argMax((j.run_id, j.run_attempt, j.name, j.status, j.conclusion, j.created_at, j.started_at, j.completed_at, j.received_at, j.action_rank, j.runner_name),
            (j.action_rank, j.received_at)) AS best
    FROM events.ci_jobs_by_head AS j
    INNER JOIN (
        SELECT DISTINCT project, issue_key, repo, number, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
)
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1
)
                        UNION ALL
                        SELECT project, issue_key, repo, number, 'run', run_id, run_id,
                            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
                            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
                            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
                            multiIf(NOT is_open, '',
                                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                                superseded, 'unknown',
                                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                                'unknown') AS open_state, conclusion,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                            if(run_attempt IS NULL, started_at, NULL)
                        FROM (
SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
    h.head_sha AS head_sha, a.run_id AS run_id,
    if(a.run_attempt = 0, NULL, toNullable(a.run_attempt)) AS run_attempt,
    a.name AS name, a.status AS status, a.conclusion AS conclusion,
    if(a.run_attempt = 1, a.created_at, NULL) AS queued_at, a.run_started_at AS started_at,
    if(a.status = 'completed', a.updated_at, NULL) AS completed_at,
    toUInt8(ifNull(
        (a.action_rank < 3 AND m.completed_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 3 AND m.completed_at > a.received_at)
        OR (a.action_rank < 2 AND m.in_progress_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 2 AND m.in_progress_at > a.received_at)
        OR (a.action_rank < 1 AND m.requested_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 1 AND m.requested_at > a.received_at)
        OR m.unknown_at > a.received_at, false)) AS superseded,
    if(a.status = 'completed' AND a.run_started_at IS NOT NULL AND a.updated_at IS NOT NULL AND a.updated_at >= a.run_started_at,
        dateDiff('millisecond', a.run_started_at, a.updated_at) / 1000, NULL) AS observed_elapsed_seconds
FROM (
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
)
) AS a
INNER JOIN (
    SELECT DISTINCT project, issue_key, repo, number, head_sha
    FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM (SELECT tupleElement(x, 1) AS project, tupleElement(x, 2) AS issue_key, tupleElement(x, 3) AS repo, tupleElement(x, 4) AS number, tupleElement(x, 5) AS head_sha FROM (SELECT arrayJoin(issue_heads) AS x))
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id
)
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
)
) WHERE repo != ''`,
}

func line537Measure(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	schema, admin := store.Client(telemetrytest.Schema), store.Client(telemetrytest.Admin)
	defer line537Log(t, store)
	for _, statement := range line537Make {
		if err := schema.Exec(t.Context(), statement); err != nil {
			name, _, _ := strings.Cut(statement, "\n")
			t.Logf("L537 make %s: %v", name, err)
		}
	}
	const hash = ", join_algorithm = 'hash'"
	var one string
	for _, view := range []string{"issue_ci_waits", "l537_direct", "l537_flatone", "l537_flatzero"} {
		query := "SELECT * FROM events." + view + "(project = 'TL', issue_key = 'TL-96')"
		got, err := admin.Query(t.Context(), query)
		if err != nil {
			t.Logf("L537 %s does not answer: %v", view, err)
			continue
		}
		if one == "" {
			one = got
		}
		t.Logf("L537 variant %s: %d bytes, as main %t", view, len(got), got == one)
		line537Reads(t, store, view+"-TL-96", query, "", 9)
		line537Reads(t, store, view+"-hash-TL-96", query, hash, 9)
		line537Reads(t, store, view+"-TL-0", "SELECT * FROM events."+view+"(project = 'TL', issue_key = 'TL-0')", "", 5)
		line537Plan(t, store, view, query)
	}
	batch := make([]string, 0, 250)
	for n := 1; n <= 250; n++ {
		batch = append(batch, fmt.Sprintf("('P%d', 'P%d-%d')", n%20, n%20, 10000+n))
	}
	const refreshSettings = ", join_use_nulls = 0, query_plan_join_swap_table = 0"
	const digest = "SELECT count(), sum(job_count), groupBitXor(cityHash64(formatRow('JSONEachRow', * EXCEPT (ci_claims), arraySort(ci_claims)))) FROM "
	var many string
	for _, view := range []string{"issue_ci_summary_of", "l537_flatscan_of", "l537_flat_of"} {
		query := "events." + view + "(issues = [" + strings.Join(batch, ", ") + "])"
		got, err := admin.Query(t.Context(), digest+query+" SETTINGS max_threads = 2"+refreshSettings)
		if err != nil {
			t.Logf("L537 %s does not answer the batch: %v", view, err)
			continue
		}
		if many == "" {
			many = got
		}
		t.Logf("L537 batch %s: %q, as main %t", view, strings.TrimSpace(got), got == many)
		line537Reads(t, store, view+"-batch", "SELECT * FROM "+query, refreshSettings, 5)
		line537Reads(t, store, view+"-hash-batch", "SELECT * FROM "+query, refreshSettings+hash, 5)
	}
	line537Profile(t, store, "waits", "SELECT * FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-96')")
	line537Profile(t, store, "flatzero", "SELECT * FROM events.l537_flatzero(project = 'TL', issue_key = 'TL-96')")
}

func line537Reads(t *testing.T, store *telemetrytest.Store, comment, query, settings string, times int) {
	t.Helper()
	for range times {
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), query+" FORMAT Null SETTINGS max_threads = 2, log_comment = 'l537-"+comment+"'"+settings); err != nil {
			t.Logf("L537 refused %s: %v", comment, err)
			return
		}
	}
}

func line537Plan(t *testing.T, store *telemetrytest.Store, comment, query string) {
	t.Helper()
	var took []time.Duration
	for range 5 {
		began := time.Now()
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), "EXPLAIN PIPELINE "+query); err != nil {
			t.Logf("L537 plan of %s: %v", comment, err)
			return
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	t.Logf("L537 plan %s: %d ms", comment, took[2].Milliseconds())
}

func line537Profile(t *testing.T, store *telemetrytest.Store, comment, query string) {
	t.Helper()
	line537Reads(t, store, "profile-"+comment, query, "", 12)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Logf("L537 flush: %v", err)
		return
	}
	of := "FROM system.trace_log WHERE trace_type = 'CPU' AND query_id IN (SELECT query_id FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = 'l537-profile-" + comment + "')"
	for _, kind := range []struct{ name, frames, limit string }{
		{"within", "arrayJoin(arrayDistinct(arrayMap(x -> demangle(addressToSymbol(x)), trace)))", "170"},
		{"self", "demangle(addressToSymbol(trace[1]))", "30"},
	} {
		answer, err := admin.Query(t.Context(), "SELECT round(100 * count() / (SELECT count() "+of+"), 1) AS share, count(), substring(f, 1, 170) FROM (SELECT "+kind.frames+" AS f "+of+") "+
			"GROUP BY f ORDER BY 2 DESC LIMIT "+kind.limit+" SETTINGS allow_introspection_functions = 1")
		if err != nil {
			t.Logf("L537 profile %s: %v", comment, err)
			return
		}
		for line := range strings.Lines(answer) {
			t.Logf("L537 %s %s %s", kind.name, comment, strings.TrimSpace(line))
		}
	}
}

func line537Log(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Logf("L537 flush: %v", err)
	}
	answer, err := admin.Query(t.Context(), "SELECT log_comment, count(), min(query_duration_ms), quantileExact(0.5)(query_duration_ms), max(query_duration_ms), "+
		"intDiv(quantileExact(0.5)(ProfileEvents['OSCPUVirtualTimeMicroseconds']), 1000), max(read_rows), max(read_bytes), max(memory_usage) "+
		"FROM system.query_log WHERE log_comment LIKE 'l537-%' AND type = 'QueryFinish' GROUP BY log_comment ORDER BY min(event_time_microseconds)")
	if err != nil {
		t.Logf("L537 log: %v", err)
	}
	for line := range strings.Lines(answer) {
		t.Logf("L537 read %q", strings.TrimSpace(line))
	}
}
