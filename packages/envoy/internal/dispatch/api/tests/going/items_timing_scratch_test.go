//go:build testhooks

package going_test

import (
	"fmt"
	"math/bits"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func median(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

func halvesDiffer(runs []float64) float64 {
	largest := 0.0
	for mask := range 1 << len(runs) {
		if bits.OnesCount(uint(mask)) != len(runs)/2 {
			continue
		}
		var one, other []float64
		for index, run := range runs {
			if mask&(1<<index) != 0 {
				one = append(one, run)
			} else {
				other = append(other, run)
			}
		}
		largest = max(largest, median(one)-median(other))
	}
	return largest
}

func TestTimingScratchTriggers(t *testing.T) {
	rig := newGoingRoutesRig(t, nil)
	pool := rig.Database.Pool
	facts.DropHandWrittenRows(t, pool)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TIM", "Times", "A scratch issue.")
	owner := "/api/v1/issues/" + issue.Key
	other := apitest.CreateInteractionIssue(t, rig.Handler, "TIN", "Other times", "The issue that the new facts are about.")
	text := func(paragraphs, turn int) string {
		var content strings.Builder
		content.WriteString("# Times\n\n")
		for paragraph := range paragraphs {
			fmt.Fprintf(&content, "Paragraph %d holds the mark word%dq and it is saved in turn %d.\n\n", paragraph, paragraph, turn)
		}
		return content.String()
	}
	turn := 0
	save := func(name string, paragraphs int) float64 {
		turn++
		body := map[string]any{"name": name, "content": text(paragraphs, turn), "precondition": apitest.UploadBaseNamed(t, rig.Handler, owner+"/artifacts", name)}
		start := time.Now()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, owner+"/artifacts", body, "alice")
		took := time.Since(start)
		if response.Code != http.StatusCreated {
			t.Fatalf("save %s: %d %s", name, response.Code, response.Body)
		}
		return float64(took.Microseconds()) / 1000
	}
	documents := 0
	fresh := func(paragraphs, marks int) string {
		documents++
		name := fmt.Sprintf("times-%d.md", documents)
		id := apitest.UploadDocument(t, rig.Handler, owner, name, text(paragraphs, 0)).Artifact.ID
		for mark := range marks {
			apitest.WantStatus(t, "mark", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, owner+"/comments", map[string]any{
				"body": "A mark.", "anchor": map[string]any{"artifact": id, "quote": fmt.Sprintf("word%dq", mark)}}, "alice"), http.StatusCreated)
		}
		save(name, paragraphs)
		return name
	}
	unrelated := func() float64 {
		turn++
		start := time.Now()
		if _, err := pool.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'issue', $1, 'mentions', 'issue', 'TIM-' || g || '-' || $2::int, now(), '{}', 0 from generate_series(1, 1000) g`, other.Key, turn); err != nil {
			t.Fatal(err)
		}
		return float64(time.Since(start).Microseconds()) / 1000
	}
	const posts = 20
	post := func(target string, body func(int) map[string]any, count int) float64 {
		start := time.Now()
		for index := range count {
			turn++
			apitest.WantStatus(t, target, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, body(index), "alice"), http.StatusCreated)
		}
		return float64(time.Since(start).Microseconds()) / 1000 / float64(count)
	}
	document := apitest.UploadDocument(t, rig.Handler, owner, "bulk.md", text(3, 0)).Artifact.ID
	bulk := func() float64 {
		turn++
		start := time.Now()
		if _, err := pool.Exec(t.Context(), `
			with item as materialized (select md5('bulk-' || $1::int || '-' || n)::uuid as id from generate_series(1, 3500) n),
			made as (insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				select 'comment', id::text, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'TIM' from item),
			stated as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'comment', item.id::text, 'owned_by', 'artifact', a.ref_key, now(), '{}', 0 from item, artifacts a where a.id = $2)
			insert into comments (id, artifact_id, author, body, created_at, node_kind, node_address) select id, $2, '{"kind":"user","id":"alice"}', 'b', now(), 'comment', id::text from item`, turn, document); err != nil {
			t.Fatal(err)
		}
		return float64(time.Since(start).Microseconds()) / 1000
	}
	operations := []struct {
		name string
		run  func() func() float64
	}{
		{"a new comment on an issue", func() func() float64 {
			return func() float64 {
				return post(owner+"/comments", func(int) map[string]any { return map[string]any{"body": fmt.Sprintf("Comment %d.", turn)} }, posts)
			}
		}},
		{"a new comment that quotes a document", func() func() float64 {
			name, next := fmt.Sprintf("quoted-%d.md", turn), 0
			id := apitest.UploadDocument(t, rig.Handler, owner, name, text(60, 0)).Artifact.ID
			return func() float64 {
				return post(owner+"/comments", func(int) map[string]any {
					next++
					return map[string]any{"body": "A mark.", "anchor": map[string]any{"artifact": id, "quote": fmt.Sprintf("word%dq", next)}}
				}, 5)
			}
		}},
		{"a new question on an issue", func() func() float64 {
			return func() float64 {
				return post("/api/v2/issues/"+issue.Key+"/asks", func(int) map[string]any { return map[string]any{"question": fmt.Sprintf("Is this question %d?", turn)} }, posts)
			}
		}},
		{"3,500 comments in one statement", func() func() float64 { return bulk }},
		{"the save of a document with 500 marks", func() func() float64 {
			name := fresh(500, 500)
			return func() float64 { return save(name, 500) }
		}},
		{"the save of a document with 1,000 blocks and no mark", func() func() float64 {
			name := fresh(1000, 0)
			return func() float64 { return save(name, 1000) }
		}},
		{"1,000 new facts about other items", func() func() float64 { return unrelated }},
	}
	rows, err := pool.Query(t.Context(), `select t.tgrelid::regclass::text, t.tgname::text, pg_get_triggerdef(t.oid) from pg_trigger t
		where t.tgname like 'item\_guard\_%' and t.tgname <> 'item_guard_truncate' and t.tgrelid = any (array['comments', 'asks', 'graph_nodes', 'graph_tuples', 'artifacts']::regclass[])`)
	if err != nil {
		t.Fatal(err)
	}
	type trigger struct{ Table, Name, Definition string }
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trigger])
	if err != nil || len(triggers) != 11 {
		t.Fatalf("the guard's triggers are %v, %v; want 11", triggers, err)
	}
	present := true
	with := func(want bool) {
		if present == want {
			return
		}
		present = want
		for _, trigger := range triggers {
			statement := trigger.Definition
			if !want {
				statement = "drop trigger " + trigger.Name + " on " + trigger.Table
			}
			if _, err := pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(t.Context(), `analyze graph_nodes, graph_tuples, comments, asks, artifacts`); err != nil {
			t.Fatal(err)
		}
	}
	each := 9
	run := func(prepare func() func() float64) float64 {
		operation := prepare()
		var took []float64
		for range each {
			took = append(took, operation())
		}
		return median(took)
	}
	for _, operation := range operations {
		each = 9
		if operation.name == "3,500 comments in one statement" {
			each = 1
		}
		with(false)
		run(operation.run)
		var same, without, guarded, pairs []float64
		for range 10 {
			same = append(same, run(operation.run))
		}
		for range 10 {
			with(false)
			first := run(operation.run)
			with(true)
			second, third := run(operation.run), run(operation.run)
			with(false)
			fourth := run(operation.run)
			without = append(without, first, fourth)
			guarded = append(guarded, second, third)
			pairs = append(pairs, (second+third-first-fourth)/2)
		}
		slices.Sort(pairs)
		fmt.Printf("TIMING %s: the same build 10 times %.2f ms, varies by %.2f; without %.2f ms, with the triggers %.2f ms, difference %+.2f; difference of each group of four: median %+.2f, all %+.2f\nTIMING   runs: same %.2f | without %.2f | with %.2f\n",
			operation.name, median(same), halvesDiffer(same), median(without), median(guarded), median(guarded)-median(without),
			median(pairs), pairs, same, without, guarded)
	}
}
