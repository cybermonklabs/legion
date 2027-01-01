//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestPagesScratch(t *testing.T) {
	rig := newGoingRoutesRig(t, nil)
	pool := rig.Database.Pool
	exec := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), statement, arguments...); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	exec(`create extension if not exists pg_stat_statements`)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TIM", "Pages", "A scratch issue.")
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, rig.Handler, owner, "bulk.md", "# Pages\n\nOne.\n").Artifact.ID
	turn := 0
	post := func(target string, body map[string]any) {
		turn++
		apitest.WantStatus(t, target, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, body, "alice"), http.StatusCreated)
	}
	quoted, mark := "", 0
	quote := func() {
		if mark%60 == 0 {
			var content strings.Builder
			content.WriteString("# Pages\n\n")
			for paragraph := range 60 {
				fmt.Fprintf(&content, "Paragraph %d holds the mark word%dq.\n\n", paragraph, paragraph)
			}
			quoted = apitest.UploadDocument(t, rig.Handler, owner, fmt.Sprintf("quoted-%d.md", turn), content.String()).Artifact.ID
		}
	}
	operations := []struct {
		name   string
		before func()
		run    func()
	}{
		{"a new comment on an issue", func() {}, func() {
			post(owner+"/comments", map[string]any{"body": fmt.Sprintf("Comment %d.", turn)})
		}},
		{"a new comment that quotes a document", quote, func() {
			mark++
			post(owner+"/comments", map[string]any{"body": "A mark.", "anchor": map[string]any{"artifact": quoted, "quote": fmt.Sprintf("word%dq", (mark-1)%60)}})
		}},
		{"a new question on an issue", func() {}, func() {
			post("/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": fmt.Sprintf("Is this question %d?", turn)})
		}},
	}
	rows, err := pool.Query(t.Context(), `select t.tgrelid::regclass::text, t.tgname::text, pg_get_triggerdef(t.oid) from pg_trigger t
		where t.tgname like 'item\_guard\_%' and t.tgname <> 'item_guard_truncate' and t.tgrelid = any (array['comments', 'asks', 'graph_nodes', 'graph_tuples', 'artifacts']::regclass[])`)
	if err != nil {
		t.Fatal(err)
	}
	type trigger struct{ Table, Name, Definition string }
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trigger])
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("PAGES triggers: %d\n", len(triggers))
	present := true
	with := func(want bool) {
		if present != want {
			present = want
			for _, trigger := range triggers {
				if want {
					exec(trigger.Definition)
				} else {
					exec("drop trigger " + trigger.Name + " on " + trigger.Table)
				}
			}
		}
		exec(`analyze graph_nodes, graph_tuples, comments, asks, artifacts`)
	}
	type use struct {
		Text         string
		Calls, Pages float64
	}
	counted := func() map[string]use {
		rows, err := pool.Query(t.Context(), `select queryid::text, max(query), sum(calls)::float8, sum(shared_blks_hit + shared_blks_read)::float8
			from pg_stat_statements where toplevel and queryid is not null and dbid = (select oid from pg_database where datname = current_database())
			and query not like '%pg_stat_%' group by 1`)
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]use{}
		var id string
		var one use
		if _, err := pgx.ForEachRow(rows, []any{&id, &one.Text, &one.Calls, &one.Pages}, func() error { all[id] = one; return nil }); err != nil {
			t.Fatal(err)
		}
		return all
	}
	whole := func() (pages float64) {
		time.Sleep(11 * time.Second)
		if err := pool.QueryRow(t.Context(), `select (blks_hit + blks_read)::float8 from pg_stat_database where datname = current_database()`).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	middle := func(values []float64) float64 {
		slices.Sort(values)
		return values[len(values)/2]
	}
	type measured struct {
		database, statements float64
		of                   map[string]use
	}
	const writes = 120
	measure := func(before, run func()) measured {
		for range 20 {
			before()
			run()
		}
		var found measured
		var each []float64
		first := counted()
		was := first
		for range writes {
			before()
			now := counted()
			was = now
			run()
			now = counted()
			pages := 0.0
			for id, use := range now {
				pages += use.Pages - was[id].Pages
			}
			each = append(each, pages)
		}
		found.statements, found.of = middle(each), map[string]use{}
		for id, use := range counted() {
			if calls := use.Calls - first[id].Calls; calls > 0 {
				found.of[id] = struct {
					Text         string
					Calls, Pages float64
				}{use.Text, calls / writes, (use.Pages - first[id].Pages) / writes}
			}
		}
		before()
		start := whole()
		for range 50 {
			run()
		}
		found.database = (whole() - start) / 50
		return found
	}
	size := func(name string) {
		for _, operation := range operations {
			mark = 0
			if mark%60 == 0 {
				operation.before()
			}
			at := map[bool][]measured{}
			for _, guarded := range []bool{false, true, true, false} {
				if guarded && len(triggers) == 0 {
					continue
				}
				with(guarded)
				if operation.name == "a new comment that quotes a document" {
					mark = 0
				}
				at[guarded] = append(at[guarded], measure(operation.before, operation.run))
			}
			for _, guarded := range []bool{false, true} {
				for _, one := range at[guarded] {
					fmt.Printf("PAGES %s, %s, triggers %v: statements of one write %.0f, whole database for one write %.1f\n", name, operation.name, guarded, one.statements, one.database)
				}
			}
			last := at[len(triggers) > 0]
			for index, one := range last {
				for _, use := range one.of {
					if use.Pages >= 1 {
						fmt.Printf("STMT|%s|%s|%d|%.1f|%.2f|%.240s\n", name, operation.name, index, use.Pages, use.Calls, strings.Join(strings.Fields(use.Text), " "))
					}
				}
			}
			if len(at[true]) == 0 {
				continue
			}
			type change struct {
				text                       string
				calls, callsWas, more, now float64
			}
			var changes []change
			for id, now := range at[true][0].of {
				was := at[false][0].of[id]
				if more := now.Pages - was.Pages; more > 0.5 || more < -0.5 {
					changes = append(changes, change{strings.Join(strings.Fields(now.Text), " "), now.Calls, was.Calls, more, now.Pages})
				}
			}
			slices.SortFunc(changes, func(a, b change) int { return int(1000 * (b.more - a.more)) })
			for _, change := range changes[:min(len(changes), 12)] {
				fmt.Printf("PAGES    %+.1f pages (now %.1f), calls %.2f to %.2f: %.170s\n", change.more, change.now, change.callsWas, change.calls, change.text)
			}
		}
	}
	idle := whole()
	fmt.Printf("PAGES eleven seconds without a write: %.0f pages\n", whole()-idle)
	size("small database")
	with(false)
	exec(`alter table comments disable trigger hand_written_facts`)
	exec(`alter table comments disable trigger hand_written_statement`)
	for part := range 20 {
		exec(`
			with item as materialized (select md5('bulk-' || $1::int || '-' || n)::uuid as id from generate_series(1, 2500) n),
			made as (insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				select 'comment', id::text, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'TIM' from item),
			stated as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'comment', item.id::text, 'owned_by', 'artifact', a.ref_key, now(), '{}', 0 from item, artifacts a where a.id = $2)
			insert into comments (id, artifact_id, author, body, created_at) select id, $2, '{"kind":"user","id":"alice"}', 'b', now() from item`, part, document)
		exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'issue', 'TIN-' || (g % 5000), 'mentions', 'issue', 'TIM-' || g || '-' || $1::int, now(), '{}', 0 from generate_series(1, 50000) g`, part)
	}
	exec(`alter table comments enable trigger hand_written_facts`)
	exec(`alter table comments enable trigger hand_written_statement`)
	exec(`vacuum analyze graph_nodes`)
	exec(`vacuum analyze graph_tuples`)
	exec(`vacuum analyze comments`)
	var nodes, tuples, comments int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes), (select count(*) from graph_tuples), (select count(*) from comments)`).Scan(&nodes, &tuples, &comments); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("PAGES the larger database holds %d nodes, %d facts, %d comments\n", nodes, tuples, comments)
	size("larger database")
}
