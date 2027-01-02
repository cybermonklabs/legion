//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const searchResultsItemBefore = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

func writeSearchResultsCorpusBefore(t testing.TB, database *store.Store, embedder *apitest.FakeEmbedder) {
	t.Helper()
	handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: embedder})
	defer stop()
	apitest.CreateTestProject(t, handler, searchResultsProjects[:]...)
	ctx := context.Background()
	items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, searchResultsItems}
	type corpusStep struct {
		what, statement string
		arguments       []any
		rows            int64
	}
	write := func(steps []corpusStep, exec func(statement string, arguments ...any) (int64, error)) error {
		for _, step := range steps {
			written, err := exec(step.statement, step.arguments...)
			if err != nil {
				return fmt.Errorf("write %s: %w", step.what, err)
			}
			if written != step.rows {
				return fmt.Errorf("writing %s wrote %d rows, want %d", step.what, written, step.rows)
			}
		}
		return nil
	}
	rows := func(statement string, arguments ...any) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			written, err = tx.Exec(ctx, statement, arguments...)
			return err
		})
		return written.RowsAffected(), err
	}
	if err := write([]corpusStep{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
			searchResultsItemBefore, items, searchResultsItems},
	}, rows); err != nil {
		t.Fatal(err)
	}
	messages := make(chan error, 1)
	go func() {
		messages <- write([]corpusStep{
			{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
				searchResultsItemBefore, items, searchResultsItems},
		}, rows)
	}()
	err := write([]corpusStep{
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
			searchResultsItemBefore, items, searchResultsItems},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from artifacts a where a.slug like 'ibex-notes-%'
		`, nil, searchResultsItems},
		{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end, item.at` +
			searchResultsItemBefore + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
		{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
			searchResultsItemBefore + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
	}, rows)
	if err := errors.Join(err, <-messages); err != nil {
		t.Fatal(err)
	}
	withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the windows' write: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			t.Fatalf("turn the windows' write's statement_timeout off: %v", err)
		}
		if err := write([]corpusStep{
			{"the per-row copies off", `alter table embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`, nil, 0},
			{"the issues' windows", `
			update embeddings e
			   set embedded_hash = e.content_hash, model = $1, embedded_at = now(),
			       embedding = ` + searchResultsVectorSQL("0", "i.number") + `
			  from issues i
			 where e.kind = 'issue' and e.id = i.key
		`, []any{embedder.Identity()}, searchResultsItems},
			{"the other kinds' windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'A window of ' || w.id, md5(w.id), md5(w.id), $1,
			       ` + searchResultsVectorSQL("w.dimension", "w.n") + `, now(), array['b1']
			from (
			  select item.kind, item.dimension, item.id, (extract(epoch from item.at - $2::timestamptz) / 60)::int as n
			  from (
			    select 'document_block' as kind, 1 as dimension, a.id::text || '#b1' as id, a.created_at as at
			      from artifacts a where a.slug like 'ibex-notes-%'
			    union all select 'comment_block', 2, 'comment/' || c.id || '#b1', c.created_at from comments c
			    union all select 'ask_part', 3, 'ask/' || k.id || '#b1', k.created_at from asks k
			    union all select 'message_block', 4, 'message/' || m.id || '#b1', m.created_at from messages m
			  ) item
			) w
		`, []any{embedder.Identity(), searchResultsBase}, 5 * searchResultsItems},
			{"the per-row copies on", `alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, nil, 0},
		}, func(statement string, arguments ...any) (int64, error) {
			written, err := tx.Exec(ctx, statement, arguments...)
			return written.RowsAffected(), err
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the windows' write: %v", err)
		}
	})
	stop()
	apitest.FillMeaningVectors(t, ctx, database)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatalf("count the windows' copies: %v", err)
	}
	if copies != 6*searchResultsItems {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d: the five kinds' windows and those of the messages' comments", copies, 6*searchResultsItems)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "analyze")
}

var (
	scratchUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	scratchTime = regexp.MustCompile(`20(2[7-9]|3[0-9])-[0-9]{2}-[0-9]{2}[T ][0-9:.]+(\+00(:00)?|Z)?`)
)

var (
	scratchNumber   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	scratchInputs   = regexp.MustCompile(`[0-9]{10}\.[0-9]+|:[0-9]{3,}:`)
	scratchEventID  = []string{"source_event", "event_id", "caused_by", "last_event_id"}
	scratchPutAside = []string{"id", "seq", "xid", "writer", "revision", "written", "slot", "touched", "doc_update_row", "read_ms", "keyword_ms", "meaning_ms", "total_ms", "graph_oid", "graph_filenode", "partition_oid", "partition_filenode"}
)

func scratchAside(table, column, text string, events map[string]string) string {
	switch {
	case table == "public.doc_updates" && column == "update":
		return "<document bytes>"
	case table == "public.search_coverage_issues" && column == "inputs":
		return scratchInputs.ReplaceAllString(scratchInputs.ReplaceAllString(text, ":<number>:"), ":<number>:")
	case !scratchNumber.MatchString(text):
		return text
	case slices.Contains(scratchEventID, column), column == "id" && strings.HasPrefix(table, "public.event_delivery_"):
		if event, held := events[text]; held {
			return "<" + event + ">"
		}
		return "<no event>"
	case slices.Contains(scratchPutAside, column):
		return "<number>"
	}
	return text
}

type scratchBase struct {
	name string
	rows map[string]map[string][]string
	n    map[string]int
}

func scratchRead(t *testing.T, name string, database *store.Store) scratchBase {
	t.Helper()
	ctx := t.Context()
	labels := map[string]string{}
	rows, err := database.Pool.Query(ctx, `select id::text, 'comment of '||coalesce(issue_key, '')||' '||body from comments
		union all select id::text, 'document '||coalesce(issue_key, '')||' '||name from artifacts
		union all select id::text, 'ask '||question from asks
		union all select id::text, 'message '||body from messages`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			t.Fatal(err)
		}
		labels[id] = label
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plain := func(value string) string {
		return scratchTime.ReplaceAllString(scratchUUID.ReplaceAllStringFunc(value, func(id string) string {
			if label, held := labels[id]; held {
				return "<" + label + ">"
			}
			return "<uuid>"
		}), "<now>")
	}
	events := map[string]string{}
	eventRows, err := database.Pool.Query(ctx, `select id::text, (to_jsonb(e) - 'id' - 'caused_by' - 'seq')::text from events e`)
	if err != nil {
		t.Fatal(err)
	}
	for eventRows.Next() {
		var id, event string
		if err := eventRows.Scan(&id, &event); err != nil {
			t.Fatal(err)
		}
		events[id] = fmt.Sprintf("event %x", sha256.Sum256([]byte(plain(event))))[:30]
	}
	eventRows.Close()
	if err := eventRows.Err(); err != nil {
		t.Fatal(err)
	}
	var tables []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(format('%I.%I', n.nspname, c.relname) order by 1)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast') and n.nspname not like 'pg_temp%'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	base := scratchBase{name: name, rows: map[string]map[string][]string{}, n: map[string]int{}}
	for _, table := range tables {
		read, err := database.Pool.Query(ctx, `select e.key, case when length(e.value) > 2000 and left(e.value, 1) = '[' and e.value !~ '[a-z]{3}' then 'hash ' || md5(e.value) else e.value end, x.at from (select row_number() over () as at, to_jsonb(r) as r from `+table+` r) x cross join lateral jsonb_each_text(x.r) e`)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		columns := map[string][]string{}
		whole := map[int64][]string{}
		for read.Next() {
			var column string
			var value *string
			var at int64
			if err := read.Scan(&column, &value, &at); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			text := "null"
			if value != nil {
				text = scratchAside(table, column, plain(*value), events)
			}
			columns[column] = append(columns[column], text)
			whole[at] = append(whole[at], column+"="+text)
		}
		read.Close()
		if err := read.Err(); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		for _, parts := range whole {
			slices.Sort(parts)
			columns["(the whole row)"] = append(columns["(the whole row)"], strings.Join(parts, " | "))
		}
		base.rows[table], base.n[table] = columns, len(whole)
	}
	return base
}

func scratchDiffer(a, b scratchBase) map[string]string {
	out := map[string]string{}
	tables := maps.Clone(a.n)
	maps.Copy(tables, b.n)
	for table := range tables {
		if a.n[table] != b.n[table] {
			out[table+" ROWS"] = fmt.Sprintf("%s has %d rows, %s has %d", a.name, a.n[table], b.name, b.n[table])
		}
		columns := map[string]bool{}
		for column := range a.rows[table] {
			columns[column] = true
		}
		for column := range b.rows[table] {
			columns[column] = true
		}
		for column := range columns {
			x, y := slices.Sorted(slices.Values(a.rows[table][column])), slices.Sorted(slices.Values(b.rows[table][column]))
			if slices.Equal(x, y) {
				continue
			}
			at := 0
			for at < len(x) && at < len(y) && x[at] == y[at] {
				at++
			}
			one := func(v []string) string {
				if at < len(v) {
					return v[at][:min(len(v[at]), 120)]
				}
				return "(none)"
			}
			out[table+" "+column] = fmt.Sprintf("%q against %q", one(x), one(y))
		}
	}
	return out
}

func compareOracleBases(t *testing.T) bool {
	write := func(name string, fill func(t testing.TB, database *store.Store, embedder *apitest.FakeEmbedder), then func(database *store.Store)) scratchBase {
		database := storetest.Open(t)
		fill(t, database, searchResultsEmbedder())
		var bytes int64
		if err := database.Pool.QueryRow(t.Context(), `select pg_database_size(current_database())`).Scan(&bytes); err != nil {
			t.Errorf("read the size of the database: %v", err)
		}
		fmt.Fprintf(os.Stderr, "COMPARE total size of %s: %.1f MiB\n", name, float64(bytes)/(1<<20))
		read := scratchRead(t, name, database)
		if then != nil {
			then(database)
		}
		return read
	}
	var beforeA, beforeB, afterA, wrong scratchBase
	var sides sync.WaitGroup
	sides.Go(func() { beforeA = write("before, first", writeSearchResultsCorpusBefore, nil) })
	sides.Go(func() { beforeB = write("before, second", writeSearchResultsCorpusBefore, nil) })
	sides.Go(func() {
		afterA = write("after", writeSearchResultsCorpus, func(database *store.Store) {
			if _, err := database.Pool.Exec(t.Context(), `update search_items set name = 'changed' where (kind, id) = (select kind, id from search_items where kind = 'comment' order by id limit 1)`); err != nil {
				t.Errorf("change one value of one row: %v", err)
			}
			wrong = scratchRead(t, "after, with one value of one row changed", database)
		})
	})
	sides.Wait()
	if t.Failed() {
		t.FailNow()
	}
	tables, rows := 0, 0
	for table, n := range afterA.n {
		if n > 0 {
			tables++
			rows += n
			fmt.Fprintf(os.Stderr, "COMPARE rows %s %d %d %d\n", table, beforeA.n[table], beforeB.n[table], n)
		}
	}
	fmt.Fprintf(os.Stderr, "COMPARE total %d tables with rows, %d rows, of %d tables\n", tables, rows, len(afterA.n))
	same := scratchDiffer(beforeA, beforeB)
	changed := scratchDiffer(beforeA, afterA)
	for _, key := range slices.Sorted(maps.Keys(same)) {
		fmt.Fprintf(os.Stderr, "COMPARE before-before %s: %s\n", key, same[key])
	}
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		word := "before-after"
		if _, held := same[key]; !held {
			word = "ONLY-AFTER"
		}
		fmt.Fprintf(os.Stderr, "COMPARE %s %s: %s\n", word, key, changed[key])
	}
	for key, what := range scratchDiffer(afterA, wrong) {
		fmt.Fprintf(os.Stderr, "COMPARE control, one value of one row changed: %s: %s\n", key, what)
	}
	return true
}

var scratchRowsOnly bool

func repeatOracleWriters(t *testing.T) bool {
	scratchRowsOnly = true
	until := time.Now().Add(30 * time.Second)
	var writers sync.WaitGroup
	var mu sync.Mutex
	wrote := 0
	for range 3 {
		writers.Go(func() {
			for time.Now().Before(until) {
				t.Run("data set", func(t *testing.T) {
					writeSearchResultsCorpus(t, storetest.Open(t), searchResultsEmbedder())
				})
				mu.Lock()
				wrote++
				mu.Unlock()
			}
		})
	}
	writers.Wait()
	fmt.Fprintf(os.Stderr, "REPEAT %d data sets by %d writers each, failed: %t\n", wrote, searchResultsWriters, t.Failed())
	return true
}
