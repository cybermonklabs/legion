//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const fewRowsWide = 1

// looksUpItsRows says whether a search of the one list looks up its rows on both sides of the limit, as
// each search with a quote, an exclusion or an alternative does.
func looksUpItsRows(one bool, query string) bool {
	return one && (strings.Contains(query, "%22") || strings.Contains(query, "+-") || strings.Contains(query, "+OR+"))
}

type fewRowsFound struct {
	Total, Reachable int
	TotalCapped      bool `json:"total_capped"`
	Items            []struct {
		Kind, ID string
		Rank     float64
	}
}

func (found fewRowsFound) names() (names []string) {
	for _, item := range found.Items {
		names = append(names, item.Kind+" "+item.ID)
	}
	return names
}

func (answer settingAnswer) found(t *testing.T) fewRowsFound {
	t.Helper()
	var found fewRowsFound
	if err := json.Unmarshal([]byte(answer.body), &found); err != nil {
		t.Fatal(err)
	}
	return found
}

// against names the first places at which found and want differ, and both counts.
func (found fewRowsFound) against(want fewRowsFound) string {
	difference := fmt.Sprintf("counts %d and reaches %d in place of %d and %d", found.Total, found.Reachable, want.Total, want.Reachable)
	places := 0
	for at := range max(len(found.Items), len(want.Items)) {
		got, wanted := "nothing", "nothing"
		if at < len(found.Items) {
			got = fmt.Sprintf("%+v", found.Items[at])
		}
		if at < len(want.Items) {
			wanted = fmt.Sprintf("%+v", want.Items[at])
		}
		if got == wanted {
			continue
		}
		if places++; places > 8 {
			return difference + ", and more"
		}
		difference += fmt.Sprintf(", at place %d %s in place of %s", at, got, wanted)
	}
	return difference
}

// eachFewRowsWay runs check with the lists of each kind and with the one list, each time for a reader
// whose projects hold fewer rows than the limit and for one whose projects hold more.
func (w *settingWorld) eachFewRowsWay(t *testing.T, check func(t *testing.T, one bool, way string)) {
	t.Helper()
	for _, one := range []bool{false, true} {
		for _, wide := range []int{0, fewRowsWide} {
			w.served.KeywordListWideRows = wide
			check(t, one, fmt.Sprintf("with one list %t and the limit at %d rows", one, wide))
		}
	}
	w.served.KeywordListWideRows = 0
}

// seedSessionFile stores a question and a comment of words on a file of a conversation that login alone
// used. Neither has an issue or a project.
func (w *settingWorld) seedSessionFile(t *testing.T, session, login, words string) (items []string) {
	t.Helper()
	ask, comment := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, w.database, "a complete record of the sessions' use", `insert into session_history_complete (complete_from) values (now() - interval '1 hour') on conflict do nothing`)
	apitest.SeedExec(t, w.database, "a question and a comment on a file of a conversation of "+login, `
		with placed as (
			insert into session_projects (session_id, project_key) values ($1, 'HOME')
		), tied as (
			insert into session_owners (session_id, login) values ($1, $2)
		), filled as (
			insert into session_projects_filled default values on conflict do nothing
		), used as (
			insert into agent_sessions (id, project_key, person) values ($1, 'HOME', $2)
		), file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'quay-png', 'quay.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id
		), asked as (
			insert into asks (id, artifact_id, author, question)
			select $3::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), $5 from file
		)
		insert into comments (id, artifact_id, author, body)
		select $4::uuid, id, jsonb_build_object('kind', 'session', 'id', $1::text), $5 from file`, session, login, ask, comment, words)
	for _, item := range []refs.OwedItemBlock{{Kind: refs.ItemAsk, ID: ask}, {Kind: refs.ItemComment, ID: comment}} {
		if indexed, err := refs.IndexOwedItemBlocks(t.Context(), w.database.Pool.Begin, item, apitest.TestOrigins); err != nil || !indexed {
			t.Fatalf("index the parts of the %s on the conversation's file = %t (%v), want them indexed", item.Kind, indexed, err)
		}
	}
	apitest.DrainSearchItems(t, t.Context(), w.database)
	if held := apitest.CountRows(t, w.database, `select count(*) from search_items where project_key is null and id = any($1)`, []string{ask, comment}); held != 2 {
		t.Fatalf("%d of the two items on the conversation's file are in the search table without a project, want both", held)
	}
	return []string{"ask " + ask, "comment " + comment}
}

// TestASearchOfARestrictedMemberTestsNoRowsOfOtherProjects reads the plan of each statement that reads the
// search table, beside many rows of a project that the reader may not read and that hold the words as well.
// No statement tests as many rows as that project has.
//
// Control: with the limit below the reader's rows, a statement tests them all, but for the searches that
// look up their rows on both sides of it.
func TestASearchOfARestrictedMemberTestsNoRowsOfOtherProjects(t *testing.T) {
	t.Parallel()
	const visible, foreign = 120, 4000
	w := newSettingWorld(t)
	var rows []keywordRow
	add := func(project string, count int) {
		for n := range count {
			rows = append(rows, keywordRow{kind: []string{"comment", "ask"}[n%2], project: project,
				text: fmt.Sprintf("The aurora stands over pier %d of %s.", n, project), at: keywordRowsEpoch.Add(time.Duration(n) * time.Minute)})
		}
	}
	add("HOME", visible)
	add("OPEN", foreign)
	seedKeywordRows(t, w.database, rows)
	apitest.DrainThenAnalyze(t, t.Context(), w.database, "analyze")
	plans := &apitest.ReportedPlans{}
	w.handler, _, w.deps, w.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: apitest.ExplainedSessions(t, w.database, plans.Notice), SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
	mostTested := func(one bool, reader, query string) (most float64, outline string) {
		t.Helper()
		plans.TakeStatements(t)
		if found := w.search(t, one, one, reader, query).found(t); found.Total < visible {
			t.Fatalf("%s with one list %t finds %d items, want at least %d", query, one, found.Total, visible)
		}
		for _, statement := range plans.TakeStatements(t) {
			var tested []explaintest.Node
			for _, read := range explaintest.ScanReads(t, statement.Plan) {
				if read.Relation == "search_items" {
					tested = append(tested, read.Node)
				}
			}
			if handled := explaintest.RowsHandled(tested); handled > most {
				most, outline = handled, explaintest.Outline(t, statement.Plan)
			}
		}
		return most, outline
	}
	const since = "&from=2026-01-01T00:00:00Z"
	for _, search := range []struct {
		reader, query string
		ones          []bool
	}{
		{settingRestrictedReader, "q=aurora+stands", []bool{false, true}},
		{settingRestrictedReader, "q=%22aurora+stands%22", []bool{false, true}},
		{settingRestrictedReader, "q=aurora+-ferry", []bool{false, true}},
		{settingRestrictedReader, "q=aurora" + since, []bool{false, true}},
		{settingRestrictedReader, "q=aurora&kind=comment&kind=ask", []bool{false, true}},
	} {
		for _, one := range search.ones {
			query := search.query + "&keywords_only=true"
			w.served.KeywordListWideRows = 0
			if most, outline := mostTested(one, search.reader, query); most == 0 || most >= foreign {
				t.Errorf("%s for %s with one list %t: a statement tests %.0f rows of the search table, want some and fewer than the %d of the other project:\n%s", query, search.reader, one, most, foreign, outline)
			}
			w.served.KeywordListWideRows = fewRowsWide
			if most, _ := mostTested(one, search.reader, query); most < foreign && !looksUpItsRows(one, query) {
				t.Errorf("control: %s for %s with one list %t: past the limit no statement tests more than %.0f rows, so the test cannot tell the two ways apart", query, search.reader, one, most)
			}
		}
	}
}

// TestARestrictedMemberFindsTheSameOnBothSidesOfTheLimitOfRows sends each search of a restricted member
// twice, with the limit above the rows of their projects and below it. Both find the same items in the
// same order, with the same scores, total and number of pages, whether the lookup lists every match,
// leaves the kinds of many matches to the scans, or ends at its limit.
//
// The rows hold a text whose word stands at its very end, past the last position that PostgreSQL
// keeps, a text so long that its end is cut from the words, and items with a word in the title alone.
// Each kind has 100 rows that stand far above its others, because at the last place of a kind's list
// the index's rounded scores and the exact ones can choose different rows of nearly equal scores.
//
// Control: the two sides send other statements, but for the searches that look up their rows on both.
func TestARestrictedMemberFindsTheSameOnBothSidesOfTheLimitOfRows(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	draw := rand.New(rand.NewPCG(7302, 9))
	var rows []keywordRow
	for _, kind := range keywordListKinds {
		for n := range contracts.SearchKindDepth + 50 {
			row := keywordRow{kind: kind, project: "HOME", at: keywordRowsEpoch.Add(time.Duration(draw.IntN(40)) * time.Hour)}
			if n%3 == 0 {
				row.project = "SIDE"
			}
			switch {
			case n < contracts.SearchKindDepth:
				row.text = keywordText(4+draw.IntN(5), 4+draw.IntN(5), draw.IntN(10), draw)
			case n%2 == 0:
				row.text = keywordText(1, 0, 120, draw)
			default:
				row.text = keywordText(0, 1, 120, draw)
			}
			rows = append(rows, row)
		}
		for n := range 60 {
			rows = append(rows, keywordRow{kind: kind, project: "OPEN", text: strings.Repeat("aurora tidewater ", 12), at: keywordRowsEpoch.Add(time.Duration(n) * time.Hour)})
		}
	}
	distinct := make([]string, 160000)
	for at := range distinct {
		distinct[at] = fmt.Sprintf("w%07x", at)
	}
	rows = append(rows,
		keywordRow{kind: "document", project: "HOME", text: keywordFiller(20000, draw) + " numbat", at: keywordRowsEpoch},
		keywordRow{kind: "document", project: "HOME", text: "ibex " + strings.Join(distinct, " ") + " echidna", at: keywordRowsEpoch},
		keywordRow{kind: "issue", project: "SIDE", text: "Kittiwake", at: keywordRowsEpoch})
	seedKeywordRows(t, w.database, rows)
	testserver.CreateProjectDocument(t, w.handler, "HOME", "petrel-notes.md", "Nothing of the name stands here.")
	w.seedSessionFile(t, "session-fedcba9876543210", settingRestrictedReader, "The aurora stands over the east shed and the tidewater.")
	w.seedSessionFile(t, "session-0123456789abcdef", "alice", "The aurora stands over the west shed and the tidewater.")
	spillSearchIndexes(t, w.database)
	const none = "q=echidna"
	queries := []string{"q=aurora", "q=aurora+tidewater", "q=%22aurora+tidewater%22", "q=aurora+-tidewater", "q=harbour+OR+kittiwake", "q=aurora&kind=comment", "q=%22aurora+stands%22&kind=ask&kind=document",
		"q=aurora+tidewater&from=2026-01-02T00:00:00Z", "q=aurora&author=alice", "q=aurora&status=triage", "q=20260731", "q=numbat", "q=ibex", "q=kittiwake", "q=petrel", none}
	for _, looked := range []int{0, 60, 4} {
		w.served.KeywordListLookedRows = looked
		for _, one := range []bool{false, true} {
			for _, query := range queries {
				for _, page := range []string{"&limit=50", "&limit=50&offset=50"} {
					target := query + page + "&keywords_only=true"
					what := fmt.Sprintf("%s with one list %t and %d rows looked at", target, one, looked)
					w.served.KeywordListWideRows = fewRowsWide
					want := w.search(t, one, one, settingRestrictedReader, target)
					w.served.KeywordListWideRows = 0
					got := w.search(t, one, one, settingRestrictedReader, target)
					if got.path != want.path || got.body != want.body {
						t.Errorf("%s: below the limit the search reads on %s and past it on %s: it %s", what, got.path, want.path, got.found(t).against(want.found(t)))
					}
					if same := slices.Equal(got.sent, want.sent); same != looksUpItsRows(one, query) && !strings.Contains(query, "author=") {
						t.Errorf("control: %s sends the same statements on both sides of the limit: %t", what, same)
					}
					if total := got.found(t).Total; (total == 0) != (query == none) {
						t.Errorf("control: %s counts %d items", what, total)
					}
				}
			}
		}
	}
}

// TestARestrictedMemberFindsWhatStandsOnTheirOwnSessionFile searches for words of a question and a comment
// on a file of the reader's own conversation, which have no project, beside those of another person's. The
// reader finds and counts their own two and no other.
func TestARestrictedMemberFindsWhatStandsOnTheirOwnSessionFile(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	own := w.seedSessionFile(t, "session-fedcba9876543210", settingRestrictedReader, "The holystone sits in the east shed.")
	w.seedSessionFile(t, "session-0123456789abcdef", "alice", "The holystone sits in the west shed.")
	w.eachFewRowsWay(t, func(t *testing.T, one bool, way string) {
		for _, query := range []string{"q=holystone", "q=%22holystone+sits%22"} {
			found := w.search(t, one, one, settingRestrictedReader, query+"&keywords_only=true").found(t)
			if names := slices.Sorted(slices.Values(found.names())); !slices.Equal(names, own) || found.Total != len(own) || found.Reachable != len(own) {
				t.Errorf("%s: the reader finds %v for %s, counts %d and reaches %d, want %v alone", way, names, query, found.Total, found.Reachable, own)
			}
			if every := w.search(t, one, one, settingFullReader, query+"&keywords_only=true").found(t); every.Total != 2*len(own) {
				t.Errorf("control: %s: a full member counts %d items for %s, want those of both files", way, every.Total, query)
			}
		}
	})
}

// TestRowsOfOtherProjectsChangeNoPlaceAndNoTotalOfARestrictedMembersSearch searches before and after a
// project that the reader may not read gains more rows than a list holds, each with the word more often
// than any row of the reader's. The reader finds the same items in the same order, with the same total. The
// reader's rows are of one length, because the index weighs the length of a text by the mean of all rows.
//
// Control: a person who reads that project gets its rows first.
func TestRowsOfOtherProjectsChangeNoPlaceAndNoTotalOfARestrictedMembersSearch(t *testing.T) {
	t.Parallel()
	const words, mine, foreign = 24, 12, 400
	w := newSettingWorld(t)
	draw := rand.New(rand.NewPCG(7302, 10))
	row := func(project, kind string, times, at int) keywordRow {
		return keywordRow{kind: kind, project: project, text: strings.Repeat("sextant ", times) + keywordFiller(words-times, draw), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)}
	}
	var rows []keywordRow
	for n := range mine {
		rows = append(rows, row([]string{"HOME", "SIDE"}[n%2], []string{"comment", "ask"}[n/2%2], n+1, n))
	}
	seedKeywordRows(t, w.database, rows)
	type search struct {
		way, query string
	}
	before, queries := map[search]settingAnswer{}, []string{"q=sextant&keywords_only=true", "q=sextant&kind=comment&keywords_only=true", "q=%22sextant%22&keywords_only=true"}
	w.eachFewRowsWay(t, func(t *testing.T, one bool, way string) {
		for _, query := range queries {
			before[search{way, query}] = w.search(t, one, one, settingRestrictedReader, query)
		}
	})
	rows = nil
	for n := range foreign {
		rows = append(rows, row("OPEN", []string{"comment", "ask"}[n%2], words-1, n))
	}
	seedKeywordRows(t, w.database, rows)
	w.eachFewRowsWay(t, func(t *testing.T, one bool, way string) {
		for _, query := range queries {
			got, was := w.search(t, one, one, settingRestrictedReader, query), before[search{way, query}]
			found, want := got.found(t), was.found(t)
			if got.path != was.path || fmt.Sprint(found) != fmt.Sprint(want) || found.Total == 0 {
				t.Errorf("%s: %s reads on %s and finds %+v once another project holds the word more often, want %s and %+v", way, query, got.path, found, was.path, want)
			}
		}
		if full := w.search(t, one, one, settingFullReader, queries[0]).found(t); full.Total != mine+foreign {
			t.Errorf("control: %s: a person who reads every project counts %d items, want %d", way, full.Total, mine+foreign)
		}
	})
}

// TestAnItemThatLeftTheReadersProjectsIsNeitherFoundNorCounted moves a document and the comment on it
// out of a project that a restricted member reads, and another document into it. The reader finds and
// counts neither of the two that left, while the rows of the search table still name the old projects and
// once they are brought up to date. Then the reader finds the one that came.
//
// The moved documents leave the queue until then, because a server without a worker brings what waits
// there up to date before it searches.
func TestAnItemThatLeftTheReadersProjectsIsNeitherFoundNorCounted(t *testing.T) {
	t.Parallel()
	w := newSettingWorld(t)
	stays := testserver.CreateProjectDocument(t, w.handler, "HOME", "stays.md", "The binnacle stays on the bridge.").ID
	leaves := testserver.CreateProjectDocument(t, w.handler, "HOME", "leaves.md", "The binnacle leaves the bridge.").ID
	comes := testserver.CreateProjectDocument(t, w.handler, "OPEN", "comes.md", "The binnacle comes to the bridge.").ID
	comment := uuid.NewString()
	apitest.SeedExec(t, w.database, "a comment on the document that leaves", `insert into comments (id, artifact_id, author, body)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'The binnacle needs oil.')`, comment, leaves)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	require := func(when string, want ...string) {
		t.Helper()
		slices.Sort(want)
		w.eachFewRowsWay(t, func(t *testing.T, one bool, way string) {
			for _, query := range []string{"q=binnacle", "q=%22the+binnacle%22"} {
				found := w.search(t, one, one, settingRestrictedReader, query+"&keywords_only=true").found(t)
				if names := slices.Sorted(slices.Values(found.names())); !slices.Equal(names, want) || found.Total != len(want) || found.Reachable != len(want) {
					t.Errorf("%s, %s: %s finds %v, counts %d and reaches %d, want %v alone", when, way, query, names, found.Total, found.Reachable, want)
				}
			}
		})
	}
	require("before the move", "document "+stays, "document "+leaves, "comment "+comment)
	apitest.SeedExec(t, w.database, "the move of two documents", `update artifacts set project_key = case project_key when 'HOME' then 'OPEN' else 'HOME' end where id = any($1::uuid[])`, []string{leaves, comes})
	apitest.SeedExec(t, w.database, "the queue without them", `delete from search_items_queue`)
	stale := func() {
		t.Helper()
		if held := apitest.CountRows(t, w.database, `select count(*) from search_items where project_key = 'HOME' and id = any($1)`, []string{leaves, comment}); held != 2 {
			t.Fatalf("%d of the two items that left still name their old project in the search table, want both", held)
		}
	}
	stale()
	require("before the search table is up to date", "document "+stays)
	stale()
	apitest.SeedExec(t, w.database, "the two documents in the queue again", `update artifacts set project_key = project_key where id = any($1::uuid[])`, []string{leaves, comes})
	apitest.DrainSearchItems(t, t.Context(), w.database)
	require("after the search table is up to date", "document "+stays, "document "+comes)
}
