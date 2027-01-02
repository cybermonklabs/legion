package cievents

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The read of one head's give-ups (headGaveUp, which Read runs) reads only that head's rows of the
// record and of the pull request tables: no scan of ci_check_runs, ci_check_suites,
// ci_workflow_runs, pull_request_heads or pull_request_former_heads returns or filters out more
// rows a loop than the head holds in that table, and none has an index condition that names no
// value of its index's first key, with sequential and bitmap scans off. Such a condition walks
// every entry of the index and tests each, and no row count shows the entries it passes over. Head
// A, an open pull request's head, holds 2 runs, 1 suite and 1 workflow run; head B, also open, 40
// runs, 4 suites and 4 workflow runs, and its pull request 3 former heads; head C, a merge-group
// head, 4 merge_group workflow runs. 400 open heads of 20 other repositories stand beside them: the
// statement takes its heads from an array, so the planner knows only what an average head holds, and
// in a table of a few rows it reads them all. Postgres moves the head filter into a DISTINCT ON subquery
// only where its keys name the head, and never into a set operation that holds EXCEPT, so a key
// without the head reads B's rows, and quiet_heads' former-head exclusion as an EXCEPT reads every
// open head, every merge-group run and every former head.
// Mutants: need 7's newest attempt keyed by run alone (a scan of ci_workflow_runs reads B's;
// fails); quiet_heads' exclusion as an EXCEPT (a scan of pull_request_heads reads B's; fails); no
// pull_request_former_heads_repo_head (a scan of pull_request_former_heads walks its primary key,
// (repo, number, head_sha), by head_sha; fails).
func TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b, c := headSHA(101), headSHA(102), headSHA(103)
	w.openHead(testRepo, 101, a)
	w.openHead(testRepo, 102, b)
	for former := range 3 {
		w.formerHead(testRepo, 102, headSHA(110+former))
	}
	held := map[string]map[string]int{a: {"pull_request_heads": 1, "pull_request_former_heads": 0}, b: {}, c: {}}
	seed := func(sha string, suites, runsPerSuite int, base int64, event string) {
		for s := range suites {
			suite := base + int64(s)*100
			w.suite(suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: runsPerSuite + 1,
				updatedAt: mins(5), firstStored: mins(5), lastDeliv: new(mins(5))})
			w.attempt(attemptSeed{run: suite + 50, attempt: 1, suite: suite, sha: sha, status: "completed", event: event,
				startedAt: new(mins(0)), updatedAt: mins(5), firstStored: mins(5), lastDeliv: new(mins(5))})
			for r := range runsPerSuite {
				w.openRun(suite+1+int64(r), suite, sha, testApp, mins(1))
			}
			held[sha]["ci_check_suites"]++
			held[sha]["ci_workflow_runs"]++
			held[sha]["ci_check_runs"] += runsPerSuite
		}
	}
	seed(a, 1, 2, 10_000, "pull_request")
	seed(b, 4, 10, 20_000, "pull_request")
	seed(c, 4, 1, 30_000, "merge_group")
	w.otherHeads(400)
	w.exec(`analyze ci_check_runs, ci_check_suites, ci_workflow_runs, ci_workflow_jobs, pull_request_heads, pull_request_former_heads`)
	tx, err := w.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan"} {
		if _, err := tx.Exec(t.Context(), `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	var plan []map[string]any
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (analyze, format json) `+headGaveUp, []string{testRepo}, []string{a}, []int64{1}).Scan(&raw); err != nil {
		t.Fatalf("explain the read of one head's give-ups: %v", err)
	}
	if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	firstKey := map[string]string{}
	watched := make([]string, 0, len(held[a]))
	for relation := range held[a] {
		watched = append(watched, relation)
	}
	rows, err := tx.Query(t.Context(), `select i.relname, pg_get_indexdef(i.oid, 1, true)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class r on r.oid = x.indrelid
		where r.relname = any($1)`, watched)
	if err != nil {
		t.Fatalf("read the first key of each index of the watched tables: %v", err)
	}
	for rows.Next() {
		var index, key string
		if err := rows.Scan(&index, &key); err != nil {
			t.Fatalf("read an index's first key: %v", err)
		}
		firstKey[index] = key
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the first key of each index of the watched tables: %v", err)
	}
	var walk func(node map[string]any)
	scans, conditions := 0, 0
	walk = func(node map[string]any) {
		if relation, ok := node["Relation Name"].(string); ok {
			if most, ok := held[a][relation]; ok {
				scans++
				read := planCount(node["Actual Rows"]) + planCount(node["Rows Removed by Filter"]) + planCount(node["Rows Removed by Index Recheck"])
				if read > float64(most) {
					t.Errorf("a %s of %s reads %.0f rows a loop (%v loops), more than head A's %d:\n%s",
						node["Node Type"], relation, read, node["Actual Loops"], most, nodeText(node))
				}
				if condition, ok := node["Index Cond"].(string); ok {
					conditions++
					index, _ := node["Index Name"].(string)
					if key := firstKey[index]; key == "" || !strings.Contains(condition, "("+key+" ") {
						t.Errorf("a %s of %s through %s names no value of the index's first key %q, so it walks every entry of the index:\n%s",
							node["Node Type"], relation, index, key, nodeText(node))
					}
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(plan[0]["Plan"].(map[string]any))
	if scans == 0 || conditions == 0 {
		t.Fatalf("the plan holds %d scans of the watched tables and %d index conditions on them; the check saw nothing", scans, conditions)
	}
}

// A read of many heads finds each given-up repair of ci_repair_needs, though it asks the view only about some of the heads. Each head
// holds the repairs of one row alone, so nothing else of it makes the read ask. A need that the view gains needs a row here.
func TestAReadOfManyHeadsFindsEachGivenUpRepairOfTheView(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	seq := &sequence{}
	proved, read, failed := mins(10), mins(60), int32(502)
	attempt := func(sha string, id int64, number int, status string) attemptSeed {
		return attemptSeed{run: id, attempt: number, suite: id, sha: sha, status: status, startedAt: new(mins(0)), updatedAt: proved,
			firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: &proved}
	}
	readAttempt := func(a attemptSeed) attemptSeed {
		a.readAt, a.readStatus = &read, &failed
		return a
	}
	readUnheld := func(kind, sha string, id int64, attempt int) {
		applyEach(t, w.pool, failedRead(t, kind, id, attempt, sha, int(failed), read, seq.take()))
	}
	rows := []struct {
		name          string
		needs         []int
		noPullRequest bool
		seed          func(sha string, id int64)
	}{
		{"a run open in a completed suite", []int{1, 9}, false, func(sha string, id int64) {
			w.attempt(attempt(sha, id, 1, "completed"))
			w.openRun(id, id, sha, testApp, mins(0))
			w.doneSuite(id, sha, 1, 1, proved)
			w.readRun(id, read, failed)
		}},
		{"a suite open after its workflow run completed", []int{2}, false, func(sha string, id int64) {
			w.attempt(attempt(sha, id, 1, "completed"))
			w.doneRun(id, id, sha, testApp, mins(0))
			w.suite(suiteSeed{id: id, sha: sha, status: "in_progress", updatedAt: mins(0), firstStored: mins(0), readAt: &read, readStatus: &failed})
		}},
		{"a short suite whose listing failed", []int{3}, false, func(sha string, id int64) {
			w.attempt(attempt(sha, id, 1, "completed"))
			w.doneRun(id, id, sha, testApp, mins(0))
			w.suite(suiteSeed{id: id, sha: sha, status: "completed", conclusion: "success", latest: 2, updatedAt: proved, completedAttempt: new(int16(1)),
				firstStored: proved, lastDeliv: &proved, readAt: &read, readStatus: &failed})
		}},
		{"a short suite whose listing named one run", []int{3}, false, func(sha string, id int64) {
			w.attempt(attempt(sha, id, 1, "completed"))
			w.doneRun(id, id, sha, testApp, mins(0))
			w.doneSuite(id, sha, 2, 1, proved)
			w.exec(`update ci_check_runs set listed_attempt = 1, read_at = $2, read_status = 200 where check_run_id = $1`, id, read)
		}},
		{"an unresolved run", []int{4}, false, func(sha string, id int64) {
			w.run(runRow{ID: id, HeadSHA: sha, runState: runState{Status: "completed", Conclusion: "failure"}, FirstDeliveryAt: new(mins(0)),
				LastDeliveryAt: &proved, Unresolved: true, UnresolvedAt: &proved})
			w.readRun(id, read, failed)
		}},
		{"a run without its body", []int{5, 9}, false, func(sha string, id int64) {
			w.run(runRow{ID: id, HeadSHA: sha, BodyOmitted: true, FirstDeliveryAt: &proved, LastDeliveryAt: &proved})
			w.readRun(id, read, failed)
		}},
		{"a suite without its body", []int{5}, false, func(sha string, id int64) {
			w.suite(suiteSeed{id: id, sha: sha, status: "in_progress", updatedAt: proved, firstStored: proved, lastDeliv: &proved, bodyOmitted: true,
				readAt: &read, readStatus: &failed})
		}},
		{"a status without its body", []int{5}, false, func(sha string, id int64) {
			w.statusMarker(sha, "ci/marked", proved)
			w.readStatus(sha, "ci/marked", read, failed)
		}},
		{"a completed job without its check run", []int{6}, false, func(sha string, id int64) {
			w.job(id, id, 1, sha, "completed", proved)
			readUnheld(contracts.GithubCheckRun, sha, id, 0)
		}},
		{"an attempt missing below the newest", []int{7}, false, func(sha string, id int64) {
			w.attempt(attempt(sha, id, 1, "completed"))
			w.attempt(attempt(sha, id, 3, "completed"))
			readUnheld(contracts.GithubWorkflowRun, sha, id, 2)
		}},
		{"a suite without its workflow run", []int{8}, false, func(sha string, id int64) {
			w.run(runRow{ID: id, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: id, Status: "completed", Conclusion: "success",
				HTMLURL: fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", testRepo, id, id)}, FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0))})
			w.doneSuite(id, sha, 1, 1, proved)
			readUnheld(contracts.GithubWorkflowRun, sha, id, 0)
		}},
		{"an open run at a quiet head", []int{9}, false, func(sha string, id int64) {
			w.openRun(id, 0, sha, 5, proved)
			w.readRun(id, read, failed)
		}},
		{"an open workflow run at a quiet head", []int{9}, false, func(sha string, id int64) {
			w.attempt(readAttempt(attempt(sha, id, 1, "in_progress")))
		}},
		{"a suite that a run names at a quiet head", []int{9}, false, func(sha string, id int64) {
			w.doneRun(id, id, sha, testApp, proved)
			readUnheld(contracts.GithubCheckSuite, sha, id, 0)
		}},
		{"an attempt open after its suite completed by it, at the head of no pull request", []int{10}, true, func(sha string, id int64) {
			w.attempt(readAttempt(attempt(sha, id, 1, "in_progress")))
			w.doneSuite(id, sha, 0, 1, proved)
		}},
		{"a status from before a gap of the lane", []int{12}, false, func(sha string, id int64) {
			statusAt(t, w.pool, sha, "ci/before", id, proved, seq.take())
			w.exec(`update ci_commit_statuses set newer_at = $2, status_read_at = null, read_at = $3, read_status = 502 where head_sha = $1`, sha, proved, read)
		}},
		{"a whole head that GitHub was read for", nil, false, func(sha string, id int64) {
			w.attempt(readAttempt(attempt(sha, id, 1, "completed")))
			w.doneRun(id, id, sha, testApp, mins(0))
			w.doneSuite(id, sha, 1, 1, proved)
			w.readRun(id, read, 200)
			w.exec(`update ci_check_suites set read_at = $2, read_status = 200 where check_suite_id = $1`, id, read)
		}},
	}
	insertLaneGap(t, w.pool, mins(30))
	refs := make([]HeadRef, len(rows))
	var seeded []int
	for i, row := range rows {
		refs[i] = HeadRef{testRepo, headSHA(900 + i)}
		if !row.noPullRequest {
			w.openHead(testRepo, 900+i, refs[i].SHA)
		}
		row.seed(refs[i].SHA, int64(9000+i))
		seeded = append(seeded, row.needs...)
	}
	heads, err := ReadHeads(t.Context(), w.pool, refs)
	if err != nil {
		t.Fatal(err)
	}
	ints := func(sql string, args ...any) []int {
		t.Helper()
		rows, err := w.pool.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for i, row := range rows {
		if needs := ints(`select distinct need from ci_repair_needs where head_sha = $1 and gave_up_at <= now() order by 1`, refs[i].SHA); !slices.Equal(needs, row.needs) {
			t.Errorf("%s: a repair of the needs %v gave up, want %v", row.name, needs, row.needs)
		}
		want := ints(`select count(distinct (kind, object_id, object_name, suite_id)) from ci_repair_needs where head_sha = $1 and gave_up_at <= now()`, refs[i].SHA)[0]
		var gaps []Gap
		for _, gap := range heads[i].Missing {
			if gap.Reason == GapRepairGaveUp {
				gaps = append(gaps, gap)
			}
		}
		if len(gaps) != want {
			t.Errorf("%s: the read finds the given-up repairs %+v, want the view's %d", row.name, gaps, want)
		}
	}
	slices.Sort(seeded)
	ofTheView := ints(`select distinct found[1]::integer from regexp_matches(pg_get_viewdef('ci_repair_needs'::regclass), '\mneed(\d+)\M', 'g') found order by 1`)
	if seeded = slices.Compact(seeded); !slices.Equal(seeded, ofTheView) {
		t.Errorf("the rows hold the needs %v, want the view's %v", seeded, ofTheView)
	}
}

// A head that owes nothing costs a read about as many blocks as its rows take, also after GitHub was read for each of them: neither
// ci_repair_needs nor the store's functions of a suite run for it.
func TestAReadOfWholeHeadsCostsNoMoreThanTheirRows(t *testing.T) {
	t.Parallel()
	const heads, mostBlocks = 50, 150
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	w := &world{t: t, pool: database.Pool}
	refs := make([]HeadRef, heads)
	for i := range refs {
		refs[i] = HeadRef{testRepo, headSHA(2000 + i)}
		w.openHead(testRepo, 2000+i, refs[i].SHA)
	}
	const seeds = ` from pull_request_heads head cross join generate_series(1, 4) suite`
	w.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, latest_check_runs_count,
		lists_pull_request, updated_at, completed_attempt, created_at, first_stored_at, last_delivery_at, last_message_at, read_at, read_status, ok_read_at,
		stream_seq, stream_epoch, delivery)
		select number * 100 + suite, $1, repo, head_sha, $2, 'app', 'completed', 'success', 6, true, $3, 1, $3, $3, $3, $3, $3, 200, $3, 1, $4, 'suite'`+seeds,
		testRepoID, testApp, mins(5), testEpoch)
	w.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, on_default_branch, status, conclusion,
		run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, read_at, read_status, ok_read_at, stream_seq, stream_epoch, delivery)
		select number * 100 + suite, 1, number * 100 + suite, repo, head_sha, '.github/workflows/ci.yaml', 'pull_request', false, 'completed', 'success',
		$1, $1, $1, $1, $1, $1, 200, $1, 1, $2, 'attempt'`+seeds, mins(5), testEpoch)
	w.exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion, html_url,
		started_at, completed_at, first_stored_at, last_delivery_at, last_message_at, read_at, read_status, stream_seq, stream_epoch, delivery)
		select (number * 100 + suite) * 10 + job, $1, repo, head_sha, 'job ' || suite || '/' || job, $2, 'app', number * 100 + suite, 'completed', 'success',
		'https://github.com/' || repo, $3, $3, $3, $3, $3, $3, 200, 1, $4, 'run'`+seeds+` cross join generate_series(1, 6) job`,
		testRepoID, testApp, mins(5), testEpoch)
	w.exec(`insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, first_stored_at, last_delivery_at, last_message_at,
		stream_seq, stream_epoch, delivery)
		select (number * 100 + suite) * 10 + job, repo, head_sha, number * 100 + suite, 1, 'completed', 'success', $1, $1, $1, 1, $2, 'job'`+
		seeds+` cross join generate_series(1, 6) job`, mins(5), testEpoch)
	w.otherHeads(400)
	w.exec(`analyze ci_check_runs, ci_check_suites, ci_workflow_runs, ci_workflow_jobs, ci_commit_statuses, pull_request_heads, pull_request_former_heads`)
	recorder := &storetest.StatementArgsRecorder{}
	answers, err := ReadHeads(t.Context(), storetest.TracedStore(t, database, recorder).Pool, refs)
	if err != nil {
		t.Fatal(err)
	}
	for i, head := range answers {
		if len(head.Runs) != 24 || len(head.Suites) != 4 || slices.ContainsFunc(head.Missing, func(gap Gap) bool {
			return !slices.Contains([]string{GapBeforeActivation, GapHeadBeforeActivation}, gap.Reason)
		}) {
			t.Fatalf("head %d reads %d runs of %d suites with the gaps %+v, want a whole head of 24 in 4", i, len(head.Runs), len(head.Suites), head.Missing)
		}
	}
	blocks, outlines := 0.0, []string(nil)
	for _, statement := range recorder.Matching("select") {
		plan := json.RawMessage(explaintest.ExplainBuffered(t, t.Context(), w.pool, explaintest.Statement{SQL: statement.SQL, Args: statement.Args}, "force_custom_plan", "json"))
		top := explaintest.Nodes(t, plan)[0]
		touched := top.SharedHitBlocks + top.SharedReadBlocks
		blocks += touched
		outlines = append(outlines, fmt.Sprintf("%.0f blocks: %s\n%s", touched, strings.Join(strings.Fields(statement.SQL), " "), explaintest.Outline(t, plan)))
	}
	t.Logf("the read of %d whole heads touches %.0f blocks", heads, blocks)
	if blocks == 0 || blocks > heads*mostBlocks {
		t.Errorf("the read of %d whole heads touches %.0f blocks, want at most %d a head:\n%s", heads, blocks, mostBlocks, strings.Join(outlines, "\n"))
	}
}

func (w *world) otherHeads(count int) {
	w.t.Helper()
	const heads = ` from (select n, 'octo-org/other-' || n % 20 as repo, 1000 + n % 20 as repository_id,
		lpad(to_hex(184549376 + n), 40, '0') as head_sha from generate_series(1, $1::integer) n) head`
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state) select repo, n, head_sha, 'open'`+heads, count)
	w.exec(`insert into pull_request_former_heads (repo, number, head_sha) select repo, n, lpad(to_hex(201326592 + n), 40, '0')`+heads, count)
	w.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
		latest_check_runs_count, lists_pull_request, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select 1000000 + n * 10, repository_id, repo, head_sha, $2, 'app', 'completed', 'success', 3, true, $3, $3, $3, $3, n, $4, 'suite'`+heads,
		count, testApp, mins(5), testEpoch)
	w.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, on_default_branch, status,
		conclusion, run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select 1000000 + n * 10, 1, 1000000 + n * 10, repo, head_sha, '.github/workflows/ci.yaml', 'pull_request', false, 'completed',
		'success', $2, $2, $2, $2, $2, n, $3, 'attempt'`+heads, count, mins(5), testEpoch)
	w.exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
		conclusion, html_url, started_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		select 1000000 + n * 10 + job, repository_id, repo, head_sha, 'job ' || job, $2, 'app', 1000000 + n * 10, 'in_progress',
		'', 'https://github.com/' || repo, $3, $3, $3, $3, $3, n, $4, 'delivery'`+heads+` cross join generate_series(1, 2) job`,
		count, testApp, mins(1), testEpoch)
}

func planCount(v any) float64 {
	f, _ := v.(float64)
	return f
}

func nodeText(node map[string]any) string {
	own := map[string]any{}
	for k, v := range node {
		if k != "Plans" {
			own[k] = v
		}
	}
	text, _ := json.MarshalIndent(own, "", "  ")
	return fmt.Sprint(string(text))
}
