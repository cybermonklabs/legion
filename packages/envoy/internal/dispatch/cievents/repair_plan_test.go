package cievents

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The read of one head's give-ups (headGaveUp, which Read runs) reads only that head's rows of the
// record: no scan of ci_check_runs, ci_check_suites or ci_workflow_runs returns or filters out more
// rows a loop than the head holds in that table, with sequential and bitmap scans off. Head A holds
// 2 runs, 1 suite and 1 workflow run; head B, also open, 40 runs, 4 suites and 4 workflow runs.
// Postgres moves the head filter into a DISTINCT ON subquery only where its keys name the head, so
// a key without it reads B's rows too.
// Mutant: need 7's newest attempt keyed by run alone (a scan of ci_workflow_runs reads B's; fails).
func TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b := headSHA(101), headSHA(102)
	w.openHead(testRepo, 101, a)
	w.openHead(testRepo, 102, b)
	held := map[string]map[string]int{a: {}, b: {}}
	seed := func(sha string, suites, runsPerSuite int, base int64) {
		for s := range suites {
			suite := base + int64(s)*100
			w.suite(suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: runsPerSuite + 1,
				updatedAt: mins(5), firstStored: mins(5), lastDeliv: new(mins(5))})
			w.attempt(attemptSeed{run: suite + 50, attempt: 1, suite: suite, sha: sha, status: "completed",
				startedAt: new(mins(0)), updatedAt: mins(5), firstStored: mins(5), lastDeliv: new(mins(5))})
			for r := range runsPerSuite {
				w.openRun(suite+1+int64(r), suite, sha, testApp, mins(1))
			}
			held[sha]["ci_check_suites"]++
			held[sha]["ci_workflow_runs"]++
			held[sha]["ci_check_runs"] += runsPerSuite
		}
	}
	seed(a, 1, 2, 10_000)
	seed(b, 4, 10, 20_000)
	w.exec(`analyze ci_check_runs, ci_check_suites, ci_workflow_runs, ci_workflow_jobs, pull_request_heads, pull_request_former_heads`)
	// Sequential and bitmap scans off: the plan is the one the statement's own predicates admit,
	// not one that tables of a few rows make cheaper.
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
	if err := tx.QueryRow(t.Context(), `explain (analyze, format json) `+headGaveUp, testRepo, a).Scan(&raw); err != nil {
		t.Fatalf("explain the read of one head's give-ups: %v", err)
	}
	if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	var walk func(node map[string]any)
	scans := 0
	walk = func(node map[string]any) {
		if relation, ok := node["Relation Name"].(string); ok {
			if most, ok := held[a][relation]; ok {
				scans++
				read := planCount(node["Actual Rows"]) + planCount(node["Rows Removed by Filter"]) + planCount(node["Rows Removed by Index Recheck"])
				if read > float64(most) {
					t.Errorf("a %s of %s reads %.0f rows a loop (%v loops), more than head A's %d:\n%s",
						node["Node Type"], relation, read, node["Actual Loops"], most, nodeText(node))
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(plan[0]["Plan"].(map[string]any))
	if scans == 0 {
		t.Fatal("the plan scans no table of the record; the check saw nothing")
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
