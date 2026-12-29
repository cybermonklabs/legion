package cievents

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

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
	if err := tx.QueryRow(t.Context(), `explain (analyze, format json) `+headGaveUp, testRepo, a).Scan(&raw); err != nil {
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
