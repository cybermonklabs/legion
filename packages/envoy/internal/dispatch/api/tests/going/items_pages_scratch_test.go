//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestPagesScratch(t *testing.T) {
	rig := newGoingRoutesRig(t, nil)
	pool := rig.Database.Pool
	facts.DropHandWrittenRows(t, pool)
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
	dsn := pool.Config().ConnString()
	tool := func(name string, arguments ...string) string {
		t.Helper()
		out, err := osexec.CommandContext(t.Context(), os.Getenv("KEPT_BIN")+"/"+name, arguments...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %.600s", name, err, out)
		}
		return string(out)
	}
	restore := func(set string) {
		t.Helper()
		failed := map[string]int{}
		for line := range strings.SplitSeq(tool("psql", "-X", "-q", "-o", "/dev/null", "-d", dsn, "-f", set), "\n") {
			if _, text, found := strings.Cut(line, "ERROR:"); found {
				failed[text]++
			}
		}
		for text, times := range failed {
			fmt.Printf("KEPT restore of %s: %d times %.200s\n", filepath.Base(set), times, text)
		}
		tool("psql", "-X", "-q", "-o", "/dev/null", "-d", dsn, "-c", "select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()")
		time.Sleep(3 * time.Second)
	}
	queue := func(when string) {
		t.Helper()
		time.Sleep(2 * time.Second)
		var waiting, size, keys int
		var counted string
		if err := pool.QueryRow(t.Context(), `select (select count(*) from search_items_queue), pg_table_size('search_items_queue') / 8192, pg_indexes_size('search_items_queue') / 8192,
			(select format('ins %s upd %s del %s live %s dead %s autovacuums %s', n_tup_ins, n_tup_upd, n_tup_del, n_live_tup, n_dead_tup, autovacuum_count) from pg_stat_user_tables where relname = 'search_items_queue' and schemaname = 'public')`).Scan(&waiting, &size, &keys, &counted); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("KEPT queue %s: %d rows wait, %d pages, %d index pages, %s\n", when, waiting, size, keys, counted)
	}
	with(false)
	queue("before the bulk")
	for part := range 20 {
		exec(`
			with item as materialized (select md5('bulk-' || $1::int || '-' || n)::uuid as id from generate_series(1, 2500) n),
			made as (insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				select 'comment', id::text, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'TIM' from item),
			stated as (insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'comment', item.id::text, 'owned_by', 'artifact', a.ref_key, now(), '{}', 0 from item, artifacts a where a.id = $2)
			insert into comments (id, artifact_id, author, body, created_at, node_kind, node_address) select id, $2, '{"kind":"user","id":"alice"}', 'b', now(), 'comment', id::text from item`, part, document)
		exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'issue', 'TIN-' || (g % 5000), 'mentions', 'issue', 'TIM-' || g || '-' || $1::int, now(), '{}', 0 from generate_series(1, 50000) g`, part)
	}
	exec(`vacuum analyze graph_nodes`)
	exec(`vacuum analyze graph_tuples`)
	exec(`vacuum analyze comments`)
	var nodes, tuples, comments int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes), (select count(*) from graph_tuples), (select count(*) from comments)`).Scan(&nodes, &tuples, &comments); err != nil {
		t.Fatal(err)
	}
	queue("after the bulk")
	fmt.Printf("PAGES the larger database holds %d nodes, %d facts, %d comments\n", nodes, tuples, comments)
	with(true)
	for _, operation := range operations {
		mark = 0
		for range 20 {
			operation.before()
			operation.run()
		}
	}
	tables, err := pool.Query(t.Context(), `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind = 'r' and n.nspname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		exec("alter table " + name + " set (autovacuum_enabled = false)")
	}
	queue("after the first writes")
	directory := os.Getenv("KEPT_SETS")
	if keep := os.Getenv("KEPT_KEEP"); keep != "" {
		for round := range 3 {
			exec("analyze")
			tool("pg_dump", "--statistics-only", "-d", dsn, "-f", fmt.Sprintf("%s/%s-%d.sql", directory, keep, round+1))
		}
	}
	if os.Getenv("KEPT_MEASURE") == "" {
		return
	}
	sets, err := filepath.Glob(directory + "/*.sql")
	if err != nil || len(sets) == 0 {
		t.Fatalf("no kept set: %v", err)
	}
	for _, set := range sets {
		name := strings.TrimSuffix(filepath.Base(set), ".sql")
		for _, operation := range operations {
			mark = 0
			queue("before the vacuum for " + operation.name)
			exec(`vacuum search_items_queue`)
			queue("after the vacuum for " + operation.name)
			restore(set)
			var began time.Time
			if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&began); err != nil {
				t.Fatal(err)
			}
			queue("before 190 writes of " + operation.name)
			one := measure(operation.before, operation.run)
			queue("after 190 writes of " + operation.name)
			var late int
			if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_all_tables where schemaname = 'public' and greatest(last_analyze, last_autoanalyze, last_vacuum, last_autovacuum) > $1`, began).Scan(&late); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("KEPT set %s, %s: statements of one write %.0f, whole database for one write %.1f, tables analyzed meanwhile %d\n", name, operation.name, one.statements, one.database, late)
			for _, use := range one.of {
				if use.Pages > 0.2 {
					fmt.Printf("STATEMENT|%s|%s|true|%.2f|%.2f|%.260s\n", name, operation.name, use.Calls, use.Pages, strings.Join(strings.Fields(use.Text), " "))
				}
			}
		}
	}
}
