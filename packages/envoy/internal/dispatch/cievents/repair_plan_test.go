package cievents

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The read of one head's give-ups (headGaveUp, which Read runs) reads only that head's rows of the
// record and of the pull request tables: no scan of ci_check_runs, ci_check_suites,
// ci_workflow_runs, ci_workflow_jobs, pull_request_heads or pull_request_former_heads returns or
// filters out more rows a loop than the head holds in that table, and none has an index condition
// that names no value of its index's first key, with sequential and bitmap scans and merge joins
// off. Such a condition walks every entry of the index and tests each, and no row count shows the
// entries it passes over. Head A, an open pull request's head, holds 2 runs, 1 suite, 1 workflow
// run and no workflow job, each with the highest id of its table, so a walk of an index from its
// first entry reads the other heads' rows before A's; head B, also open, 40 runs, a completed
// workflow job for each, 4 suites, 4 completed workflow runs and a second attempt of each not
// completed, and its pull request 3 former heads; head C, a merge-group head, 4 merge_group
// workflow runs. Postgres moves the head filter into a DISTINCT ON subquery only where its keys
// name the head, and never into a set operation that holds EXCEPT, so a key without the head reads
// B's rows, and quiet_heads' former-head exclusion as an EXCEPT reads every open head, every
// merge-group run and every former head.
// Mutants: need 7's newest attempt keyed by run alone (a scan of ci_workflow_runs reads B's;
// fails); quiet_heads' exclusion as an EXCEPT (a scan of pull_request_heads reads B's; fails); no
// pull_request_former_heads_repo_head (a scan of pull_request_former_heads walks its primary key,
// (repo, number, head_sha), by head_sha; fails). Control: merge joins left on, need 2's join of
// the suites a run names walks ci_check_suites' primary key from its first entry to A's suite,
// 9 rows (fails).
func TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b, c := headSHA(101), headSHA(102), headSHA(103)
	w.openHead(testRepo, 101, a)
	w.openHead(testRepo, 102, b)
	for former := range 3 {
		w.formerHead(testRepo, 102, headSHA(110+former))
	}
	held := map[string]map[string]int{a: {"pull_request_heads": 1, "pull_request_former_heads": 0, "ci_workflow_jobs": 0}, b: {}, c: {}}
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
	seed(a, 1, 2, 40_000, "pull_request")
	seed(b, 4, 10, 20_000, "pull_request")
	seed(c, 4, 1, 30_000, "merge_group")
	for s := range 4 {
		suite := int64(20_000 + s*100)
		w.attempt(attemptSeed{run: suite + 50, attempt: 2, suite: suite, sha: b, status: "in_progress",
			startedAt: new(mins(6)), updatedAt: mins(6), firstStored: mins(6), lastDeliv: new(mins(6))})
		for r := range 10 {
			w.job(suite+1+int64(r), suite+50, 1, b, "completed", mins(2))
		}
	}
	w.exec(`analyze ci_check_runs, ci_check_suites, ci_workflow_runs, ci_workflow_jobs, pull_request_heads, pull_request_former_heads`)
	// Sequential and bitmap scans and merge joins off: the plan is the one the statement's own
	// predicates admit, not one that tables of a few rows make cheaper. A merge join walks its inner
	// index from the first entry and stops past the outer's last key, a walk the size of the table
	// at production's volume that costs a few rows here.
	tx, err := w.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "enable_mergejoin"} {
		if _, err := tx.Exec(t.Context(), `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	var plan []map[string]any
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (analyze, format json) `+headGaveUp, testRepo, a).Scan(&raw); err != nil {
		t.Fatalf("explain the read of one head's give-ups: %v", err)
	}
	if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	// firstKey is the first key of each index of the watched tables, as an index condition writes
	// it: a column name, or an expression such as lower(repo).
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
				// Postgres writes each term of an index condition as "(key op value)", the index's
				// key on the left.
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

// planCount is a plan member read as a float, 0 where it is absent.
func planCount(v any) float64 {
	f, _ := v.(float64)
	return f
}

// nodeText is a plan node's own members, without its children, for a failure message.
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
