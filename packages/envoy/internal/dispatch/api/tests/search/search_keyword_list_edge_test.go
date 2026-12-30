//go:build testhooks

package search_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	edgeWords   = 71
	edgeWritten = 40
	edgeSaved   = 10
)

type edgeRows struct{ aurora, count int }

func edgeComments(project string, rows []edgeRows, from time.Time, draw *rand.Rand) []keywordRow {
	var comments []keywordRow
	for _, group := range rows {
		for range group.count {
			comments = append(comments, keywordRow{kind: "comment", project: project, text: keywordText(group.aurora, 1, edgeWords-group.aurora-1, draw),
				at: from.Add(time.Duration(draw.IntN(5)) * time.Hour)})
		}
	}
	return comments
}

func saveComments(t *testing.T, database *store.Store, rows []keywordRow) {
	t.Helper()
	var projects, texts []string
	var at []time.Time
	for _, row := range rows {
		projects, texts, at = append(projects, row.project), append(texts, row.text), append(at, row.at)
	}
	apitest.SeedExec(t, database, "comments saved last", `insert into comments (issue_key, author, body, created_at)
		select s.project || '-1', '{"kind":"user","id":"alice"}', s.text, s.at from unnest($1::text[], $2::text[], $3::timestamptz[]) s(project, text, at)`, projects, texts, at)
	apitest.DrainSearchItems(t, context.Background(), database)
}

// Ten comments are saved last whose exact score is that of the rows at the cut and which are newer,
// so they stand before those rows. In an index's memory pg_textsearch scores them by their exact
// length, too low for the scan to find them. Then the worker writes the indexes out, with rows that
// the reader may not read among the saved ones, and the answer stays.
//
// Negative control: a read that takes no candidate from search_items_unwritten loses the saved rows.
func TestARowSavedLastStandsInTheKeywordListBeforeTheIndexIsWrittenOut(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(71, 65))
	rows := edgeComments("HOME", []edgeRows{{7, contracts.SearchKindDepth - edgeSaved}, {6, edgeWritten}, {5, core.SearchKeywordListRows - contracts.SearchKindDepth - edgeWritten - edgeSaved}, {4, edgeWritten}, {2, 60}}, keywordRowsEpoch, draw)
	database := newKeywordListWorld(t, rows, "HOME", "PRIV")
	saved := edgeComments("HOME", []edgeRows{{6, edgeSaved}, {4, edgeSaved}}, keywordRowsEpoch.Add(24*time.Hour), draw)
	saveComments(t, database, saved)
	reader := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	wide := reader
	wide.WideRows = 1
	searches := []keywordListSearch{
		{name: "every kind, wide", fields: wide, path: pathOneWide},
		{name: "every kind, narrow", fields: reader, path: pathOneNarrow},
		{name: "comments, wide", fields: wide, kinds: []string{"comment"}, path: pathOneWide},
		{name: "comments, narrow", fields: reader, kinds: []string{"comment"}, path: pathOneNarrow},
	}
	texts := []string{"aurora", "aurora tidewater", "aurora tidewater sentinel"}
	lists := func(state string) map[string][]string {
		found := map[string][]string{}
		for _, search := range searches {
			for _, text := range texts {
				search.fields.Text = text
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					engine, err := core.ReadSearchEngineForTest(ctx, tx, text)
					if err != nil {
						t.Fatal(err)
					}
					best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), search.kinds, search.path == pathOneNarrow)
					list := bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t)))
					requireSameList(t, search.name+", "+text+", "+state, list, itemNames(best))
					found[search.name+", "+text] = list
				})
			}
		}
		return found
	}
	before := lists("while the index holds the last rows in its memory")
	apitest.SeedExec(t, database, "rows of PRIV", `insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed aurora entry ' || n from generate_series(1, 20) n`)
	apitest.DrainSearchItems(t, context.Background(), database)
	spillSearchIndexes(t, database)
	for name, list := range lists("after hidden rows and a write-out") {
		if !slices.Equal(list, before[name]) {
			t.Errorf("%s: hidden rows and a write-out change the list", name)
		}
	}
}

// The one keyword list is read with the cache of an index's memory off and planned for its values,
// for a search by words and for one by meaning, and neither setting stays for the statements after
// the read. A search that reads a list of each kind keeps the server's cache.
//
// Negative controls: without the line that turns the cache off, without the one that turns it on
// again, or without the plan setting, one of the settings differs.
func TestOnlyTheOneKeywordListReadsWithoutTheCacheOfAnIndexsMemory(t *testing.T) {
	t.Parallel()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	served := testserver.DirectServer(deps)
	keyword, meaning := api.ServerBeginKeywordReadFuncForTest(served), api.ServerBeginMeaningReadFuncForTest(served)
	type settings struct{ cache, plans string }
	for _, row := range []struct {
		kindLists bool
		read      settings
	}{{false, settings{"off", "force_custom_plan"}}, {true, settings{"on", "force_custom_plan"}}} {
		fields := core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: "aurora", KindLists: row.kindLists}
		parameters := keywordListSearch{fields: fields}.parameters(t)
		for at, begin := range []func(context.Context, core.SearchParametersForTest, time.Duration) (pgx.Tx, error){keyword, meaning} {
			tx, err := begin(t.Context(), parameters, core.SearchStatementBoundForTest)
			if err != nil {
				t.Fatal(err)
			}
			require := func(when string, want settings) {
				t.Helper()
				var got settings
				if err := tx.QueryRow(t.Context(), `select current_setting('pg_textsearch.memtable_cache_enabled'), current_setting('plan_cache_mode')`).Scan(&got.cache, &got.plans); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("a list of each kind %t, meaning %t, %s: the settings are %+v, want %+v", row.kindLists, at == 1, when, got, want)
				}
			}
			require("before the read", row.read)
			if _, err := core.ReadBM25ForTest(t.Context(), tx, parameters, core.SearchStatementBoundForTest); err != nil {
				t.Fatal(err)
			}
			require("after the read", settings{"on", "auto"})
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}
