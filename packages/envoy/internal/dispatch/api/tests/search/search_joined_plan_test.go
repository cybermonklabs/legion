//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestJoinedMeaningPlansKeepOwnerLookupsBounded(t *testing.T) {
	t.Parallel()
	database, embedder := newSearchResultsFixture(t)
	ctx := context.Background()
	vectors, err := embedder.Embed(ctx, []string{"wombat"}, embed.InputQuery)
	if err != nil {
		t.Fatal(err)
	}
	for _, author := range []string{"", "alice"} {
		for _, mode := range []string{"custom", "generic"} {
			t.Run("author="+author+"/"+mode, func(t *testing.T) {
				parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "wombat", Project: searchResultsProjects[0], Author: author, Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
				statement := core.SearchStatementsMeaningJoinedForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))
				arguments := testserver.PresentMeaningArguments(t, ctx, database, parameters, vectors[0], embedder.Identity())
				settings := core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest)
				var plan json.RawMessage
				if mode == "generic" {
					connection, err := database.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer connection.Release()
					types, literals := apitest.StatementLiterals(t, connection, statement, arguments)
					plan = explaintest.AnalyzedGenericPlan(t, ctx, connection, "joined_owner_lookup", statement, types, literals, settings...)
				} else {
					plan = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, settings, arguments...)
				}
				const bound = 10 * searchResultsItems
				readWindows := false
				for _, node := range explaintest.Nodes(t, plan) {
					if rejected := node.RowsRemovedByJoinFilter * node.Loops; rejected > bound {
						t.Errorf("%s rejected %.0f owner/window pairs, want at most %d", node.String(), rejected, bound)
					}
					if node.Relation == "embeddings" && node.Loops > 0 {
						readWindows = true
						if read := node.Rows * node.Loops; read > bound {
							t.Errorf("%s read %.0f windows, want at most %d", node.String(), read, bound)
						}
					}
				}
				if !readWindows {
					t.Fatal("the analyzed joined statement read no embeddings")
				}
			})
		}
	}
}

const searchResultsItems = 1500

var searchResultsKinds = []struct{ kind, word string }{
	{"issue", "wombat"}, {"document", "ibex"}, {"comment", "okapi"}, {"ask", "quokka"}, {"message", "tapir"},
}

var searchResultsBase = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

const searchResultsItem = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

func searchResultsVectorSQL(dimension, n string) string {
	return apitest.PairVectorSQL("("+dimension+") + 1",
		fmt.Sprintf("%d + (%d * (%s) + (%s)) %% %d", len(searchResultsKinds)+1, len(searchResultsKinds), n, dimension, embed.Dimension-len(searchResultsKinds)),
		"0.9 - 0.0002 * ("+n+")")
}

const searchResultsTemplate = "R3's corpus (writeSearchResultsCorpus)"

var searchResultsProjects = [2]string{"ANSA", "BETA"}

func newSearchResultsFixture(t *testing.T) (*store.Store, *apitest.FakeEmbedder) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	for dimension, kind := range searchResultsKinds {
		vector := make([]float32, embed.Dimension)
		vector[dimension] = 1
		embedder.Vectors[kind.word] = vector
	}
	database := storetest.OpenFilled(t, storetest.Filled{Key: searchResultsTemplate, Fill: func(_ context.Context, database *store.Store) error {
		writeSearchResultsCorpus(t, database, embedder)
		return nil
	}})
	return database, embedder
}

func writeSearchResultsCorpus(t *testing.T, database *store.Store, embedder *apitest.FakeEmbedder) {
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
	write := func(steps []corpusStep, exec func(statement string, arguments ...any) (int64, error)) {
		for _, step := range steps {
			written, err := exec(step.statement, step.arguments...)
			if err != nil {
				t.Fatalf("write %s: %v", step.what, err)
			}
			if written != step.rows {
				t.Fatalf("writing %s wrote %d rows, want %d", step.what, written, step.rows)
			}
		}
	}
	write([]corpusStep{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
			searchResultsItem, items, searchResultsItems},
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
			searchResultsItem, items, searchResultsItems},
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
			searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
		{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
			searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
		{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
			searchResultsItem, items, searchResultsItems},
	}, func(statement string, arguments ...any) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			written, err = tx.Exec(ctx, statement, arguments...)
			return err
		})
		return written.RowsAffected(), err
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the windows' write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the windows' write's statement_timeout off: %v", err)
	}
	write([]corpusStep{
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
		`, []any{embedder.Identity(), searchResultsBase}, 4 * searchResultsItems},
		{"the per-row copies on", `alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, nil, 0},
	}, func(statement string, arguments ...any) (int64, error) {
		written, err := tx.Exec(ctx, statement, arguments...)
		return written.RowsAffected(), err
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the windows' write: %v", err)
	}
	stop()
	apitest.FillMeaningVectors(t, ctx, database)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatalf("count the windows' copies: %v", err)
	}
	if copies != 5*searchResultsItems {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d", copies, 5*searchResultsItems)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "analyze")
}
