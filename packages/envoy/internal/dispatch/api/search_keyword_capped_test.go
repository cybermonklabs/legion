package api

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A search by keywords whose exact bm25 read runs past its own bound answers the capped read's
// hits, read in a transaction of its own after the first one ended (runKeywordSearch). The test
// holds search_items, which both reads wait on, under an exact read bound of 300 ms: the exact
// read waits and its bound ends it, well inside the keyword half's 4.5 s, so the bound ending it is
// its own; the capped read then waits in a transaction begun after that bound ran out, so not in
// the exact read's; released, the search answers the issue, counted as the capped read's one hit
// and marked as a lower bound, and its record names the exact read timed out and the capped read
// after it. The test watches only the capped read's wait, which lasts until the release, where the
// exact read's lasts its 300 ms, which a poll can miss.
func TestAKeywordSearchWhoseExactReadRunsOutAnswersItsCappedReadInATransactionOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CAPPED", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
	served.searchExactRead = 300 * time.Millisecond
	const target = "/api/v1/search/results?q=quillmotor&keywords_only=true"
	if healthy := keywordSearchAs(t, handler, url.Values{"q": {"quillmotor"}}, "alice"); len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
		t.Fatalf("search while nothing is held = %+v, want the issue %s", healthy, issue.Key)
	}

	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	started := time.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := searchAs(target, "alice", "pi-envoy/1.4.0 (capped)")
	go func() { answered <- serveSearch(handler, request) }()
	capped := awaitWaitingCappedBM25Read(t, database, answered)
	waited := time.Since(started)
	release()
	response := awaitResponse(t, answered)

	if waited >= searchKeywordBound {
		t.Errorf("the capped read began waiting %s after the search began, want within the keyword half's %s: the exact read ran under the transaction's bound, not its own 300 ms",
			waited, searchKeywordBound)
	}
	if exactEnded := began.Add(served.searchExactRead); !capped.After(exactEnded) {
		t.Errorf("the capped read waited in a transaction begun at %s, before %s, the earliest the exact read's 300 ms bound could end it: want the capped read in a transaction of its own, begun after the exact read's ended",
			capped, exactEnded)
	}
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", searchIDOf(t, "the search whose exact read ran out", response))
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if len(answer.Results) != 1 || answer.Results[0].ID != issue.Key || answer.Total != 1 || !answer.TotalCapped {
		t.Errorf("the search whose exact read ran out answered %+v, want the issue %s and a total of 1, marked as a lower bound", answer, issue.Key)
	}
	want := []string{searchStepKeys, searchStepNumnode, searchStepBM25Read, searchStepBM25Capped, searchStepStatement, searchStepPostMarks, searchStepDisplay}
	if names := searchStepNames(record.Steps); !slices.Equal(names, want) {
		t.Fatalf("the steps are %v, want %v", names, want)
	}
	for _, step := range record.Steps {
		if outcome := map[bool]string{true: searchOutcomeTimedOut, false: searchOutcomeOK}[step.Name == searchStepBM25Read]; step.Outcome != outcome {
			t.Errorf("the step %s ended %s, want %s", step.Name, step.Outcome, outcome)
		}
	}
}

// A query that writes a phrase takes the exact read first, as every query does, by keywords and
// by meaning: PHRASE's 150 issues hold the phrase's two words twice and apart in a short title, so
// they score above the three that hold the phrase once in a long one, which lie below the first 100
// rows of the issue index the capped read's slice reads. The exact read answers those three, its
// count exact; its record names the exact read and no capped one. A search by meaning embeds its
// query beside the read and waits for the embedding after it (embed_wait).
func TestAPhraseWhoseMatchesLieBelowEachKindsFirstSliceIsAnsweredByTheExactRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const phrase = `"lantern whistle"`
	embedder := &fakeEmbedder{vectors: map[string][]float32{phrase: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "PHRASE", "Phrase notes", "Nothing of the words.")
	seedExec(t, database, "PHRASE's issues that hold the words apart", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'PHRASE-' || (100 + n), 'PHRASE', 100 + n, 'Whistle beside lantern beside whistle beside lantern ' || n,
		       '{"kind":"user","id":"alice"}', 'A' || n
		from generate_series(1, 150) n`)
	seedExec(t, database, "PHRASE's issues that hold the phrase", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'PHRASE-' || (300 + n), 'PHRASE', 300 + n,
		       'A long account of the harbour, the lighthouse, the keeper, the tide tables, the ferry timetable and one lantern whistle ' || n,
		       '{"kind":"user","id":"alice"}', 'B' || n
		from generate_series(1, 3) n`)
	drainSearchItems(t, ctx, database)
	processAllPending(t, database, embedder)
	needles := []string{"PHRASE-301", "PHRASE-302", "PHRASE-303"}
	for _, row := range []struct {
		name  string
		query url.Values
		steps []string
	}{
		{"by keywords", url.Values{"q": {phrase}, "keywords_only": {"true"}},
			[]string{searchStepKeys, searchStepNumnode, searchStepBM25Read, searchStepStatement, searchStepPostMarks, searchStepDisplay}},
		{"by meaning", url.Values{"q": {phrase}},
			[]string{searchStepKeys, searchStepNumnode, searchStepEmbed, searchStepBM25Read, searchStepEmbedWait, searchStepStatement, searchStepPostMarks,
				searchStepDisplay}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := serveSearch(handler, searchAs("/api/v1/search/results?"+row.query.Encode(), "alice", ""))
			id := searchIDOf(t, "the phrase's search", response)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			var found []string
			for _, hit := range answer.Results {
				if hit.Kind == "issue" && strings.HasPrefix(hit.ID, "PHRASE-") {
					found = append(found, hit.ID)
				}
			}
			slices.Sort(found)
			if !slices.Equal(found, needles) {
				t.Fatalf("the phrase's search answered the issues %v, want %v, which lie below the capped read's first slice", found, needles)
			}
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			if names := searchStepNames(record.Steps); !slices.Equal(names, row.steps) {
				t.Fatalf("the steps are %v, want %v", names, row.steps)
			}
			if row.query.Has("keywords_only") && (answer.Total != len(needles) || answer.TotalCapped) {
				t.Errorf("the phrase's search by keywords counted %d, capped %v, want its %d hits counted exactly",
					answer.Total, answer.TotalCapped, len(needles))
			}
		})
	}
}

// wordsBudgetPlanted is the budget a test server plants for the count of a condition's words
// (server.searchWordsBudget): one the count passes at its first check, after 256 rows, as a cold
// count would pass searchConditionWordsBudget.
const wordsBudgetPlanted = time.Nanosecond

// requireTheWordsCountGivesUp probes the planted read: the read's text holds the planted budget in
// place of searchConditionWordsBudget's, and the words function at that budget, over the words of
// phrase, gives up after its first 256 rows, marking its count incomplete with a row of no kind.
func requireTheWordsCountGivesUp(t *testing.T, database *store.Store, phrase string) {
	t.Helper()
	planted := searchConditionWordsBudgetOf(wordsBudgetPlanted)
	read, _ := searchParameters{wordsBudget: wordsBudgetPlanted}.bm25Read(searchBM25Narrow)
	if !strings.Contains(read, planted) || strings.Contains(read, searchConditionWordsBudgetLiteral) {
		t.Fatalf("the planted read holds no budget %s in place of %s", planted, searchConditionWordsBudgetLiteral)
	}
	var rows, kinds int
	if err := database.Pool.QueryRow(context.Background(), `select count(*), count(w.kind) from public.`+searchConditionWordsFunction+
		`(plainto_tsquery('english', $1), 100001, `+planted+`) w`, phrase).Scan(&rows, &kinds); err != nil {
		t.Fatalf("count the phrase's words at the planted budget: %v", err)
	}
	if rows != 257 || kinds != 256 {
		t.Errorf("the words count at the planted budget answers %d rows, %d with a kind, want 257 and 256: it gave up after its first check", rows, kinds)
	}
}

// A search whose count of its condition's words passes its budget gives that count up and answers
// as the bounds of its exact pass let it: the count stops at the budget inside the read's own
// statement (requireTheWordsCountGivesUp), and the read takes the ordered scans, whose answer is
// exact. GIVEUP holds 300 issues that hold the phrase's words apart, more than the count's first
// check, and five whose short titles hold the phrase.
//
//   - With the exact pass free, the answer is the exact one: the five issues, counted exactly, no
//     lower bound, and the record names the exact read alone.
//   - With search_items held past the exact pass's 300 ms bound, the phrase's exact read ends at
//     that bound and the capped read waits in a transaction of its own, begun after it, within the
//     keyword half's bound; released, the search answers the capped read's hits, the five issues,
//     their count marked as a lower bound (N+), and the record names the exact read timed out and
//     the capped read after it.
func TestAWordsCountPastItsBudgetGivesUpAndTheSearchStaysInsideItsBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "GIVEUP", "Give-up notes", "Nothing of the words.")
	seedExec(t, database, "GIVEUP's issues that hold the words apart", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'GIVEUP-' || (100 + n), 'GIVEUP', 100 + n,
		       'A long account of the harbour, the lighthouse, whistle, the keeper, the tide tables and the lantern ' || n,
		       '{"kind":"user","id":"alice"}', 'A' || n
		from generate_series(1, 300) n`)
	seedExec(t, database, "GIVEUP's issues that hold the phrase", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'GIVEUP-' || (500 + n), 'GIVEUP', 500 + n, 'Lantern whistle ' || n, '{"kind":"user","id":"alice"}', 'B' || n
		from generate_series(1, 5) n`)
	drainSearchItems(t, ctx, database)
	served.searchWordsBudget = wordsBudgetPlanted
	const phrase = `"lantern whistle"`
	needles := []string{"GIVEUP-501", "GIVEUP-502", "GIVEUP-503", "GIVEUP-504", "GIVEUP-505"}
	target := "/api/v1/search/results?" + url.Values{"q": {phrase}, "keywords_only": {"true"}}.Encode()
	hits := func(answer displaymodel.SearchResponse) []string {
		var found []string
		for _, hit := range answer.Results {
			if hit.Kind == "issue" && strings.HasPrefix(hit.ID, "GIVEUP-") {
				found = append(found, hit.ID)
			}
		}
		slices.Sort(found)
		return found
	}

	t.Run("the exact pass free", func(t *testing.T) {
		requireTheWordsCountGivesUp(t, database, phrase)
		response := serveSearch(handler, searchAs(target, "alice", ""))
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if found := hits(answer); !slices.Equal(found, needles) || answer.Total != len(needles) || answer.TotalCapped {
			t.Errorf("the search whose words count gave up answered the issues %v, a total of %d capped %v; want %v counted exactly, no lower bound",
				found, answer.Total, answer.TotalCapped, needles)
		}
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", searchIDOf(t, "the search whose words count gave up", response))
		want := []string{searchStepKeys, searchStepNumnode, searchStepBM25Read, searchStepStatement, searchStepPostMarks, searchStepDisplay}
		if names := searchStepNames(record.Steps); !slices.Equal(names, want) {
			t.Errorf("the steps are %v, want %v", names, want)
		}
	})

	t.Run("the exact pass held past its bound", func(t *testing.T) {
		requireTheWordsCountGivesUp(t, database, phrase)
		served.searchExactRead = 300 * time.Millisecond
		release := holdLock(t, database, "lock table search_items in access exclusive mode")
		var began time.Time
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		started := time.Now()
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := searchAs(target, "alice", "")
		go func() { answered <- serveSearch(handler, request) }()
		capped := awaitWaitingCappedBM25Read(t, database, answered)
		waited := time.Since(started)
		release()
		response := awaitResponse(t, answered)
		if waited >= searchKeywordBound {
			t.Errorf("the capped read began waiting %s after the search began, want within the keyword half's %s", waited, searchKeywordBound)
		}
		if exactEnded := began.Add(served.searchExactRead); !capped.After(exactEnded) {
			t.Errorf("the capped read waited in a transaction begun at %s, before %s, the earliest the exact read's bound could end it", capped, exactEnded)
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if found := hits(answer); !slices.Equal(found, needles) || answer.Total != len(needles) || !answer.TotalCapped {
			t.Errorf("the search whose exact pass ran out answered the issues %v, a total of %d capped %v; want %v marked as a lower bound",
				found, answer.Total, answer.TotalCapped, needles)
		}
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", searchIDOf(t, "the search whose exact pass ran out", response))
		want := []string{searchStepKeys, searchStepNumnode, searchStepBM25Read, searchStepBM25Capped, searchStepStatement, searchStepPostMarks, searchStepDisplay}
		if names := searchStepNames(record.Steps); !slices.Equal(names, want) {
			t.Fatalf("the steps are %v, want %v", names, want)
		}
		for _, step := range record.Steps {
			if outcome := map[bool]string{true: searchOutcomeTimedOut, false: searchOutcomeOK}[step.Name == searchStepBM25Read]; step.Outcome != outcome {
				t.Errorf("the step %s ended %s, want %s", step.Name, step.Outcome, outcome)
			}
		}
	})
}

// A capped read whose slices hold fewer hits than a page reads deeper slices (deepenBM25Read): a
// search of SMALL, whose five issues hold the word once in a long title, below every one of BIG's
// 150, which hold it three times in a short one. The first slice of the issue index is BIG's alone,
// so it holds none of SMALL's issues, and a capped read that read no further would answer none.
func TestACappedReadOfAReaderFewRowsPassReadsDeeperSlices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "BIG", "Big project notes", "Nothing of the word.")
	createInteractionIssue(t, handler, "SMALL", "Small project notes", "Nothing of the word.")
	seedExec(t, database, "BIG's issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'BIG-' || (100 + n), 'BIG', 100 + n, 'Glimmerwort glimmerwort glimmerwort ' || n, '{"kind":"user","id":"alice"}', 'B' || n
		from generate_series(1, 150) n`)
	seedExec(t, database, "SMALL's issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'SMALL-' || (100 + n), 'SMALL', 100 + n,
		       'A long account of the harbour, the lighthouse, the keeper, the tide tables, the ferry timetable and one glimmerwort ' || n,
		       '{"kind":"user","id":"alice"}', 'S' || n
		from generate_series(1, 5) n`)
	drainSearchItems(t, ctx, database)
	parameters := searchParameters{text: "glimmerwort", project: "SMALL", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings+"; "+searchDeadlineSetting(time.Minute)); err != nil {
		t.Fatalf("apply the read's plan settings: %v", err)
	}
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	first, err := runCappedBM25Read(ctx, tx, parameters, engine, searchBM25CappedSlice)
	if err != nil {
		t.Fatalf("run the capped read's first slice: %v", err)
	}
	if hits := first.hits(); hits != 0 {
		t.Fatalf("the capped read's first slice holds %d of SMALL's issues, want none: the fixture no longer puts BIG's issues above them", hits)
	}
	read, err := readCappedBM25(ctx, tx, parameters, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("run the capped read: %v", err)
	}
	var found []string
	for i, id := range read.ids {
		if read.kinds[i] == "issue" && !slices.Contains(found, id) {
			found = append(found, id)
		}
	}
	slices.Sort(found)
	if want := []string{"SMALL-101", "SMALL-102", "SMALL-103", "SMALL-104", "SMALL-105"}; !slices.Equal(found, want) {
		t.Fatalf("the capped read of SMALL holds the issues %v, want %v, past its first slice", found, want)
	}
}

// The count of a search by keywords never counts an item its reader may not see: bob's search of
// HOME's 110 issues that hold the word, more than the read's depth, counts the matches' rows, 110,
// before and after a comment holding the word is reserved for alice.
func TestTheKeywordCountNeverCountsAnItemReservedForAnotherAuthor(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	seedMember(t, database, deps, "bob", "full", "")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
	if before := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "bob"); before.Total != 110 || before.TotalCapped {
		t.Fatalf("bob's search before any item is reserved counted %d, capped %v, want the 110 issues counted exactly",
			before.Total, before.TotalCapped)
	}

	reserved := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "alice"}, "Zebraquill notes alice keeps.")
	after := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "bob")
	if after.Total != 110 || after.TotalCapped {
		t.Errorf("bob's search counted %d, capped %v, want the 110 items he may see, counted exactly: the count told him of alice's reserved comment",
			after.Total, after.TotalCapped)
	}
	if slices.ContainsFunc(after.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == reserved }) {
		t.Errorf("bob's search answered alice's reserved comment %s", reserved)
	}
}

// The count of a search by keywords never counts an item of no project its reader may not see,
// and counts the ones he may: a comment on an agent conversation's file holding the word is read by
// bob, an open reader while no project is private, and not by carol, a restricted member of HOME.
// Carol's search of HOME's 110 issues that hold the word counts them and not the comment; bob's
// counts them and the comment, 111.
func TestTheKeywordCountCountsNoItemOfNoProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, "bob", "full", "")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
	fileComment := seedConversationFileComment(t, database)

	carols := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, carol)
	if carols.Total != 110 || carols.TotalCapped {
		t.Errorf("carol's search counted %d, capped %v, want the 110 issues of HOME, counted exactly: the comment of no project she may not read is in no count of hers",
			carols.Total, carols.TotalCapped)
	}
	if slices.ContainsFunc(carols.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == fileComment }) {
		t.Errorf("carol's search answered the conversation's comment %s", fileComment)
	}
	bobs := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "bob")
	if bobs.Total != 111 || bobs.TotalCapped {
		t.Errorf("bob's search counted %d, capped %v, want the 110 issues and the comment of no project he may read, counted exactly",
			bobs.Total, bobs.TotalCapped)
	}
}

// The count of a search by keywords whose exact read answered is exact, a phrase's too, which
// takes the exact read first as every query does. MARK holds 120 issues holding quorrel, more than
// the read's depth, ten of them vantle too. A complete read counts its own hits; one word, two
// words, a phrase, a filter or a kind past the read's depth count the matches' rows.
func TestTheKeywordCountAfterAnAnsweredExactReadIsExact(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	seedMarkCrowd(t, handler, database)
	for _, row := range []struct {
		name   string
		query  url.Values
		total  int
		capped bool
	}{
		{"one word", url.Values{"q": {"quorrel"}}, 120, false},
		{"a complete read", url.Values{"q": {"vantle"}}, 10, false},
		{"two words", url.Values{"q": {"quorrel vantle"}}, 120, false},
		{"a phrase", url.Values{"q": {`"quorrel crowd"`}}, 110, false},
		{"a filter", url.Values{"q": {"quorrel"}, "author": {"alice"}}, 120, false},
		{"a kind", url.Values{"q": {"quorrel"}, "kind": {"issue"}}, 120, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := keywordSearchAs(t, handler, row.query, "alice")
			if answer.TotalCapped != row.capped {
				t.Fatalf("the search counted %d, capped %v, want capped %v", answer.Total, answer.TotalCapped, row.capped)
			}
			if row.total != 0 && answer.Total != row.total {
				t.Fatalf("the search counted %d, want %d", answer.Total, row.total)
			}
			if answer.Total < len(answer.Results) || answer.Total > 120 {
				t.Fatalf("the search counted %d with %d hits on its page, want at least its hits and at most the 120 issues that hold a word", answer.Total, len(answer.Results))
			}
		})
	}
}

// After the capped read, which a search reads only where its exact read ran out, the count is the
// read's own hits, marked as a lower bound whatever the query, since the read stops at its slice:
// one word and two, a word of ten items the read finds whole, a filter, a kind and a phrase, each
// read on a server whose exact read ends at 1 ms, over MARK's issues and the term statistics of
// them, which hold every one.
func TestEveryKeywordCountAfterTheCappedReadIsMarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedMarkCrowd(t, handler, database)
	RefreshEverySearchTermStats(ctx, database.Pool)
	served.searchExactRead = time.Millisecond
	for _, row := range []struct {
		name  string
		query url.Values
		most  int
	}{
		{"one word", url.Values{"q": {"quorrel"}}, 120},
		{"a word of ten items", url.Values{"q": {"vantle"}}, 10},
		{"two words", url.Values{"q": {"quorrel vantle"}}, 120},
		{"a filter", url.Values{"q": {"quorrel"}, "author": {"alice"}}, 120},
		{"a kind", url.Values{"q": {"quorrel"}, "kind": {"issue"}}, 120},
		{"a phrase", url.Values{"q": {`"quorrel crowd"`}}, 110},
	} {
		answer := cutKeywordSearch(t, handler, database, served, row.query, "alice")
		if !answer.TotalCapped || answer.Total > row.most || answer.Total < len(answer.Results) {
			t.Errorf("%s: the search after the capped read counted %d, capped %v, with %d hits, want its read's hits, at most %d, marked as a lower bound",
				row.name, answer.Total, answer.TotalCapped, len(answer.Results), row.most)
		}
	}
}

// After the capped read the count never counts an item the reader may not see. Every search here
// runs on a server whose exact read ends at 1 ms, and its record shows the capped read ran. Beside
// alice's reserved comment, bob's count is his read's hits, at most the 110 issues he may see.
// Beside a comment of no project: carol, who may not read it, counts at most HOME's 110 issues;
// bob, who may, at most those and the comment, under a filter too. Each count is marked.
func TestACutExactReadCountsTheCappedReadsHitsAsALowerBound(t *testing.T) {
	t.Parallel()
	t.Run("an item reserved for another author", func(t *testing.T) {
		t.Parallel()
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		seedMember(t, database, deps, "bob", "full", "")
		seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
		reserved := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "alice"}, "Zebraquill notes alice keeps.")
		served.searchExactRead = time.Millisecond
		answer := cutKeywordSearch(t, handler, database, served, url.Values{"q": {"zebraquill"}}, "bob")
		if !answer.TotalCapped || answer.Total > 110 || answer.Total < len(answer.Results) {
			t.Errorf("bob's search counted %d, capped %v, with %d hits, want his read's hits, at most the 110 issues he may see, marked as a lower bound",
				answer.Total, answer.TotalCapped, len(answer.Results))
		}
		if slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == reserved }) {
			t.Errorf("bob's search answered alice's reserved comment %s", reserved)
		}
	})
	t.Run("an item of no project", func(t *testing.T) {
		t.Parallel()
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
		createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		const carol = "carol@example.com"
		seedMember(t, database, deps, carol, "restricted", "HOME")
		seedMember(t, database, deps, "bob", "full", "")
		seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
		fileComment := seedConversationFileComment(t, database)
		served.searchExactRead = time.Millisecond
		for _, row := range []struct {
			name, login string
			query       url.Values
			most        int
		}{
			{"carol, who may not read the comment", carol, url.Values{"q": {"zebraquill"}}, 110},
			{"bob, who may", "bob", url.Values{"q": {"zebraquill"}}, 111},
			{"bob under a filter", "bob", url.Values{"q": {"zebraquill"}, "author": {"alice"}}, 111},
		} {
			answer := cutKeywordSearch(t, handler, database, served, row.query, row.login)
			if !answer.TotalCapped || answer.Total > row.most || answer.Total < len(answer.Results) {
				t.Errorf("%s: the search counted %d, capped %v, with %d hits, want the read's hits, at most %d, marked as a lower bound",
					row.name, answer.Total, answer.TotalCapped, len(answer.Results), row.most)
			}
			if row.login == carol && slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == fileComment }) {
				t.Errorf("%s: the search answered the conversation's comment %s", row.name, fileComment)
			}
		}
	})
}

// The count of a search by keywords leaves out every item a delete removed, at the exact path and
// after the capped read: a comment and a message a delete emptied and marked, and a project
// document its delete marked (artifact_deletions), each holding the word when the term statistics
// last counted HOME, beside HOME's 250 issues that hold it, more than both lists of the read hold.
// The exact path counts the matches' rows, 250; the capped read counts its own hits, at most those,
// marked as a lower bound.
func TestTheKeywordCountLeavesOutTheItemsADeleteRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 250)
	document := createProjectDocument(t, handler, "HOME", "Zebraquill notes", "# Zebraquill\n\nNotes the delete marks.\n")
	comment := seedKeywordComment(t, database, issue.Key, "Zebraquill comment the delete empties.")
	message := seedKeywordMessage(t, database, issue.Key, "Zebraquill message the delete empties.")
	RefreshEverySearchTermStats(ctx, database.Pool)
	if counted := termStatisticsCount(t, database, "HOME", "zebraquill"); counted <= 250 {
		t.Fatalf("the term statistics count %d items of HOME holding zebraquill, want the 250 issues and some of the items the deletes then remove, or this test reads nothing", counted)
	}
	deleteKeywordPosts(t, database, comment, message)
	seedExec(t, database, "the document's delete mark", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, document.ID)
	removed := []string{document.ID, comment, message}
	answered := func(answer displaymodel.SearchResponse) []string {
		return slices.DeleteFunc(slices.Clone(removed), func(id string) bool {
			return !slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == id })
		})
	}

	exact := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "alice")
	if exact.Total != 250 || exact.TotalCapped {
		t.Errorf("the search at the exact path counted %d, capped %v, want HOME's 250 issues, counted exactly: the count holds an item a delete removed",
			exact.Total, exact.TotalCapped)
	}
	if ids := answered(exact); len(ids) > 0 {
		t.Errorf("the search at the exact path answered the removed items %v", ids)
	}
	served.searchExactRead = time.Millisecond
	capped := cutKeywordSearch(t, handler, database, served, url.Values{"q": {"zebraquill"}}, "alice")
	if !capped.TotalCapped || capped.Total > 250 || capped.Total < len(capped.Results) {
		t.Errorf("the search after the capped read counted %d, capped %v, with %d hits, want its read's hits, at most HOME's 250 issues, marked as a lower bound: the count holds an item a delete removed",
			capped.Total, capped.TotalCapped, len(capped.Results))
	}
	if ids := answered(capped); len(ids) > 0 {
		t.Errorf("the search after the capped read answered the removed items %v", ids)
	}
}

// The count of a search by keywords follows the writes the term statistics have not counted, as
// the page does: once the statistics count HOME's 250 issues and a comment holding the word, five
// more issues holding it are written and the comment is deleted, within the refresh's 10 minutes.
// The exact path counts the 255 issues that hold the word now; the capped read counts its own hits,
// at most those, marked as a lower bound.
func TestTheKeywordCountFollowsTheWritesTheTermStatisticsHaveNotCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 250)
	comment := seedKeywordComment(t, database, issue.Key, "Zebraquill comment the delete empties.")
	RefreshEverySearchTermStats(ctx, database.Pool)
	if counted := termStatisticsCount(t, database, "HOME", "zebraquill"); counted != 251 {
		t.Fatalf("the term statistics count %d items of HOME holding zebraquill, want 251: the 250 issues and the comment", counted)
	}
	seedExec(t, database, "five issues written since the statistics counted", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'HOME-' || (2000 + n), 'HOME', 2000 + n, 'Zebraquill newcomer ' || n, '{"kind":"user","id":"alice"}', 'N' || n
		from generate_series(1, 5) n`)
	deleteKeywordPosts(t, database, comment)

	exact := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "alice")
	if exact.Total != 255 || exact.TotalCapped {
		t.Errorf("the search at the exact path counted %d, capped %v, want the 255 issues that hold the word now, counted exactly: the count is the term statistics' of before the writes",
			exact.Total, exact.TotalCapped)
	}
	served.searchExactRead = time.Millisecond
	capped := cutKeywordSearch(t, handler, database, served, url.Values{"q": {"zebraquill"}}, "alice")
	if !capped.TotalCapped || capped.Total > 255 || capped.Total < len(capped.Results) {
		t.Errorf("the search after the capped read counted %d, capped %v, with %d hits, want its read's hits, at most the 255 issues, marked as a lower bound",
			capped.Total, capped.TotalCapped, len(capped.Results))
	}
}

// A keyword statement its bound ends after its exact read answered, as one counting the matches of
// a common word cold can be, answers the capped read's hits marked as a lower bound: neither an
// error nor an unmarked number. HOME's 250 issues hold the word, more than the read holds, so the
// statement counts the matches' rows; message_blocks, which the statement names and neither read
// does (holdKeywordStatements), is held until the capped read's statement waits on it, in a
// transaction begun after the exact pass's 1 s bound ended the first.
func TestAKeywordStatementItsBoundEndsAnswersTheCappedReadsMarkedCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 250)
	if healthy := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "alice"); healthy.Total != 250 || healthy.TotalCapped {
		t.Fatalf("the search while nothing is held counted %d, capped %v, want the 250 issues counted exactly", healthy.Total, healthy.TotalCapped)
	}
	served.searchExactRead = time.Second

	release := holdKeywordStatements(t, database)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := searchAs("/api/v1/search/results?q=zebraquill&keywords_only=true", "alice", "")
	go func() { answered <- serveSearch(handler, request) }()
	awaitWaitingKeywordStatementAfter(t, database, answered, began.Add(served.searchExactRead))
	release()
	response := awaitResponse(t, answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the search whose statement its bound ended answered %d %s, want 200 with the capped read's hits", response.Code, response.Body.String())
	}
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", searchIDOf(t, "the search whose statement its bound ended", response))
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if !answer.TotalCapped || answer.Total >= 250 || answer.Total < len(answer.Results) || len(answer.Results) == 0 {
		t.Errorf("the search whose statement its bound ended counted %d, capped %v, with %d hits, want the capped read's hits, fewer than the 250 issues, marked as a lower bound",
			answer.Total, answer.TotalCapped, len(answer.Results))
	}
	if names := searchStepNames(record.Steps); !slices.Contains(names, searchStepBM25Capped) {
		t.Errorf("the steps are %v, want the capped read after the statement its bound ended", names)
	}
	for _, step := range record.Steps {
		if step.Name == searchStepBM25Read && step.Outcome != searchOutcomeOK {
			t.Errorf("the exact read ended %s, want %s: the bound ended the statement after it", step.Outcome, searchOutcomeOK)
		}
	}
}

// cutKeywordSearch is the answer of a search by keywords alone of query as login on served, whose
// record must show that it read the capped read, after an exact read its bound ended.
func cutKeywordSearch(t *testing.T, handler http.Handler, database *store.Store, served *server, query url.Values, login string) displaymodel.SearchResponse {
	t.Helper()
	query.Set("keywords_only", "true")
	response := serveSearch(handler, searchAs("/api/v1/search/results?"+query.Encode(), login, ""))
	id := searchIDOf(t, "the search "+query.Encode(), response)
	served.detached.Wait()
	if steps := searchStepNames(oneSearchRecord(t, database, "id = $1::uuid", id).Steps); !slices.Contains(steps, searchStepBM25Capped) {
		t.Fatalf("the search %s as %s ran the steps %v, want the capped read after its exact read ran out", query.Encode(), login, steps)
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

// keywordSearchAs is the answer of a search by keywords alone of query as login, which must be a
// 200.
func keywordSearchAs(t *testing.T, handler http.Handler, query url.Values, login string) displaymodel.SearchResponse {
	t.Helper()
	query.Set("keywords_only", "true")
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("the search %s as %s: status=%d body=%s", query.Encode(), login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

// seedKeywordCrowd writes n issues of project, each titled title and its number, straight into
// the issues table, for a fixture of more matches than the bm25 read's depth.
func seedKeywordCrowd(t *testing.T, database *store.Store, project, title string, n int) {
	t.Helper()
	seedExec(t, database, project+"'s crowd", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1::text || '-' || (1000 + n), $1::text, 1000 + n, $2::text || ' ' || n, '{"kind":"user","id":"alice"}', 'C' || n
		from generate_series(1, $3::int) n`, project, title, n)
}

// awaitWaitingCappedBM25Read waits until a backend of database waits on a lock in a bm25 read of
// the capped form, and answers the start of the transaction it waits in. It fails t where the
// search, whose answer comes on answered, answers first.
func awaitWaitingCappedBM25Read(t *testing.T, database *store.Store, answered <-chan *httptest.ResponseRecorder) time.Time {
	t.Helper()
	return testwait.Until(t, "the capped bm25 read to wait on search_items", func() (time.Time, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the search answered %d %s before a capped read waited on search_items", response.Code, response.Body.String())
		default:
		}
		var started time.Time
		err := database.Pool.QueryRow(context.Background(), `
			select xact_start from pg_stat_activity
			 where datname = current_database() and `+lockwaittest.Waiting+`
			   and query like 'select list, kind, id, written_at%' and query like '%slice_item%'
			 limit 1`).Scan(&started)
		if errors.Is(err, pgx.ErrNoRows) {
			return started, false
		}
		if err != nil {
			t.Fatalf("read the backends waiting in a capped bm25 read: %v", err)
		}
		return started, true
	})
}

// awaitWaitingKeywordStatementAfter waits until a backend of database waits on a lock in a keyword
// statement of the present, the one statement that counts, in a transaction begun after after. It
// fails t where the search, whose answer comes on answered, answers first. It knows the statement
// by keyword_read, which opens within its first kilobyte: pg_stat_activity keeps only that much of a
// statement's text (track_activity_query_size), and the count comes far past it.
func awaitWaitingKeywordStatementAfter(t *testing.T, database *store.Store, answered <-chan *httptest.ResponseRecorder, after time.Time) {
	t.Helper()
	testwait.Until(t, "a keyword statement begun after "+after.String()+" to wait on its lock", func() (bool, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the search answered %d %s before a keyword statement begun after %s waited on its lock", response.Code, response.Body.String(), after)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select from pg_stat_activity
			 where datname = current_database() and `+lockwaittest.Waiting+`
			   and query like '%keyword_read as (%' and xact_start > $1)`, after).Scan(&waiting); err != nil {
			t.Fatalf("read the backends waiting in a keyword statement: %v", err)
		}
		return waiting, waiting
	})
}

// seedMarkCrowd writes MARK's 120 issues holding quorrel, ten of them vantle too, beside the
// project's own first issue, which holds neither.
func seedMarkCrowd(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	createInteractionIssue(t, handler, "MARK", "Mark notes", "Notes on the marks.")
	seedExec(t, database, "MARK's issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MARK-' || (100 + n), 'MARK', 100 + n,
		       case when n <= 10 then 'Quorrel vantle crowd ' else 'Quorrel crowd ' end || n,
		       '{"kind":"user","id":"alice"}', 'M' || n
		from generate_series(1, 120) n`)
}

// seedKeywordComment writes a comment of alice's on issue holding body, and answers its id.
func seedKeywordComment(t *testing.T, database *store.Store, issue, body string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text`, issue, body).Scan(&id); err != nil {
		t.Fatalf("write the comment %q: %v", body, err)
	}
	return id
}

// seedKeywordMessage writes a message of alice's on issue holding body, and answers its id.
func seedKeywordMessage(t *testing.T, database *store.Store, issue, body string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `insert into messages (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text`, issue, body).Scan(&id); err != nil {
		t.Fatalf("write the message %q: %v", body, err)
	}
	return id
}

// deleteKeywordPosts deletes each comment or message ids names as its delete does: the body emptied
// and the delete marked.
func deleteKeywordPosts(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		var deleted int64
		for _, table := range []string{"comments", "messages"} {
			tag, err := database.Pool.Exec(context.Background(), `update `+table+` set body = '', deleted_at = now(),
				deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid`, id)
			if err != nil {
				t.Fatalf("delete the post %s from %s: %v", id, table, err)
			}
			deleted += tag.RowsAffected()
		}
		if deleted != 1 {
			t.Fatalf("the delete of the post %s marked %d rows, want 1", id, deleted)
		}
	}
}

// termStatisticsCount is how many items of project the term statistics count holding word's
// lexemes, as of their last refresh.
func termStatisticsCount(t *testing.T, database *store.Store, project, word string) int64 {
	t.Helper()
	var counted int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(sum(ndoc), 0)::bigint from search_term_stats
		where project_key = $1 and lexeme = any(tsvector_to_array(to_tsvector('english', $2)))`, project, word).Scan(&counted); err != nil {
		t.Fatalf("read the term statistics of %s: %v", project, err)
	}
	return counted
}

// searchProductionRoundTrip is about the round trip between Dispatch and its Postgres in
// production, 57 ms; searchColdDescription is about what a cold Postgres took to describe a search
// statement on the recipe's fixture: 160 to 235 ms passed between a transaction's
// transaction_timeout and its statement's own timer at a round trip of 0.1 ms, nearly all of it
// the parse of pgx's description of a statement that connection had not described.
const (
	searchProductionRoundTrip = 60 * time.Millisecond
	searchColdDescription     = 200 * time.Millisecond
)

// A search whose exact pass its bound ends runs its capped pass and answers the capped pass's own
// answer, at a cut and of the present, while each round trip to Postgres takes production's
// (searchProductionRoundTrip) and each description of a statement a connection has not described
// takes a cold parse more (searchColdDescription, delayedConns). The exact pass's bound, 1 s here,
// must end its statement with SQLSTATE 57014 on a connection that stays whole, so the search runs
// its capped pass, and never let the transaction's transaction_timeout, searchTransactionMargin past
// that bound, end the session first with 25P04, whatever the round trips before the statement and
// its description took. The test holds what both passes read, waits until the exact pass's
// statement has ended with 57014, and then until the capped pass waits on the hold, and releases
// it: of the present search_items, whose bm25 read has no description; at a cut an index of
// search_text_versions, which a statement locks in its planning, not in its parse, so the cut's
// statement is described before it waits, and its own timer starts after that description's round
// trip, as in production. Holding that table would stop the description itself, under a timer of
// its own that starts before that round trip. The exact pass's end is read from its 57014 rather
// than from its wait on the hold, which at a cut lasts only the 0.3 s its round trips leave of its
// bound, too short for a poll on a loaded machine to be sure to see. The capped pass then answers
// its issue with a total marked as a lower bound, or, where it ran out of its own bound, as it can
// on a loaded machine, 503 SEARCH_TIMEOUT from a statement its bound ended with 57014; the test
// logs which. No answer is 500, and no statement on the server's store ends in 25P04.
func TestASearchWhoseExactPassRunsOutAnswersItsCappedPassAtProductionsRoundTrip(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, hold string
		atCut      bool
	}{
		{"at a cut", "reindex index search_text_versions_item_start", true},
		{"of the present", "lock table search_items in access exclusive mode", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw := storetest.Open(t)
			delayed, ends := &delayedConns{}, &statementEnds{}
			slow := storetest.Reopened(t, raw, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = delayed.dial
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, ends)
			})
			testcleanup.Add(t, func() {
				if t.Failed() {
					t.Logf("the statements Postgres ended with an error on the server's store: %s", ends)
				}
			})
			w := newSearchAtCutWorldWith(t, testServerOptions{store: slow}, "TRIPS", "Orrery calibration", "The orrery's gears and the orrery's case.")
			target := "/api/v1/search/results?" + url.Values{"q": {"orrery"}, "project": {"TRIPS"}, "keywords_only": {"true"}}.Encode()
			if row.atCut {
				cut := w.cut(t)
				w.fill(t, cut)
				target = withAsOf(t, target, cut)
			} else {
				w.settle(t)
				drainSearchItems(t, t.Context(), raw)
			}
			w.served.searchExactRead = time.Second
			release := holdLock(t, raw, row.hold)
			var began time.Time
			if err := raw.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&began); err != nil {
				t.Fatalf("read the database's clock: %v", err)
			}
			delayed.arm(searchProductionRoundTrip, searchColdDescription)
			answered := make(chan *httptest.ResponseRecorder, 1)
			request := searchAs(target, "alice", "")
			go func() { answered <- serveSearch(w.handler, request) }()
			awaitEndedWith(t, ends, answered, "57014", "the exact pass's statement")
			awaitWaitingSearchAfter(t, raw, answered, began, "the capped pass")
			capped := ends.mark()
			release()
			response := awaitResponse(t, answered)
			switch response.Code {
			case http.StatusOK:
				if answer := decodeBody[displaymodel.SearchResponse](t, response); !answer.TotalCapped || !answerHas(answer, "issue", w.issue) {
					t.Errorf("the search whose exact pass ran out answered %+v, want the issue %s counted as a lower bound, marked", answer, w.issue)
				}
				t.Logf("the capped pass answered its hits")
			case http.StatusServiceUnavailable:
				cappedEnds := ends.since(capped)
				if code := decodeBody[apiErrorBody](t, response).Code; code != "SEARCH_TIMEOUT" || !endedWith(cappedEnds, "57014") {
					t.Errorf("the search whose exact pass ran out answered %s, its capped pass's statements ending with %q, want SEARCH_TIMEOUT from its own bound's 57014",
						response.Body.String(), cappedEnds)
				}
				t.Logf("the capped pass ran out of its own bound: %s, its statements ending with %q", response.Body.String(), cappedEnds)
			default:
				t.Fatalf("the search whose exact pass ran out answered %d %s, want 200 with its capped pass's hits, or 503 SEARCH_TIMEOUT where the capped pass ran out of its own bound",
					response.Code, response.Body.String())
			}
			if endedWith(ends.since(0), "25P04") {
				t.Errorf("a statement on the server's store ended in 25P04, its transaction's transaction_timeout ending the session: %s", ends)
			}
		})
	}
}

// A capped pass at a cut whose bound leaves time for a window step, but not for that step and then
// its page statement, starts no step, and the search answers the page statement's own answer. Each
// round trip takes production's (searchProductionRoundTrip) and each description a connection has
// not made takes description, twice searchColdDescription, so one window step (readAsOfWindow:
// nine round trips and two descriptions, 1.34 s) outlasts the page statement's reserve
// (searchAsOfPageReserve). The search asks for issues alone, so the capped pass has one arm, whose
// first window holds every version, under cappedBound: its settings take two round trips and a
// description, so its one step could begin with 1.63 s of the bound left, more than the reserve,
// and would end 0.29 s before the bound; the page statement's round trips and descriptions after
// it (1.04 s) would then run past the transaction's context, searchTransactionMargin twice past
// the bound, and the search would answer 500. The exact pass, under exactBound, which leaves the
// capped pass's settings texts of their own, ends by its bound while the test holds an index of
// search_text_versions, as in TestASearchWhoseExactPassRunsOutAnswersItsCappedPassAtProductionsRoundTrip,
// until, after the exact pass's 57014, the capped pass waits on it. The search answers 200, or 503
// SEARCH_TIMEOUT from a statement of the capped pass its bound ended with 57014; never 500, and no
// statement ends in 25P04.
func TestACappedPassAtACutStartsNoWindowStepItsPageStatementCouldNotFollow(t *testing.T) {
	t.Parallel()
	const (
		description = 2 * searchColdDescription
		exactBound  = 1800 * time.Millisecond
		cappedBound = 2150 * time.Millisecond
	)
	raw := storetest.Open(t)
	delayed, ends := &delayedConns{}, &statementEnds{}
	slow := storetest.Reopened(t, raw, func(config *pgxpool.Config) {
		config.ConnConfig.DialFunc = delayed.dial
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, ends)
	})
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("the statements Postgres ended with an error on the server's store: %s", ends)
		}
	})
	w := newSearchAtCutWorldWith(t, testServerOptions{store: slow}, "STEPS", "Orrery calibration", "The orrery's gears and the orrery's case.")
	cut := w.cut(t)
	w.fill(t, cut)
	target := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {"orrery"}, "project": {"STEPS"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode(), cut)
	w.served.searchExactRead, w.served.searchKeywordHalf = exactBound, cappedBound
	release := holdLock(t, raw, "reindex index search_text_versions_item_start")
	var began time.Time
	if err := raw.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	delayed.arm(searchProductionRoundTrip, description)
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := searchAs(target, "alice", "")
	go func() { answered <- serveSearch(w.handler, request) }()
	awaitEndedWith(t, ends, answered, "57014", "the exact pass's statement")
	awaitWaitingSearchAfter(t, raw, answered, began, "the capped pass")
	capped := ends.mark()
	release()
	response := awaitResponse(t, answered)
	switch response.Code {
	case http.StatusOK:
		t.Logf("the capped pass answered %d hits", len(decodeBody[displaymodel.SearchResponse](t, response).Results))
	case http.StatusServiceUnavailable:
		cappedEnds := ends.since(capped)
		if code := decodeBody[apiErrorBody](t, response).Code; code != "SEARCH_TIMEOUT" || !endedWith(cappedEnds, "57014") {
			t.Errorf("the search answered %s, its capped pass's statements ending with %q, want SEARCH_TIMEOUT from its own bound's 57014",
				response.Body.String(), cappedEnds)
		}
		t.Logf("the capped pass ran out of its own bound: %s, its statements ending with %q", response.Body.String(), cappedEnds)
	default:
		t.Fatalf("the search whose capped pass had time for its page statement alone answered %d %s, want 200, or 503 SEARCH_TIMEOUT from its page statement's own bound",
			response.Code, response.Body.String())
	}
	if endedWith(ends.since(0), "25P04") {
		t.Errorf("a statement on the server's store ended in 25P04, its transaction's transaction_timeout ending the session: %s", ends)
	}
}

// delayedConns dials the database through connections that, once armed, hold each write the
// round trip's time before it leaves: pgx sends each round trip's request, a pipeline's whole
// batch included, in one write. The answer to a write that asks Postgres to parse and describe
// statements and to run none, pgx's description of a statement its connection has not described,
// is held the parse's time more as it arrives, as a cold server answers late, after the
// description's own timer began. testwait.Pause holds each, the latency of a stand-in that answers
// late on purpose.
type delayedConns struct{ trip, description atomic.Int64 }

// arm sets the time each later write and description is held, on the connections open now as on
// those opened later.
func (d *delayedConns) arm(trip, description time.Duration) {
	d.trip.Store(int64(trip))
	d.description.Store(int64(description))
}

func (d *delayedConns) dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &delayedConn{Conn: conn, delayed: d}, nil
}

// delayedConn is one connection of delayedConns. described is set by a write that only describes
// and taken by the read that brings its answer: pgx waits for that answer before it writes again,
// and a read can run on pgx's background reader beside a write still in flight.
type delayedConn struct {
	net.Conn
	delayed   *delayedConns
	described atomic.Bool
}

func (c *delayedConn) Write(p []byte) (int, error) {
	if trip := time.Duration(c.delayed.trip.Load()); trip > 0 {
		c.described.Store(describesOnly(p))
		testwait.Pause(trip)
	}
	return c.Conn.Write(p)
}

func (c *delayedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.described.CompareAndSwap(true, false) {
		testwait.Pause(time.Duration(c.delayed.description.Load()))
	}
	return n, err
}

// describesOnly is whether p, one write's messages (each a type byte and a four-byte length after
// the start-up), parses and describes a statement and executes none.
func describesOnly(p []byte) bool {
	var parses, describes bool
	for len(p) >= 5 {
		size := 1 + int(binary.BigEndian.Uint32(p[1:5]))
		if size < 5 || size > len(p) {
			break
		}
		switch p[0] {
		case 'P':
			parses = true
		case 'D':
			describes = true
		case 'E':
			return false
		}
		p = p[size:]
	}
	return parses && describes
}

// statementEnds is a pgx tracer that keeps the SQLSTATE of each statement Postgres ended with an
// error on the store it traces: sent alone, in a batch, whose end keeps again the error a statement
// of it met as well as one its description met, or in a prepare of its own (store.Pipeline at a
// cut), in the order they ended.
type statementEnds struct {
	mu    sync.Mutex
	codes []string
}

func (e *statementEnds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (e *statementEnds) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	e.note(data.Err)
}

func (e *statementEnds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (e *statementEnds) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	e.note(data.Err)
}

func (e *statementEnds) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	e.note(data.Err)
}

func (e *statementEnds) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	return ctx
}

func (e *statementEnds) TracePrepareEnd(_ context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	e.note(data.Err)
}

func (e *statementEnds) note(err error) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.codes = append(e.codes, fmt.Sprintf("%s (%s)", pgErr.Code, pgErr.Message))
}

// mark is how many ends e has kept so far, for a later since.
func (e *statementEnds) mark() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.codes)
}

// since is each end e has kept from mark on.
func (e *statementEnds) since(mark int) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.codes[mark:])
}

// endedWith is whether one of ends is SQLSTATE code.
func endedWith(ends []string, code string) bool {
	return slices.ContainsFunc(ends, func(ended string) bool { return strings.HasPrefix(ended, code+" ") })
}

// awaitEndedWith waits until a statement e traces has ended with SQLSTATE code, and fails t where
// the search, whose answer comes on answered, answers first. e keeps an end once pgx has read it,
// after the statement's backend stopped waiting and before the search sends its next statement.
func awaitEndedWith(t *testing.T, e *statementEnds, answered <-chan *httptest.ResponseRecorder, code, what string) {
	t.Helper()
	testwait.Until(t, what+" to end with SQLSTATE "+code, func() (string, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the search answered %d %s before %s ended with %s", response.Code, response.Body.String(), what, code)
		default:
		}
		return e.String(), endedWith(e.since(0), code)
	})
}

func (e *statementEnds) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.codes) == 0 {
		return "none"
	}
	return strings.Join(e.codes, "; ")
}
