//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type zzSent struct {
	sql  string
	args []any
	took time.Duration
}

type zzTrace struct {
	mu   sync.Mutex
	on   bool
	sent []zzSent
}

type zzKey struct{}

type zzStart struct {
	sql  string
	args []any
	at   time.Time
}

func (z *zzTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, zzKey{}, zzStart{data.SQL, data.Args, time.Now()})
}

func (z *zzTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	start, ok := ctx.Value(zzKey{}).(zzStart)
	z.mu.Lock()
	defer z.mu.Unlock()
	if ok && z.on {
		z.sent = append(z.sent, zzSent{start.sql, start.args, time.Since(start.at)})
	}
}

func (z *zzTrace) take() []zzSent {
	z.mu.Lock()
	defer z.mu.Unlock()
	sent := z.sent
	z.sent = nil
	return sent
}

func zzSeed(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	const author = `jsonb_build_object('kind','user','id','alice')`
	const status = `'{"kind":"system","id":"dispatch"}'::jsonb`
	_ = status
	words := func(n, count string) string {
		return `(select string_agg('lorem' || (hashtext((` + n + `)::text || '/' || w) & 4095), ' ') from generate_series(1, ` + count + `) w)`
	}
	marked := func(n string) string {
		return `case when ` + n + ` % 12 = 0 then ' zymurgy ' else '' end || case when ` + n + ` % 24 = 5 then ' ledgerbook ' else '' end
			|| case when ` + n + ` % 30 = 7 then ' harbour ' else '' end || case when ` + n + ` % 700 = 3 then ' sextant ' else '' end || case when ` + n + ` % 900 = 11 then ' astrolabe ' else '' end`
	}
	for _, step := range []struct{ what, statement string }{
		{"projects", `insert into projects (key, name, default_assignee) select 'BIG', 'Big', 'alice' union all select 'SIDE' || n, 'Side ' || n, 'alice' from generate_series(1, 40) n`},
		{"issues", `insert into issues (key, project_key, number, title, created_by, rank, updated_at)
			select 'BIG-' || n, 'BIG', n, 'Issue ' || n || ' ' || ` + words("n", "6") + ` || ` + marked("n") + `, ` + author + `, 'R' || lpad(n::text, 6, '0'), now() - n * interval '1 minute' from generate_series(1, 6000) n`},
		{"side issues", `insert into issues (key, project_key, number, title, created_by, rank)
			select 'SIDE' || p || '-' || n, 'SIDE' || p, n, 'Side ' || n || ' ' || ` + words("n + p * 1000", "6") + ` || ` + marked("n") + `, ` + author + `, 'R' || lpad(n::text, 6, '0') from generate_series(1, 40) p, generate_series(1, 250) n`},
		{"comments", `insert into comments (issue_key, author, body, created_at) select 'BIG-' || (n % 6000 + 1), ` + author + `, 'Note ' || ` + words("n + 100000", "70") + ` || ` + marked("n") + `, now() - n * interval '20 seconds' from generate_series(1, 18000) n`},
		{"asks", `insert into asks (issue_key, author, question, created_at) select 'BIG-' || (n % 6000 + 1), ` + author + `, 'Should ' || ` + words("n + 200000", "20") + ` || ` + marked("n") + `, now() - n * interval '90 seconds' from generate_series(1, 4000) n`},
		{"more comments", `insert into comments (issue_key, author, body, created_at) select 'BIG-' || (n % 6000 + 1), ` + author + `, 'Message ' || ` + words("n + 300000", "50") + ` || ` + marked("n") + `, now() - n * interval '60 seconds' from generate_series(1, 6000) n`},
		{"documents", `insert into artifacts (project_key, slug, name, kind, created_by) select 'BIG', 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', ` + author + ` from generate_series(1, 1500) n`},
		{"document texts", `insert into artifact_versions (artifact_id, number, markdown, authors) select a.id, 1, 'Sheet ' || ` + words("a.slug", "150") + ` || ` + marked("split_part(a.slug, '-', 2)::int") + `, '[]' from artifacts a where slug like 'sheet-%'`},
	} {
		start := time.Now()
		apitest.SeedExec(t, database, step.what, step.statement)
		t.Logf("seeded %s in %v", step.what, time.Since(start).Round(time.Millisecond))
	}
	start := time.Now()
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze")
	t.Logf("drained in %v", time.Since(start).Round(time.Millisecond))
}

func zzPlan(t *testing.T, ctx context.Context, pool *store.Pool, what string, sent zzSent) {
	t.Helper()
	for _, setting := range []string{""} {
		lines, err := zzExplain(ctx, pool, setting, sent)
		if err != nil {
			t.Logf("PLAN %s| %s: %v", what, setting, err)
			continue
		}
		for at, line := range lines {
			if setting != "" && !strings.Contains(line, " Time:") {
				continue
			}
			if len(line) > 420 {
				line = line[:420]
			}
			t.Logf("PLAN %s|%s %03d| %s", what, setting, at, line)
		}
	}
}

func zzExplain(ctx context.Context, pool *store.Pool, setting string, sent zzSent) ([]string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if setting != "" {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, "explain (analyze, buffers, settings) "+sent.sql, sent.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func zzCut(t *testing.T, sql, from, to, with string) string {
	t.Helper()
	before, rest, found := strings.Cut(sql, from)
	if !found {
		t.Fatalf("no %q in the statement", from)
	}
	_, after, found := strings.Cut(rest, to)
	if !found {
		t.Fatalf("no %q in the statement", to)
	}
	return before + with + after
}

func zzForms(t *testing.T, ctx context.Context, pool *store.Pool, what string, match, page zzSent, other []zzSent, plans bool) {
	t.Helper()
	const lookup = "(select i.updated_at from issues i where i.key = m.issue_key)"
	if !strings.Contains(match.sql, lookup) {
		t.Fatal("the match looks no issue up")
	}
	bySet := strings.Replace(match.sql, lookup, "d.updated_at", 1)
	bySet = strings.Replace(bySet, "from matched m\n", "from matched m left join dates d on d.key = m.issue_key\n", 1)
	bySet = strings.Replace(bySet, ")\n-- The matches of each kind", "), dates as materialized (select i.key, i.updated_at from issues i where i.key = any(array(select distinct k.issue_key from matched k where k.issue_key is not null)))\n-- The matches of each kind", 1)
	undated := strings.Replace(match.sql, lookup, "m.written_at", 1)
	untested := zzCut(t, bySet, "and (case s.kind", "else false end)", "and true")
	alone := zzCut(t, bySet, "\n    union all\n", "s.node_kind, s.node_id)", ")")
	for _, form := range []struct {
		name string
		sent zzSent
		plan bool
	}{
		{"match", match, true}, {"match dated by set", zzSent{sql: bySet, args: match.args}, true}, {"match undated", zzSent{sql: undated, args: match.args}, false},
		{"match by set, owner untested", zzSent{sql: untested, args: match.args}, false}, {"match by set, no status comments", zzSent{sql: alone, args: match.args}, false},
		{"page", page, true},
	} {
		zzTimes(t, ctx, pool, what+" | "+form.name, form.sent)
		if plans && form.plan {
			zzPlan(t, ctx, pool, what+" "+form.name, form.sent)
		}
	}
	for at, sent := range other {
		zzTimes(t, ctx, pool, fmt.Sprintf("%s | other %d %.90q", what, at, sent.sql), sent)
	}
}

func zzTimes(t *testing.T, ctx context.Context, pool *store.Pool, what string, sent zzSent) {
	t.Helper()
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var took []time.Duration
	count := 0
	for round := range 14 {
		start := time.Now()
		rows, err := tx.Query(ctx, sent.sql, sent.args...)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		count = 0
		for rows.Next() {
			count++
		}
		if err := rows.Err(); err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		if round >= 2 {
			took = append(took, time.Since(start))
		}
	}
	slices.Sort(took)
	var server []string
	if lines, err := zzExplain(ctx, pool, "", sent); err == nil && len(lines) > 2 {
		for _, line := range lines[len(lines)-3:] {
			if strings.Contains(line, " Time:") {
				server = append(server, line)
			}
		}
	}
	t.Logf("RESULT FORM %s | %.1f (%.1f to %.1f) ms | %d rows | %s", what, float64(took[len(took)/2].Microseconds())/1000, float64(took[0].Microseconds())/1000, float64(took[len(took)-1].Microseconds())/1000, count, strings.Join(server, ", "))
}

func TestZZRelatedCreateCost(t *testing.T) {
	ctx := context.Background()
	trace := &zzTrace{}
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace, Clock: clock.Real()})
	zzSeed(t, ctx, database)
	var count string
	if err := database.Pool.QueryRow(ctx, `select string_agg(kind || ' ' || n || ' (' || m || ')', ', ') from (select kind, count(*) n, count(*) filter (where search @@ 'zymurgi' and project_key = 'BIG') m from search_items group by 1) k`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	t.Logf("search_items: %s", count)
	viewer := apitest.EveryProjectViewer
	stores := []struct {
		name string
		of   *store.Store
	}{{"owner", database}, {"requests, no policies", storetest.RequestAsReleased(t, database)}, {"requests, policies", nil}}
	type saved struct {
		match, page zzSent
		other       []zzSent
	}
	kept := map[string]*saved{}
	texts := []string{"zymurgy", "zymurgy sextant astrolabe", "ledgerbook sextant", "harbour ledgerbook", "sextant astrolabe"}
	for _, held := range stores {
		if held.of == nil {
			held.of = storetest.Request(t, database)
		}
		mine := deps
		mine.Store, mine.Requests, mine.Clock = held.of, held.of, clock.Real()
		served := testserver.DirectServer(mine)
		seen := store.WithViewer(core.WithHeldViewerForTest(ctx, viewer), store.Viewer{Person: "alice", Sees: []string{"BIG"}})
		for _, text := range texts {
			if kept[text] != nil {
				zzForms(t, seen, held.of.Pool, held.name+" "+text, kept[text].match, kept[text].page, kept[text].other, held.name != "requests, policies" && (text == "zymurgy" || text == "harbour ledgerbook"))
				continue
			}
			kept[text] = &saved{}
			input := *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
				Project: "BIG", Text: text, Title: text, KeywordsOnly: true, Viewer: search.FixedRelatedViewerForTest(viewer),
				Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: "BIG-5", Actor: model.Actor{Kind: "user", ID: "alice"}}),
			})
			var whole, match, page, other []time.Duration
			var matchSent, pageSent zzSent
			var answer string
			for round := range 14 {
				trace.take()
				trace.mu.Lock()
				trace.on = true
				trace.mu.Unlock()
				start := time.Now()
				found := api.ServerRelatedCheckForTest(served, seen, input)
				took := time.Since(start)
				trace.mu.Lock()
				trace.on = false
				trace.mu.Unlock()
				var m, p, o time.Duration
				for _, sent := range trace.take() {
					switch sent.sql {
					case searchkit.RelatedKeywordMatchesQueryForTest:
						m, matchSent = sent.took, sent
					case searchkit.RelatedKeywordQueryForTest, searchkit.RelatedKeywordExcludingQueryForTest:
						p, pageSent = sent.took, sent
					default:
						o += sent.took
						if round == 0 {
							kept[text].other = append(kept[text].other, sent)
						}
					}
				}
				if round == 0 {
					ids := relatedItemIDs(found.Related)
					answer = fmt.Sprintf("%s %s %v %s", found.Outcome, found.Search, ids, found.Missing)
				}
				if round >= 2 {
					whole, match, page, other = append(whole, took), append(match, m), append(page, p), append(other, o)
				}
			}
			mid := func(list []time.Duration) string {
				slices.Sort(list)
				return fmt.Sprintf("%.1f (%.1f to %.1f)", float64(list[len(list)/2].Microseconds())/1000, float64(list[0].Microseconds())/1000, float64(list[len(list)-1].Microseconds())/1000)
			}
			t.Logf("RESULT %s | %s | whole %s | match %s | page %s | rest %s | %s", held.name, text, mid(whole), mid(match), mid(page), mid(other), answer)
			kept[text].match, kept[text].page = matchSent, pageSent
			zzForms(t, seen, held.of.Pool, held.name+" "+text, matchSent, pageSent, nil, false)
		}
	}
}
