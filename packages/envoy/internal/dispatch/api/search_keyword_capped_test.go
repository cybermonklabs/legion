package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A search by keywords whose exact bm25 read runs past its own bound answers the capped read's
// hits, read in a transaction of its own after the first one ended (runKeywordSearch). The test
// holds search_items, which both reads wait on, under an exact read bound of 300 ms: the exact
// read waits and its bound ends it, well inside the keyword half's 4.5 s, so the bound ending it is
// its own; the capped read then waits in a transaction begun after that bound ran out, so not in
// the exact read's; released, the search answers the issue, counted exactly from the term
// statistics, and its record names the exact read timed out and the capped read after it. The
// test watches only the capped read's wait, which lasts until the release, where the exact read's
// lasts its 300 ms, which a poll can miss.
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
	RefreshEverySearchTermStats(ctx, database.Pool)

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
	if len(answer.Results) != 1 || answer.Results[0].ID != issue.Key || answer.Total != 1 || answer.TotalCapped {
		t.Errorf("the search whose exact read ran out answered %+v, want the issue %s and a total of 1, counted exactly", answer, issue.Key)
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

// A query that writes a phrase reads the capped read alone, by keywords and by meaning: the exact
// read tests the phrase on every match of each of its words, which answers no search of a large
// corpus within its bound, so no search waits on it first. The record names a capped read and no
// exact one, and the count, which is the read's own hits, is marked as at least that many.
func TestAQueryThatWritesAPhraseTakesTheCappedReadAlone(t *testing.T) {
	t.Parallel()
	const title, spec, phrase = "Quillmotor gearbox maintenance", "Routine upkeep notes.", `"quillmotor gearbox"`
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(title, spec): angledVector(0.9, 2), phrase: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "PHRASE", title, spec)
	processAllPending(t, database, embedder)
	for _, row := range []struct {
		name  string
		query url.Values
		steps []string
	}{
		{"by keywords", url.Values{"q": {phrase}, "keywords_only": {"true"}},
			[]string{searchStepKeys, searchStepNumnode, searchStepBM25Capped, searchStepStatement, searchStepPostMarks, searchStepDisplay}},
		{"by meaning", url.Values{"q": {phrase}},
			[]string{searchStepKeys, searchStepNumnode, searchStepEmbed, searchStepBM25Capped, searchStepStatement, searchStepPostMarks, searchStepDisplay}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := serveSearch(handler, searchAs("/api/v1/search/results?"+row.query.Encode(), "alice", ""))
			id := searchIDOf(t, "the phrase's search", response)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if !slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == issue.Key }) {
				t.Fatalf("the phrase's search answered %+v, want the issue %s", answer, issue.Key)
			}
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			if names := searchStepNames(record.Steps); !slices.Equal(names, row.steps) {
				t.Fatalf("the steps are %v, want %v", names, row.steps)
			}
			if row.query.Has("keywords_only") && (answer.Total != 1 || !answer.TotalCapped) {
				t.Errorf("the phrase's search by keywords counted %d, capped %v, want its one hit marked as a lower bound",
					answer.Total, answer.TotalCapped)
			}
		})
	}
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
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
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

// The count of a search by keywords never counts an item its reader may not see. The term
// statistics count every item of a project, a comment reserved for its author among them, so they
// are read only where the store holds no such node the reader may not see (searchHiddenItemNode):
// bob's search of HOME's 110 issues that hold the word, more than the read's depth, counts all 110
// from them; once a comment holding the word is reserved for alice, which the statistics then
// count too, his search counts the matches' rows as it did before the statistics, 110 still.
func TestTheKeywordCountNeverCountsAnItemReservedForAnotherAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	seedMember(t, database, deps, "bob", "full", "")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
	RefreshEverySearchTermStats(ctx, database.Pool)
	if before := keywordSearchAs(t, handler, url.Values{"q": {"zebraquill"}}, "bob"); before.Total != 110 || before.TotalCapped {
		t.Fatalf("bob's search before any item is reserved counted %d, capped %v, want the 110 issues counted exactly from the term statistics",
			before.Total, before.TotalCapped)
	}

	reserved := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "alice"}, "Zebraquill notes alice keeps.")
	RefreshEverySearchTermStats(ctx, database.Pool)
	var counted int
	if err := database.Pool.QueryRow(ctx, `select ndoc from search_term_stats
		where project_key = 'HOME' and lexeme = any(tsvector_to_array(to_tsvector('english', 'zebraquill')))`).Scan(&counted); err != nil || counted != 111 {
		t.Fatalf("the term statistics count %d items of HOME holding zebraquill (%v), want 111, alice's reserved comment among them", counted, err)
	}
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
// and counts the ones he may. The term statistics hold no item of no project; a comment on an agent
// conversation's file holding the word is read by bob, an open reader while no project is private,
// and not by carol, a restricted member of HOME. Carol's search of HOME's 110 issues that hold the
// word counts them from the statistics, and not the comment; bob's read holds the comment, which
// the statistics cannot count, so his search counts the matches' rows, 111.
func TestTheKeywordCountCountsNoItemOfNoProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, "bob", "full", "")
	seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
	fileComment := seedConversationFileComment(t, database)
	RefreshEverySearchTermStats(ctx, database.Pool)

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

// The count of a search by keywords whose exact read answered is exact, as it was before the term
// statistics, and marks only a phrase's, which reads the capped read alone. MARK holds 120 issues
// holding quorrel, more than the read's depth, ten of them vantle too. A complete read counts its
// own hits, one word the statistics count, and two words, a filter or a kind, which the statistics
// cannot count, the matches' rows; a phrase counts its read's hits, a lower bound.
func TestTheKeywordCountAfterAnAnsweredExactReadIsExact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "MARK", "Mark notes", "Notes on the marks.")
	seedExec(t, database, "MARK's issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MARK-' || (100 + n), 'MARK', 100 + n,
		       case when n <= 10 then 'Quorrel vantle crowd ' else 'Quorrel crowd ' end || n,
		       '{"kind":"user","id":"alice"}', 'M' || n
		from generate_series(1, 120) n`)
	RefreshEverySearchTermStats(ctx, database.Pool)
	for _, row := range []struct {
		name   string
		query  url.Values
		total  int
		capped bool
	}{
		{"one word, counted by the statistics", url.Values{"q": {"quorrel"}}, 120, false},
		{"a complete read", url.Values{"q": {"vantle"}}, 10, false},
		{"two words", url.Values{"q": {"quorrel vantle"}}, 120, false},
		{"a phrase", url.Values{"q": {`"quorrel crowd"`}}, 0, true},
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

// After the capped read, which a search reads only where its exact read ran out, the count reads
// no row of the matches, so it is the term statistics' where they serve and the read's own hits
// otherwise, marked as a lower bound, and never counts an item the reader may not see. Every search
// here runs on a server whose exact read ends at 1 ms, and its record shows the capped read ran.
// Beside alice's reserved comment, bob's count is his read's hits, at most the 110 issues he may
// see. Beside a comment of no project: carol, who may not read it, counts HOME's 110 issues from
// the statistics, exactly; bob, who may, counts them and the comment, a lower bound; and bob's
// search under a filter counts his read's hits, a lower bound.
func TestACutExactReadCountsTheCappedReadsHitsAsALowerBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("an item reserved for another author", func(t *testing.T) {
		t.Parallel()
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
		seedMember(t, database, deps, "bob", "full", "")
		seedKeywordCrowd(t, database, "HOME", "Zebraquill crowd", 110)
		reserved := seedAuthorOnlyComment(t, database, issue.Key, model.Actor{Kind: "user", ID: "alice"}, "Zebraquill notes alice keeps.")
		RefreshEverySearchTermStats(ctx, database.Pool)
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
		seedConversationFileComment(t, database)
		RefreshEverySearchTermStats(ctx, database.Pool)
		served.searchExactRead = time.Millisecond
		for _, row := range []struct {
			name, login string
			query       url.Values
			total       int
			capped      bool
		}{
			{"carol, who may not read the comment", carol, url.Values{"q": {"zebraquill"}}, 110, false},
			{"bob, who may", "bob", url.Values{"q": {"zebraquill"}}, 111, true},
			{"bob under a filter", "bob", url.Values{"q": {"zebraquill"}, "author": {"alice"}}, 0, true},
		} {
			answer := cutKeywordSearch(t, handler, database, served, row.query, row.login)
			if answer.TotalCapped != row.capped || (row.total != 0 && answer.Total != row.total) || answer.Total > 111 || answer.Total < len(answer.Results) {
				t.Errorf("%s: the search counted %d, capped %v, with %d hits, want %d (0: the read's hits, at most 111), capped %v",
					row.name, answer.Total, answer.TotalCapped, len(answer.Results), row.total, row.capped)
			}
		}
	})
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
