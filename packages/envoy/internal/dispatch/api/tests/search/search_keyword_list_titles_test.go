//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const titlesListed = 300

type titleAnswer struct {
	titles []string
	passes int
}

func readTitles(t *testing.T, database *store.Store, fields core.SearchParametersFieldsForTest, text string, listed int) (answer titleAnswer) {
	t.Helper()
	fields.Text, fields.ListedTitles = text, listed
	parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		passes := func(sql string) (made int) {
			t.Helper()
			if err := tx.QueryRow(ctx, sql).Scan(&made); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			return made
		}
		passes(`select bm25_debug_scoring_passes(true)`)
		read := readKeywordList(t, ctx, tx, parameters)
		answer.titles, answer.passes = bm25List(read, core.SearchListTitleForTest), passes(`select bm25_debug_scoring_passes()`)
	})
	slices.Sort(answer.titles)
	return answer
}

func bestTitles(t *testing.T, database *store.Store, text string, projects []string) (titles []string, scores map[string]float64, last map[string]float64) {
	t.Helper()
	scores, last = map[string]float64{}, map[string]float64{}
	for _, kind := range []string{"issue", "document"} {
		rows, err := database.Pool.Query(t.Context(), `
			select s.kind || ' ' || s.id, s.name <@> to_bm25query($1, $4) as score
			  from search_items s
			 where s.kind = $2 and s.project_key = any($3) and to_tsvector('english', s.name) @@ plainto_tsquery('english', $1)
			 order by score, s.written_at desc, s.id`, text, kind, projects, core.SearchBM25KindNameIndexForTest(kind))
		if err != nil {
			t.Fatal(err)
		}
		var name string
		var score float64
		var all []string
		if _, err := pgx.ForEachRow(rows, []any{&name, &score}, func() error {
			all, scores[name] = append(all, name), score
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		all = all[:min(len(all), contracts.SearchKindDepth)]
		titles, last[kind] = append(titles, all...), scores[all[len(all)-1]]
	}
	slices.Sort(titles)
	return titles, scores, last
}

func requireTitlesLookedUpByAddress(t *testing.T, database *store.Store, name string, fields core.SearchParametersFieldsForTest, text string) {
	t.Helper()
	fields.Text, fields.ListedTitles = text, titlesListed
	parameters := keywordListSearch{fields: fields}.parameters(t, oneList)
	read, path := testserver.Bm25ReadOf(t, database, parameters)
	plan := testserver.ExplainBM25Read(t, t.Context(), database, "explain (analyze, buffers, format json) ", read, path, parameters)
	byAddress, byKey := 0.0, 0.0
	for _, scan := range explaintest.ScanReads(t, plan) {
		switch {
		case scan.Relation != "search_items":
		case scan.Node.Type == "Tid Scan":
			byAddress += scan.RowsRead
		case scan.Node.Index == "search_items_pkey":
			byKey += scan.RowsRead
		}
	}
	if byAddress == 0 || byKey > 0 {
		t.Errorf("%s: %s: the read looks up %.0f rows by their address and walks %.0f by their key, want the listed titles by their address and none by key:\n%s", name, text, byAddress, byKey, explaintest.Outline(t, plan))
	}
}

// TestATitleOfTheHundredthScoreStandsByItsAge searches titles of which more than 100 of each kind
// score alike. The rows of the text list are comments, so the title list holds the best 100 titles of
// each kind and no other. Up to a number of titles the search lists those that hold every word and
// ranks them; above it, it ranks by the index and reads to the end of the last score. Both take the
// newest titles of that score, as a count of every title does.
//
// Hidden titles then send one search from the first way to the second, and stand among the listed
// titles of another with the best score, more than 100 of each kind. No answer changes. New
// titles that only the memory of the index holds stand where their age puts them. Without the list of
// titles the search takes other titles of the last score, and no title of another score.
func TestATitleOfTheHundredthScoreStandsByItsAge(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(oneList))
	for _, project := range []string{"HOME", "AWAY", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	from := 1000
	seed := func(project, title string, rows int) {
		t.Helper()
		apitest.SeedExec(t, database, "issues with the title "+title, `
			insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			select $1 || '-' || n, $1, n, $2, '{"kind":"user","id":"alice"}', 'L' || n, at, at
			  from (select n, now() - make_interval(mins => (n * 7919) % 5003) as at from generate_series($3::int, $3::int + $4::int - 1) n) made`, project, title, from, rows)
		apitest.SeedExec(t, database, "documents with the title "+title, `
			with made as (
				insert into artifacts (project_key, slug, name, kind, created_by, created_at)
				select $1, 'd' || n, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}', now() - make_interval(mins => (n * 7919) % 5003)
				  from generate_series($3::int, $3::int + $4::int - 1) n returning id)
			insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'A note.', '[]' from made`, project, title, from, rows)
		from += rows
	}
	seed("HOME", "garnet opal", 130)
	seed("HOME", "garnet garnet garnet", 200)
	seed("HOME", "quartz opal", 30)
	seed("HOME", "beryl", 170)
	seed("AWAY", "garnet opal beryl", 10)
	apitest.SeedExec(t, database, "comments that fill the text list", `
		insert into comments (issue_key, author, body) select 'HOME-1', '{"kind":"user","id":"alice"}', repeat('garnet opal quartz beryl ', 9) from generate_series(1, $1) n`, 2*core.SearchKeywordListRows)
	settle := func() {
		t.Helper()
		apitest.DrainSearchItems(t, t.Context(), database)
		spillSearchIndexes(t, database)
	}
	settle()
	home := core.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "AWAY"), Project: "HOME", WideRows: 1}
	both := home
	both.Project, both.Projects = "", []string{"HOME", "AWAY"}
	readers := []struct {
		name     string
		fields   core.SearchParametersFieldsForTest
		projects []string
	}{{"one project", home, []string{"HOME"}}, {"two projects", both, []string{"HOME", "AWAY"}}}
	searches := []string{"garnet opal", "quartz opal", "beryl"}
	compare := func(step string) map[string]titleAnswer {
		t.Helper()
		answers := map[string]titleAnswer{}
		for _, reader := range readers {
			for _, text := range searches {
				name := reader.name + ": " + text
				best, _, _ := bestTitles(t, database, text, reader.projects)
				answer := readTitles(t, database, reader.fields, text, titlesListed)
				requireSameList(t, step+", "+name, answer.titles, best)
				answers[name] = answer
			}
		}
		return answers
	}
	before := compare("without hidden titles")
	for _, reader := range readers {
		requireTitlesLookedUpByAddress(t, database, reader.name, reader.fields, "quartz opal")
	}
	others := 0
	for _, reader := range readers {
		for _, text := range searches {
			best, scores, last := bestTitles(t, database, text, reader.projects)
			ranked := readTitles(t, database, reader.fields, text, 0)
			for _, one := range [][2][]string{{best, ranked.titles}, {ranked.titles, best}} {
				for _, title := range one[0] {
					if slices.Contains(one[1], title) {
						continue
					}
					others++
					var kind string
					if _, err := fmt.Sscan(title, &kind); err != nil || scores[title] != last[kind] {
						t.Errorf("%s: %s: only one of the two lists has %s, which scores %v, and the hundredth title of its kind %v (%v)", reader.name, text, title, scores[title], last[kind], err)
					}
				}
			}
		}
	}
	if others == 0 {
		t.Error("the search without the list of titles takes the same titles of the last score, so this shows nothing of their order")
	}
	seed("PRIV", "garnet opal", 60)
	seed("PRIV", "quartz opal", 110)
	settle()
	after := compare("beside hidden titles")
	for _, reader := range readers {
		for _, text := range searches {
			name := reader.name + ": " + text
			requireSameList(t, name+", before and after the hidden titles", after[name].titles, before[name].titles)
		}
		if name := reader.name + ": garnet opal"; after[name].passes <= before[name].passes {
			t.Errorf("%s: the search looked at the indexes %d times before the hidden titles and %d times after, want more, since more than %d titles hold both words now", name, before[name].passes, after[name].passes, titlesListed)
		}
		if name := reader.name + ": beryl"; before[name].passes <= before[reader.name+": garnet opal"].passes {
			t.Errorf("%s: %d looks at the indexes, want more than the %d of garnet opal, since more than %d titles hold the word", name, before[name].passes, before[reader.name+": garnet opal"].passes, titlesListed)
		}
	}
	seed("HOME", "garnet opal", 5)
	seed("HOME", "beryl", 5)
	apitest.DrainSearchItems(t, t.Context(), database)
	compare("with titles in the memory of the index")
}

// TestTheSettingsOfTheKeywordListReachWhatASearchSends asks servers with each of the two settings for
// the same words: each setting changes the statements that it names, and the server without them sends
// neither. All of them answer with the same items.
func TestTheSettingsOfTheKeywordListReachWhatASearchSends(t *testing.T) {
	t.Parallel()
	var first []string
	for at, settings := range []struct{ batch, titles bool }{{}, {batch: true}, {titles: true}, {batch: true, titles: true}} {
		recorder := &storetest.StatementRecorder{}
		options := serverOnLists(oneList)
		options.Tracer, options.SearchCountedBatch, options.SearchListedTitles = recorder, settings.batch, settings.titles
		handler, database, _ := testserver.NewTestServer(t, options)
		apitest.CreateInteractionIssue(t, handler, "HOME", "Garnet opal", "")
		apitest.SeedExec(t, database, "three more issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'HOME-' || n, 'HOME', n, 'Garnet opal', '{"kind":"user","id":"alice"}', 'L' || n from generate_series(1000, 1002) n`)
		apitest.DrainSearchItems(t, t.Context(), database)
		mark := len(recorder.Statements())
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=garnet+opal&keywords_only=true&project=HOME", "alice", ""))
		if response.Code != http.StatusOK {
			t.Fatalf("%+v: the search answered %d: %s", settings, response.Code, response.Body.String())
		}
		batches, listed := 0, false
		for _, statement := range recorder.Statements()[mark:] {
			if firstLookOfAScan.MatchString(statement) {
				batches++
			}
			listed = listed || readsKeywordList(statement) && strings.Contains(statement, "title_names as materialized")
		}
		if batches > 0 != settings.batch || listed != settings.titles {
			t.Errorf("%+v: the search set %d first batches and listed titles: %t", settings, batches, listed)
		}
		found := resultNames(apitest.DecodeBody[displaymodel.SearchResponse](t, response))
		for n, name := range found {
			found[n], _, _ = strings.Cut(name, " ")
		}
		if at == 0 {
			first = found
		}
		if len(found) != 4 || !slices.Equal(found, first) {
			t.Errorf("%+v: the search found %v, want 4 issues, as without a setting: %v", settings, found, first)
		}
	}
}
