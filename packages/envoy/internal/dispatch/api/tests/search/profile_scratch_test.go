//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type profiled struct {
	calls int
	ms    float64
	scans map[string]float64
}

type profile struct {
	mu    sync.Mutex
	texts map[string]*profiled
}

func (p *profile) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	before, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !found || !strings.HasPrefix(before, "duration: ") {
		return
	}
	var ms float64
	_, _ = fmt.Sscanf(before, "duration: %f ms", &ms)
	var explained struct {
		Text string         `json:"Query Text"`
		Plan map[string]any `json:"Plan"`
	}
	if json.Unmarshal([]byte(plan), &explained) != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	text := strings.Join(strings.Fields(explained.Text), " ")
	one := p.texts[text]
	if one == nil {
		one = &profiled{scans: map[string]float64{}}
		p.texts[text] = one
	}
	one.calls++
	one.ms += ms
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		number := func(key string) float64 { value, _ := node[key].(float64); return value }
		if kind, _ := node["Node Type"].(string); kind == "Seq Scan" {
			one.scans[fmt.Sprint(node["Relation Name"])] += number("Actual Loops") * (number("Actual Rows") + number("Rows Removed by Filter"))
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			if child, ok := child.(map[string]any); ok {
				walk(child)
			}
		}
	}
	walk(explained.Plan)
}

func profileOracleBase(t *testing.T) {
	for _, analyzed := range []bool{false, true} {
		database := storetest.Open(t)
		handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: searchResultsEmbedder()})
		apitest.CreateTestProject(t, handler, searchResultsProjects[:]...)
		stop()
		kept := &profile{texts: map[string]*profiled{}}
		take := func(of *store.Store) *pgxpool.Conn {
			connection, err := of.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := connection.Exec(t.Context(), "set statement_timeout = 0"); err != nil {
				t.Fatal(err)
			}
			return connection
		}
		plain := take(database)
		explained := take(apitest.ExplainedSessions(t, database, kept.notice))
		type corpusStep struct {
			what, statement string
			arguments       []any
			rows            int64
		}
		stepsOf := func(first, last int) []corpusStep {
			items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, last, first, 1}
			versions := []any{last, first, 1}
			return []corpusStep{
				{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
					searchResultsItem, items, 0},
				{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
					searchResultsItem, items, 0},
				{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from generate_series($2::int, $1::int, $3::int) n
			join artifacts a on a.slug = 'ibex-notes-' || n
		`, versions, 0},
				{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end, item.at` +
					searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, 0},
				{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
					searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, 0},
				{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
					searchResultsItem, items, 0},
			}
		}
		exec := func(on *pgxpool.Conn, step corpusStep) time.Duration {
			started := time.Now()
			if _, err := on.Exec(t.Context(), step.statement, step.arguments...); err != nil {
				t.Fatalf("write %s: %v", step.what, err)
			}
			return time.Since(started)
		}
		const warm, explainedRows = 100, 50
		for _, step := range stepsOf(1, warm) {
			exec(plain, step)
		}
		if analyzed {
			started := time.Now()
			if _, err := plain.Exec(t.Context(), "analyze"); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(os.Stderr, "PROFILE analyzed=%v | analyze itself | %.3f\n", analyzed, time.Since(started).Seconds())
		}
		var total time.Duration
		for i, step := range stepsOf(warm+1, searchResultsItems-explainedRows) {
			took := exec(plain, step)
			total += took
			fmt.Fprintf(os.Stderr, "PROFILE analyzed=%v | %s | %.3f\n", analyzed, step.what, took.Seconds())
			kept.texts = map[string]*profiled{}
			exec(explained, stepsOf(searchResultsItems-explainedRows+1, searchResultsItems)[i])
			texts := make([]string, 0, len(kept.texts))
			for text := range kept.texts {
				texts = append(texts, text)
			}
			sort.Slice(texts, func(a, b int) bool { return kept.texts[texts[a]].ms > kept.texts[texts[b]].ms })
			for n, text := range texts {
				one := kept.texts[text]
				if n >= 14 && len(one.scans) == 0 {
					continue
				}
				fmt.Fprintf(os.Stderr, "NESTED analyzed=%v | %s | %.2f ms in %d | seq rows %v | %.170s\n", analyzed, step.what, one.ms, one.calls, one.scans, text)
			}
		}
		plain.Release()
		explained.Release()
		fmt.Fprintf(os.Stderr, "PROFILE analyzed=%v | all steps | %.3f\n", analyzed, total.Seconds())
	}
}
