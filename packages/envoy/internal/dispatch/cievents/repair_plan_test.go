package cievents

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// The plan that a connection keeps of the read of one head's give-ups (readGaveUp, which Read runs)
// reads only that head's rows of the record and of the pull request tables: no scan of ci_check_runs, ci_check_suites,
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
	reads := &explaintest.RecordedTx{Tx: tx}
	if err := readGaveUp(t.Context(), reads, askHeads([]HeadRef{{testRepo, a}}), make([]headRecord, 1)); err != nil {
		t.Fatalf("read one head's give-ups: %v", err)
	}
	var plan map[string]any
	if err := json.Unmarshal(explaintest.ExplainKept(t, t.Context(), tx, reads.Holding(t, "ci_repair_needs")), &plan); err != nil {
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
	walk(plan)
	if scans == 0 || conditions == 0 {
		t.Fatalf("the plan holds %d scans of the watched tables and %d index conditions on them; the check saw nothing", scans, conditions)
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
