//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedOwnFile(t *testing.T, database *store.Store, session, text string, comments, asks int) {
	t.Helper()
	apitest.SeedExec(t, database, "a session's own file with comments and questions", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id),
		said as (
			insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', $2::text || ' photo ' || n from file, generate_series(1, $3::int) n)
		insert into asks (artifact_id, author, question)
		select id, '{"kind":"user","id":"alice"}', $2::text || ' photo? ' || n from file, generate_series(1, $4::int) n`, session, text, comments, asks)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
}

type readerAnswer struct {
	path    string
	list    []string
	matched int64
	told    bool
}

func readerAnswerOf(t *testing.T, database *store.Store, search keywordListSearch) readerAnswer {
	t.Helper()
	var answer readerAnswer
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		read := readKeywordList(t, ctx, tx, search.parameters(t, oneList))
		answer = readerAnswer{path: core.SearchBM25ReadPathForTest(&read), list: bm25BodyList(read)}
		if matched := *core.SearchBM25ReadMatchedForTest(&read); matched != nil {
			answer.matched, answer.told = *matched, true
		}
	})
	return answer
}

// TestHiddenMatchesDoNotTakeTheTotalFromAReadersRead searches as a reader of HOME, whose read may look
// up as many rows as HOME holds, before and after another project gains many times that number of
// matches. The way, the list and its order, and the total that the read tells stay as they were. One
// more match in HOME is past the limit: the read then tells no total, and the search counts apart.
func TestHiddenMatchesDoNotTakeTheTotalFromAReadersRead(t *testing.T) {
	t.Parallel()
	const readable = 24
	handler, database, deps := testserver.NewTestServer(t, serverOnLists(oneList))
	for _, project := range []string{"HOME", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	draw := rand.New(rand.NewPCG(7, 1))
	matching := func(project string, count int) (rows []keywordRow) {
		for at := range count {
			often := 1 + at%6
			rows = append(rows, keywordRow{kind: keywordListKinds[2+at%3], project: project, at: keywordRowsEpoch.Add(time.Duration(at) * time.Hour),
				text: strings.Repeat("aurora sentinel ", often) + keywordFiller(12-2*often, draw)})
		}
		return rows
	}
	seedKeywordRows(t, database, matching("HOME", readable))
	served := testserver.DirectServer(deps)
	var searches []keywordListSearch
	for _, text := range []string{"aurora", `"aurora sentinel"`, "aurora -ferry"} {
		for _, project := range []string{"HOME", ""} {
			searches = append(searches, keywordListSearch{name: fmt.Sprintf("%s in %q", text, project),
				fields: core.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: project, Text: text, LookedRows: readable}})
		}
	}
	var before []readerAnswer
	for _, search := range searches {
		answer := readerAnswerOf(t, database, search)
		if !answer.told || answer.matched != readable || len(answer.list) != readable || answer.path != pathOneNarrow {
			t.Errorf("%s: the read on %q lists %d rows and tells the total %d (%t), want %d of each on %q", search.name, answer.path, len(answer.list), answer.matched, answer.told, readable, pathOneNarrow)
		}
		before = append(before, answer)
	}
	seedKeywordRows(t, database, matching("PRIV", 40*readable))
	for at, search := range searches {
		answer := readerAnswerOf(t, database, search)
		if answer.path != before[at].path || answer.matched != before[at].matched || answer.told != before[at].told {
			t.Errorf("%s: beside hidden matches the read on %q tells the total %d (%t), before them on %q %d (%t)",
				search.name, answer.path, answer.matched, answer.told, before[at].path, before[at].matched, before[at].told)
		}
		requireSameList(t, search.name+" beside hidden matches", answer.list, before[at].list)
	}
	apitest.SeedExec(t, database, "one more match in HOME", `insert into comments (issue_key, author, body) values ('HOME-1', '{"kind":"user","id":"alice"}', 'aurora sentinel at last')`)
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, search := range searches {
		if answer := readerAnswerOf(t, database, search); answer.told || len(answer.list) != readable+1 {
			t.Errorf("%s: past its limit the read lists %d rows and tells the total %d (%t), want %d rows and no total", search.name, len(answer.list), answer.matched, answer.told, readable+1)
		}
		counted := totalSearch{name: search.name + " past the limit", served: served, fields: search.fields}.requireOldTotal(t)
		if counted.Total != readable+1 {
			t.Errorf("%s: past the limit the total is %d, want %d", search.name, counted.Total, readable+1)
		}
	}
}

// TestTheRowsOfASessionsOwnFileCountInItsTotal searches as a session that reads HOME and whose own file
// has comments and questions, which belong to no project. The total that the read tells holds them
// where the search names no project, and they take nothing of the number of rows that the read may look
// up. Another session, and a search of HOME, finds none of them.
func TestTheRowsOfASessionsOwnFileCountInItsTotal(t *testing.T) {
	t.Parallel()
	const home, comments, asks = 6, 5, 4
	rows := make([]keywordRow, home)
	for at := range rows {
		rows[at] = keywordRow{kind: "message", project: "HOME", text: "aurora sentinel" + strings.Repeat(" ledger", at), at: keywordRowsEpoch.Add(time.Duration(at) * time.Hour)}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	seedOwnFile(t, database, apitest.ConversationSession, "aurora sentinel", comments, asks)
	for _, text := range []string{"aurora", `"aurora sentinel"`} {
		for _, reader := range []struct {
			session, project string
			own              int
		}{{apitest.ConversationSession, "", comments + asks}, {apitest.ConversationSession, "HOME", 0}, {"session-of-another", "", 0}, {"", "", 0}} {
			viewer := readerOf("HOME")
			viewer.Session = reader.session
			name := fmt.Sprintf("%s, session %q, project %q", text, reader.session, reader.project)
			answer := readerAnswerOf(t, database, keywordListSearch{name: name, fields: core.SearchParametersFieldsForTest{Viewer: viewer, Project: reader.project, Text: text, LookedRows: home}})
			if want := home + reader.own; !answer.told || answer.matched != int64(want) || len(answer.list) != want {
				t.Errorf("%s: the read lists %d rows and tells the total %d (%t), want %d of each", name, len(answer.list), answer.matched, answer.told, want)
			}
		}
	}
}

// TestARestrictedReaderWhoNamesNoProjectIsReadByTheNumberOfTheirRows searches without a project as a
// restricted reader of two projects, which together hold as many rows as the wide read takes, or one
// fewer. The wide list is the best 300 of all their rows, and the narrow one of each kind's best 100.
// The rows of a third project change neither.
func TestARestrictedReaderWhoNamesNoProjectIsReadByTheNumberOfTheirRows(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(7, 2))
	counts := map[string]int{"comment": 260, "message": 140, "ask": 20}
	var rows []keywordRow
	for _, kind := range keywordListKinds {
		for at := range counts[kind] {
			rows = append(rows, keywordRow{kind: kind, project: []string{"HOME", "SIDE"}[at%2], text: keywordText(1+draw.IntN(4), draw.IntN(4), 3+draw.IntN(60), draw),
				at: keywordRowsEpoch.Add(time.Duration(len(rows)) * time.Minute)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME", "SIDE", "PRIV")
	var held int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items where project_key in ('HOME', 'SIDE') and length(search) > 0`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	check := func(moment string) {
		t.Helper()
		lists := map[string][]string{}
		for limit, path := range map[int]string{held: pathOneWide, held + 1: pathOneNarrow} {
			search := keywordListSearch{name: moment + ", " + path, fields: core.SearchParametersFieldsForTest{Viewer: readerOf("HOME", "SIDE"), WideRows: limit}}
			answer := readerAnswerOf(t, database, search)
			if answer.path != path || !answer.told || answer.matched != int64(len(rows)) {
				t.Errorf("%s: the read on %q tells the total %d (%t), want %d on %q", search.name, answer.path, answer.matched, answer.told, len(rows), path)
			}
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				engine, err := core.ReadSearchEngineForTest(ctx, tx, keywordListQuery)
				if err != nil {
					t.Fatal(err)
				}
				requireSameList(t, search.name, answer.list, itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME", "SIDE"}), nil, path == pathOneNarrow)))
			})
			lists[path] = answer.list
		}
		if slices.Equal(lists[pathOneWide], lists[pathOneNarrow]) {
			t.Errorf("%s: both ways give one list, so the fixture tests nothing", moment)
		}
	}
	check("before the hidden rows")
	apitest.SeedExec(t, database, "rows of PRIV", `
		insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed aurora entry ' || n from generate_series(1, $1::int) n`, 2*held)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	check("beside the hidden rows")
}

// TestAReadersOwnReadListsWhatTheReadOfEveryRowLists runs the read that looks a reader's rows up by
// project, and the read that tests each row of the word's index for the same reader, for readers of no
// project, one, three and all but one, with and without a session that owns a file. Both hold the same
// rows in the same order, and the total is the one of a list for each kind.
func TestAReadersOwnReadListsWhatTheReadOfEveryRowLists(t *testing.T) {
	t.Parallel()
	projects := []string{"ONE", "TWO", "THREE", "FOUR", "HID"}
	handler, database, deps := testserver.NewTestServer(t, serverOnLists(oneList))
	draw := rand.New(rand.NewPCG(5, 615))
	var rows []keywordRow
	for _, project := range projects {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
		for _, kind := range keywordListKinds {
			for range 12 {
				rows = append(rows, keywordRow{kind: kind, project: project, text: keywordText(draw.IntN(4), draw.IntN(4), 3+draw.IntN(40), draw),
					at: keywordRowsEpoch.Add(time.Duration(len(rows)) * time.Minute)})
			}
		}
	}
	seedKeywordRows(t, database, rows)
	seedOwnFile(t, database, apitest.ConversationSession, "aurora", 4, 3)
	served := testserver.DirectServer(deps)
	read := func(ctx context.Context, tx pgx.Tx, statement string, parameters core.SearchParametersForTest, engine core.SearchEngineForTest, names bool) core.SearchBM25ReadForTest {
		t.Helper()
		found, err := tx.Query(ctx, statement, core.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
		if err != nil {
			t.Fatal(err)
		}
		answer, _, err := core.ScanKeywordListForTest(found, engine)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	everyList := func(answer core.SearchBM25ReadForTest) []string {
		var all []string
		for at, list := range core.SearchBM25ReadListsForTest(&answer) {
			all = append(all, list+" "+core.SearchBM25ReadKindsForTest(&answer)[at]+" "+core.SearchBM25ReadIdsForTest(&answer)[at])
		}
		return all
	}
	depths := core.SearchKeywordListDepthsForTest{Rows: core.SearchKeywordListRows, Scan: core.SearchKeywordListScanForTest, KindRows: contracts.SearchKindDepth, KindScan: contracts.SearchKindDepth}
	found, compared := map[string]int{}, 0
	for name, sees := range map[string][]string{"none": nil, "one": {"ONE"}, "three": {"ONE", "TWO", "FOUR"}, "all but one": projects[:4]} {
		for _, session := range []string{"", apitest.ConversationSession} {
			viewer := model.Viewer{Person: "bob@example.com", Session: session, Restricted: true, Sees: sees}
			for _, named := range []struct {
				project  string
				projects []string
			}{{}, {project: "ONE"}, {project: "HID"}, {projects: []string{"TWO", "HID", "ONE"}}} {
				for _, text := range []string{"aurora", keywordListQuery, `"aurora" tidewater`, "tidewater -aurora"} {
					for _, author := range []string{"", "alice"} {
						for _, kinds := range [][]string{nil, {"comment", "ask"}} {
							fields := core.SearchParametersFieldsForTest{Viewer: viewer, Text: text, Project: named.project, Projects: named.projects, Author: author}
							search := keywordListSearch{fields: fields, kinds: kinds,
								name: fmt.Sprintf("%s by %q, %v, a reader of %s, session %q, in %q %v", text, author, kinds, name, session, named.project, named.projects)}
							answer := totalSearch{name: search.name, served: served, fields: fields, kinds: kinds}.requireOldTotal(t)
							if text == "aurora" && author == "" && kinds == nil && named.project == "" && named.projects == nil {
								found[name+session] = answer.Total
							}
							parameters := onLists(t, database, search.parameters(t, oneList), oneList)
							scope := core.SearchOneProjectForTest
							if named.projects != nil {
								scope = core.SearchSeveralProjectsForTest
							}
							inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
								engine, err := core.ReadSearchEngineForTest(ctx, tx, text)
								if err != nil {
									t.Fatal(err)
								}
								if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
									t.Fatal(err)
								}
								own, ownNames := core.SearchParametersBm25ReadForTest(parameters, core.SearchBM25NarrowForTest)
								every, everyNames := core.SearchKeywordListReadSQLForTest(scope, core.SearchSinceForTest,
									core.SearchKindsCandidateKindsForTest(*core.SearchParametersKindsForTest(&parameters)), 0, core.SearchBM25NarrowForTest, depths)
								if own != every {
									compared++
								}
								requireSameList(t, search.name, everyList(read(ctx, tx, own, parameters, engine, ownNames)), everyList(read(ctx, tx, every, parameters, engine, everyNames)))
							})
						}
					}
				}
			}
		}
	}
	if found["none"] != 0 || found["none"+apitest.ConversationSession] != 7 || found["one"] == 0 || found["all but one"] <= found["three"] || compared == 0 {
		t.Errorf("the readers find %v rows, and %d searches were read by two texts, so the fixture tests nothing", found, compared)
	}
}
