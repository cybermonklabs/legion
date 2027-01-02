package telemetry_test

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// Of 3,000 pull requests, issues and requests, one in ten is project PRIV's, in repository priv/repo,
// and the others are project PUB's, in pub/repo. PUB-2's pull request is in priv/repo too, and PUB-3
// has a second one there, reviewed first.
const pullRequestCreditsSeed = `INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at)
		SELECT if(number % 10 = 0, 'PRIV', 'PUB') AS p, number + 1, toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), if(number % 10 = 0 OR number = 1, 'priv/repo', 'pub/repo'),
			number + 1, concat(p, '-', toString(number + 1)), toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(3000)
		UNION ALL SELECT 'PUB', 9001, toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), 'priv/repo', 9001, 'PUB-3', toDateTime64('2026-12-27 12:00:00', 3, 'UTC')`

var derivedViewsSeed = []string{
	pullRequestCreditsSeed,
	`INSERT INTO events.pull_request_head_events (repository, number, fact_key, head_sha, received_at)
		SELECT if(n % 10 = 1 OR n IN (2, 9001), 'priv/repo', 'pub/repo'), n, concat('f', toString(n)), hex(cityHash64(n)), toDateTime64('2026-12-27 12:00:00', 3, 'UTC')
		FROM (SELECT if(number = 3000, 9001, number + 1) AS n FROM numbers(3001))`,
	`INSERT INTO events.pull_request_reviews (repository, number, review_id, action, fact_key, received_at, reviewer, state, submitted_at, body)
		SELECT if(n % 10 = 1 OR n IN (2, 9001), 'priv/repo', 'pub/repo'), n, n, 'submitted', concat('r', toString(n)), toDateTime64('2026-12-27 12:00:00', 3, 'UTC') - if(n = 9001, 60, 0) AS at,
			'reviewer', 'approved', at, 'body' FROM (SELECT if(number = 3000, 9001, number + 1) AS n FROM numbers(3001))`,
	`INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, conclusion, name, created_at, started_at, completed_at, received_at)
		SELECT if(n % 10 = 1 OR n IN (2, 9001), 'priv/repo', 'pub/repo'), hex(cityHash64(n)), n, n, 1, 4, 'completed', 'success', 'job', at, at, at, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') AS at
		FROM (SELECT if(number = 3000, 9001, number + 1) AS n FROM numbers(3001))`,
	`INSERT INTO events.ci_runs_by_head (repository, head_sha, run_id, run_attempt, action_rank, status, conclusion, name, created_at, run_started_at, updated_at, received_at)
		SELECT if(n % 10 = 1 OR n IN (2, 9001), 'priv/repo', 'pub/repo'), hex(cityHash64(n)), n, 1, 3, 'completed', 'success', 'flow', at, at, at, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') AS at
		FROM (SELECT if(number = 3000, 9001, number + 1) AS n FROM numbers(3001))`,
	`INSERT INTO events.ci_run_requests (repository, run_id, run_attempt, requested_at)
		SELECT if(number % 10 = 0, 'priv/repo', 'pub/repo'), number + 1, 1, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(3000)`,
	`INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, created_at, started_at, completed_at,
			head_sha, runner_name, default_branch, steps_read)
		SELECT if(number % 10 = 0, 'priv/repo', 'pub/repo'), toString(number + 1), '1', toString(number + 1), 'completed', 4, 'completed', 'success', 'job', 'flow',
			toDateTime64('2026-12-27 12:00:00', 3, 'UTC') AS at, at, toDateTime64('2026-12-27 12:01:00', 3, 'UTC'), hex(cityHash64(number)), 'runner', 'main', 1 FROM numbers(3000)`,
	`INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, event, head_sha, pull_requests, created_at, run_started_at, updated_at)
		SELECT if(number % 10 = 0, 'priv/repo', 'pub/repo'), toString(number + 1), '1', 'completed', 3, 'completed', if(number % 2 = 0, 'cancelled', 'success'), 'flow',
			if(number % 2 = 0, 'push', 'pull_request'), hex(cityHash64(number)), [number + 1],
			toDateTime64('2026-12-27 12:00:00', 3, 'UTC') AS at, at, toDateTime64('2026-12-27 12:01:00', 3, 'UTC') FROM numbers(3000)`,
	`INSERT INTO events.github_deliveries (fact_key, repository, kind, action, number, received_at, payload)
		SELECT concat(move.1, toString(number)), if(number % 10 = 0, 'priv/repo', 'pub/repo'), 'pr', move.1, number + 1, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') + move.2, move.3
		FROM numbers(3000) ARRAY JOIN [('enqueued', 0, '{}'), ('dequeued', 60, '{"reason":"QUEUE_CLEARED"}'), ('closed', 120, '{"merged_at":"2026-12-27T12:02:00Z"}')] AS move`,
	"SYSTEM STOP VIEW events.tree_fact_rows_refresh",
	"TRUNCATE TABLE events.tree_fact_rows",
	`INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, root, started, start_at, start_actor_kind, start_actor_id)
		SELECT toStartOfHour(now64(3, 'UTC')), 'snapshot', if(number = 3000, 3001, 0), if(number = 3000, '', if(number % 10 = 0, 'PRIV', 'PUB')) AS p, if(p = '', '', concat(p, '-', toString(number + 1))) AS k,
			toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), k, p != '', toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), 'user', 'someone' FROM numbers(3001)`,
	"SYSTEM STOP VIEW events.issue_blocked_by_edge_rows_refresh",
	"TRUNCATE TABLE events.issue_blocked_by_edge_rows",
	`INSERT INTO events.issue_blocked_by_edge_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, blocker_project, blocker_key, from_at, open, added_by, source)
		SELECT toStartOfHour(now64(3, 'UTC')), 'snapshot', if(number = 3000, 3001, 0), if(number = 3000, '', if(number % 10 = 0, 'PRIV', 'PUB')) AS p, if(p = '', '', concat(p, '-', toString(number + 1))),
			if(number % 10 = 5, 'PRIV', p) AS b, if(b = '', '', concat(b, '-7')), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), 1, 'someone', 'dispatch' FROM numbers(3001)`,
	"SYSTEM STOP VIEW events.issue_blocker_wait_rows_refresh",
	"TRUNCATE TABLE events.issue_blocker_wait_rows",
	`INSERT INTO events.issue_blocker_wait_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, blocker_key, blocker_known, from_at, to_at)
		SELECT toStartOfHour(now64(3, 'UTC')), 'snapshot', if(number = 3000, 3001, 0), if(number = 3000, '', if(number % 10 = 0, 'PRIV', 'PUB')) AS p, if(p = '', '', concat(p, '-', toString(number + 1))),
			if(p = '', '', concat(if(number % 10 = 5, 'PRIV', p), '-7')), 1, toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), toDateTime64('2026-12-27 13:00:00', 3, 'UTC') FROM numbers(3001)`,
}

func pubAndPrivStore(t *testing.T, seed ...string) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	admin := store.Client(telemetrytest.Admin)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"pub/repo"}},
		{Project: "PRIV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"priv/repo"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PUB and PRIV: %v", err)
	}
	for _, statement := range seed {
		if strings.HasPrefix(statement, "INSERT") {
			statement += oneInsertedPart
		}
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
	return store
}

func comparePublicRows(t *testing.T, store *telemetrytest.Store, view, shown, columns, rule string) {
	t.Helper()
	got := store.Query(t, telemetrytest.Reader, fmt.Sprintf("SELECT * FROM events.%s_public%s ORDER BY ALL", view, shown))
	want := store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT %s FROM events.%s%s WHERE %s ORDER BY ALL", columns, view, shown, rule))
	if got != want || want == "" {
		t.Errorf("events.%s_public shows %d rows, want the %d public rows of events.%s, equal in each column", view, strings.Count(got, "\n")+1, strings.Count(want, "\n")+1, view)
		gotRows, wantRows := strings.Split(got, "\n"), strings.Split(want, "\n")
		for row := range min(len(gotRows), len(wantRows)) {
			if gotRows[row] != wantRows[row] {
				t.Logf("first differing row %d:\n got %q\nwant %q", row+1, gotRows[row], wantRows[row])
				break
			}
		}
	}
}

type derivedViewRead struct{ parameters, fails, and string }

type derivedView struct {
	name, shown, columns, rule string
	reads                      []derivedViewRead
	open                       []string
}

func throws(parameters string, conditions ...string) (reads []derivedViewRead) {
	for _, condition := range conditions {
		reads = append(reads, derivedViewRead{parameters: parameters, fails: condition})
	}
	return reads
}

var ruleHolders = map[string]string{"first_starts_public": "first_starts_public_of_snapshot",
	"issue_blocked_by_edges_public": "issue_blocked_by_edges_public_of_snapshot"}

func checkDerivedPublicViews(t *testing.T, store *telemetrytest.Store, views []derivedView) {
	t.Helper()
	for _, view := range views {
		public := view.name + "_public"
		comparePublicRows(t, store, view.name, view.shown, view.columns, view.rule)
		checkReadsOfPublicRowsAlone(t, store, public, view.reads, cmp.Or(ruleHolders[public], public), view.open)
	}
}

func checkReadsOfPublicRowsAlone(t *testing.T, store *telemetrytest.Store, public string, reads []derivedViewRead, changed string, open []string) {
	t.Helper()
	ctx := t.Context()
	failed := func(firstOnly bool) (failed []string) {
		t.Helper()
		for _, read := range reads {
			for _, settings := range []string{"", " SETTINGS optimize_move_to_prewhere_if_final = 1", " SETTINGS enable_analyzer = 0", " SETTINGS short_circuit_function_evaluation = 'disable'",
				" SETTINGS enable_analyzer = 0, optimize_move_to_prewhere_if_final = 1, short_circuit_function_evaluation = 'disable'"} {
				shown := "SELECT count() FROM events." + public + read.parameters
				query := fmt.Sprintf("%s WHERE throwIf(%s) = 0%s%s", shown, read.fails, read.and, settings)
				login := telemetrytest.ReaderPlans
				if settings == "" {
					login = telemetrytest.Reader
				}
				if _, err := store.Client(login).Query(ctx, query); eventstoreaccess.IsCode(err, throwIfNonZero) {
					failed = append(failed, query)
					if firstOnly {
						return failed
					}
				} else if err != nil {
					if _, refused := store.Client(login).Query(ctx, shown+settings); refused == nil || !strings.Contains(settings, "enable_analyzer = 0") {
						t.Fatalf("%s: %v", query, err)
					}
				}
			}
		}
		return failed
	}
	for _, query := range failed(false) {
		t.Errorf("events.%s: a read met a row that the view leaves out: %s", public, query)
	}
	restore := changedView(t, store, changed, open...)
	if len(failed(true)) == 0 {
		t.Errorf("control: events.%s fails no read with events.%s in its former form, so the reads cannot fail", public, changed)
	}
	restore()
}

const derivedViewNoLimit = "\nLIMIT 18446744073709551615"

// Migration 20261229030000_public_views_derived gives each view here and in the next test a form that
// answers a read from its public rows alone. Each condition fails on rows that the view leaves out and on
// no other. The reads run as Reader, and as ReaderPlans with planner settings; only the old planner may refuse a
// view, as it refuses the views that read a parameterized view. Control: the view made again in its form before the migration fails at least one of the reads.
func TestADerivedPublicViewOfIssuesReturnsItsPublicRowsAlone(t *testing.T) {
	const (
		issue  = "(project = '%s', issue_key = '%s')"
		issues = "(issues = 'PUB-%')"
		roots  = "(issues = 'PUB-%', at = '2026-12-27 13:00:00')"
	)
	shownIssue := fmt.Sprintf(issue, "PUB", "PUB-3")
	issueReads := slices.Concat(throws(fmt.Sprintf(issue, "PRIV", "PRIV-1"), "repo != ''"), throws(fmt.Sprintf(issue, "PUB", "PUB-2"), "repo != ''"),
		throws(shownIssue, "repo = 'priv/repo'"))
	apart := []string{",\n    rowNumberInAllBlocks() AS apart", "", "PREWHERE ", "WHERE "}
	checkDerivedPublicViews(t, pubAndPrivStore(t, derivedViewsSeed...), []derivedView{
		{"first_starts", "", "*", "project = 'PUB'", throws("", "project = 'PRIV'", "startsWith(issue_key, 'PRIV')"), apart},
		{"issue_blocked_by_edges", "", "*", "project = 'PUB' AND blocker_project = 'PUB'",
			throws("", "project = 'PRIV'", "startsWith(blocker_key, 'PRIV')"), apart},
		{"review_rounds", "", "* REPLACE (toUInt32(row_number() OVER (PARTITION BY project, issue_key ORDER BY submitted_at, review_id)) AS round)",
			"project = 'PUB' AND repo = 'pub/repo'",
			throws("", "project = 'PRIV'", "startsWith(issue_key, 'PRIV')", "issue_key = 'PUB-2'", "repo = 'priv/repo'"), []string{"PREWHERE ", "WHERE "}},
		{"pull_request_heads", shownIssue, "*", "repo = 'pub/repo'", issueReads, []string{derivedViewNoLimit, ""}},
		{"issue_ci_jobs", shownIssue, "*", "repo = 'pub/repo'", issueReads, []string{derivedViewNoLimit, ""}},
		{"issue_ci_runs", shownIssue, "*", "repo = 'pub/repo'", issueReads, []string{derivedViewNoLimit, ""}},
		{"issue_blocker_waits", issues, "*", "project = 'PUB' AND blocker_project = 'PUB'", throws(issues, "project = 'PRIV'", "startsWith(blocker_key, 'PRIV')"), []string{derivedViewNoLimit, ""}},
		{"issue_roots", roots, "*", "project = 'PUB'", throws(roots, "project = 'PRIV'", "startsWith(issue_key, 'PRIV')"), []string{derivedViewNoLimit, ""}},
	})
}

func TestADerivedPublicViewOfCIReturnsItsPublicRowsAlone(t *testing.T) {
	const (
		repository = "(repository = '%s', since = '2026-12-27 00:00:00', until = '2026-12-28 00:00:00')"
		project    = "(project = 'PUB', since = '2026-12-27 00:00:00', until = '2026-12-28 00:00:00')"
	)
	shownRepository, leftOutRepository := fmt.Sprintf(repository, "pub/repo"), fmt.Sprintf(repository, "priv/repo")
	checkDerivedPublicViews(t, pubAndPrivStore(t, derivedViewsSeed...), []derivedView{
		{"ci_run_requests", "", "repository, run_id, run_attempt, requested_at", "repository = 'pub/repo'", throws("", "repository = 'priv/repo'"),
			[]string{"WITH rowNumberInAllBlocks() AS apart\n", "", "PREWHERE ", "WHERE "}},
		{"project_ci_jobs", project, "*", "repository = 'pub/repo'", throws(project, "repository = 'priv/repo'"), []string{derivedViewNoLimit, ""}},
		{"project_ci_runs", project, "*", "repository = 'pub/repo'", throws(project, "repository = 'priv/repo'"), []string{derivedViewNoLimit, ""}},
		{"repository_ci_rework", shownRepository, "*", "1", throws(leftOutRepository, "toString(run_id) != ''"), []string{derivedViewNoLimit, ""}},
		{"repository_ci_queue_removals", shownRepository, "*", "1", throws(leftOutRepository, "pull_request > 0"), []string{derivedViewNoLimit, ""}},
	})
}

const githubUseViewsSeed = `INSERT INTO events.github_rate (message_id, scope_kind, scope_id, deployment, project, program, process, process_started_at, seq, read_at, leaving,
		windows, callers, holds_set, source, project_key, written_at)
	SELECT scope_id, 'installation', concat(p, '-', toString(number)) AS scope_id, p, if(number % 10 = 0, 'PRIV', 'PUB') AS p, 'legion-daemon', concat(p, '/1'),
		toDateTime64('2026-12-27 12:00:00', 9, 'UTC') AS at, 1, at + INTERVAL 1 MINUTE, 1, [('core', 5000, 4000, 1000, at + INTERVAL 1 HOUR)], [('caller', [('core', '2xx', 2), ('core', 'refused', 1)])],
		[(scope_id, 'installation', scope_id, 'all', '', at, at + INTERVAL 1 MINUTE, 'own_backoff', p)], 'legion-daemon', p, toDateTime64('2026-12-27 12:01:00', 3, 'UTC') FROM numbers(3000)`

func TestAGithubUseViewReturnsItsPublicRowsAlone(t *testing.T) {
	store := pubAndPrivStore(t, githubUseViewsSeed)
	apart, former := []string{"WITH rowNumberInAllBlocks() AS apart\n", ""}, []string{"PREWHERE ", "WHERE "}
	for _, view := range []struct {
		name, key, changed string
		open               []string
	}{
		{"github_holds", "hold_id", "github_holds", slices.Concat(apart, former)},
		{"github_quota", "scope_id", "github_quota", slices.Concat(apart, former)},
		{"github_use_hourly", "scope_id", "github_use_hourly_at", former},
		{"github_refused_hourly", "scope_id", "github_use_hourly_at", former},
		{"github_refused_hourly", "scope_id", "github_refused_hourly", former},
	} {
		if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf("SELECT count(), countIf(startsWith(%s, 'PUB')) FROM events.%s", view.key, view.name)); got != "2700\t2700" {
			t.Errorf("events.%s shows (rows, rows of PUB) %q, want PUB's 2700 alone", view.name, got)
		}
		checkReadsOfPublicRowsAlone(t, store, view.name, throws("", fmt.Sprintf("startsWith(%s, 'PRIV')", view.key)), view.changed, view.open)
	}
}

// Of 3,000 events in each source, one in ten is project PRIV's. The rows hold each kind, actor and payload that
// events.issue_events tells apart, events of no issue, and later versions of an event, so that a change to an expression of
// that view shows in a row. One in ten of Dispatch's is a result that no public issue records, and one in ten is a result
// that PUB records on its own. The second insert of credits moves a pull request, by time and then by event id, deletes a
// move and a credit, credits an issue of another project, and gives PRIV credits in PUB's repository.
var issueEventsSeed = []string{
	pullRequestCreditsSeed,
	`INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, source_rank, is_deleted, written_at)
		SELECT c.2, c.3 + number, toDateTime64('2026-12-27 12:00:00', 3, 'UTC') + toIntervalHour(c.4), 'pub/repo', number, c.5, c.6, c.7, toDateTime64('2026-12-27 12:00:00', 3, 'UTC')
		FROM numbers(3000) ARRAY JOIN [(3, 'PUB', 10000, 1, 'PUB-1', 1, 0), (4, 'PUB', 10000, 0, 'PUB-2', 1, 0), (5, 'PUB', 10000, 1, 'PUB-9', 1, 1),
			(6, 'PUB', 0, 0, 'PUB-9', 2, 1), (7, 'PUB', 10000, 1, 'ZED-1', 1, 0), (8, 'PRIV', 10000, 1, 'PRIV-8', 1, 0)] AS c WHERE number % 100 = c.1`,
	`INSERT INTO events.pull_request_facts (fact_key, repository, number, kind, action, received_at, payload)
		SELECT concat(arrayJoin(if(n % 10 = 3, ['f', 'g'], ['f'])), toString(n)), if(n % 10 = 1 OR n IN (2, 9001), 'priv/repo', 'pub/repo'), n, if(n % 3 = 0, 'review', 'pr'),
			if(n % 3 = 0, 'submitted', 'opened'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC') + toIntervalHour(arrayJoin([0, 1])), if(n % 4 = 0, '{}', '{"state":"open"}')
		FROM (SELECT if(number = 3000, 9001, number + 1) AS n FROM numbers(3001))`,
	`INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, result_issue, body, status, phase, ask_state, written_at)
		SELECT number, ['issue.updated', 'comment.created', 'issue.updated', 'handoff.recorded', 'ask.created', if(number % 4 = 1, 'result.recorded', 'result.retracted'),
				'result.recorded', 'issue.updated', 'issue.claimed', 'comment.created'][1 + number % 10],
			if(number % 10 = 0, 'PRIV', 'PUB') AS p, if(number % 10 = 7, '', concat(p, '-', toString(number))), if(number % 3 = 0, 'user', 'session'), concat(p, 'actor'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'),
			multiIf(number % 10 = 5, if(number % 40 < 20, 'PRIV-1', ''), number % 10 = 6, 'PUB-1', ''), 'first line\nsecond line', if(number % 10 IN (2, 9), 'todo', ''),
			'review', 'open', toDateTime64('2026-12-27 12:00:00', 3, 'UTC') FROM numbers(3000)`,
	"INSERT INTO events.issue_facts SELECT * REPLACE (2 AS source_rank, 'done' AS status) FROM events.issue_facts WHERE event_id % 100 = 2",
	`INSERT INTO events.dispatch_records (event_id, type, project, project_key, issue_key, actor_kind, actor_id, issued_at, payload)
		SELECT number, 'step.recorded', if(number % 10 = 0, 'PRIV', 'PUB') AS p, p, if(number % 10 = 7, '', concat(p, '-', toString(number))), if(number % 3 = 0, 'user', 'session'),
			concat(p, 'actor'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), ['{"kind":"step","role":"plan","result":"done"}', '{"kind":"step"}', '{"role":"plan","result":"done"}',
				'{"kind":"step","result":"done"}'][1 + number % 4] FROM numbers(3000)`,
	"INSERT INTO events.dispatch_records SELECT * REPLACE ('step.ended' AS type) FROM events.dispatch_records WHERE event_id % 100 = 1",
	`INSERT INTO events.legion_state_events (deployment, project, project_key, state_id, run, seq, at, kind, issue_key, event)
		SELECT lower(p), if(number % 10 = 0, 'PRIV', 'PUB') AS p, p, concat('state', toString(number % 7)), concat('run', toString(number % 5)), number, toDateTime64('2026-12-27 12:00:00', 3, 'UTC'),
			if(number % 3 = 0, 'snapshot', 'change'), if(number % 10 = 7, '', concat(p, '-', toString(number))),
			'{"changes":[{"field":"status","role":"plan","new":"done"},{"field":"wait","new":2}]}' FROM numbers(3000)`,
	"INSERT INTO events.legion_state_events SELECT * REPLACE ('gate' AS kind) FROM events.legion_state_events WHERE seq % 100 = 1",
	`INSERT INTO events.legion_worker_events (deployment, project, project_key, run, outbox_key, event_index, kind, issue_key, role, session, at, event)
		SELECT lower(p), if(number % 10 = 0, 'PRIV', 'PUB') AS p, p, concat('run', toString(number % 7)), toString(number), number % 3,
			['launch', 'prompt', 'prompt_refused', 'prompt_result', 'ended'][1 + number % 5], if(number % 10 = 7, '', concat(p, '-', toString(number))), if(number % 2 = 0, 'implement', 'review'),
			concat(p, 'session'), toDateTime64('2026-12-27 12:00:00', 3, 'UTC'), if(number % 4 < 2, '{"model":"m","reason":"why","outcome":"sent"}', '{"start":"fresh","model":"m","reason":"why","outcome":"sent"}') FROM numbers(3000)`,
	"INSERT INTO events.legion_worker_events SELECT * REPLACE ('ended' AS kind) FROM events.legion_worker_events WHERE toUInt64(outbox_key) % 100 = 1",
}

func TestThePublicViewOfIssueEventsReturnsItsPublicRowsAlone(t *testing.T) {
	checkDerivedPublicViews(t, pubAndPrivStore(t, issueEventsSeed...), []derivedView{
		{"issue_events", "", `* REPLACE (
			if(source IN ('dispatch', 'record') AND issue_events.actor_kind = 'session', 'system', issue_events.actor_kind) AS actor_kind,
			if(source IN ('dispatch', 'record') AND issue_events.actor_kind = 'session', 'dispatch', actor_id) AS actor_id,
			if(source = 'worker' OR (source IN ('dispatch', 'record') AND issue_events.actor_kind = 'session'), '', session) AS session,
			if(source = 'worker', '', ref) AS ref,
			if(source = 'worker' AND kind = 'launch', replaceRegexpOne(detail, ' ?m$', ''), detail) AS detail)`,
			"project = 'PUB' AND repository != 'priv/repo' AND NOT (startsWith(kind, 'result.') AND endsWith(ref, '5'))",
			slices.Concat(throws("", "project = 'PRIV'", "startsWith(issue_key, 'PRIV')", "repository = 'priv/repo'"),
				[]derivedViewRead{{fails: "project = 'PRIV'", and: " AND source != ''"}, {fails: "repository = 'priv/repo'", and: " AND source != ''"}}),
			[]string{"PREWHERE ", "WHERE "}},
	})
}

// Each public view of a repository's CI, but the two that
// TestADerivedPublicViewOfCIReturnsItsPublicRowsAlone reads, returns its source's rows
// for a public repository, equal in each column.
func TestAPublicViewOfARepositorysCIReturnsItsSourcesRows(t *testing.T) {
	store := pubAndPrivStore(t, derivedViewsSeed...)
	const day = "repository = 'pub/repo', since = '2026-12-27 00:00:00', until = '2026-12-28 00:00:00'"
	for _, view := range []string{
		"repository_ci_runs",
		"repository_ci_jobs",
		"repository_ci_merges",
		"repository_ci_ceilings",
		"repository_ci_completeness",
		"repository_ci_job_times",
		"repository_ci_queue_times",
		"repository_ci_r5_counts",
		"repository_ci_rework_summary",
		"repository_ci_runner_minutes",
	} {
		comparePublicRows(t, store, view, "("+day+")", "*", "1")
	}
	for _, view := range []string{
		"repository_ci_wait_summary",
		"repository_ci_wait_part_ranks",
		"repository_ci_wait_parts",
		"repository_ci_waits",
	} {
		comparePublicRows(t, store, view, "("+day+", required = ['job'])", "*", "1")
	}
}
