// search_as_of_test.go holds a search at a past time (decisions 7, 8 and 14 and departures D1 and
// D2 of INFRA-4620's plan; the check t-search): a search with as_of reads the text each item had
// at the cut, from the keyword table that textversions fills from the events, and never later
// text. Each test writes through the routes, takes the cut from the database's clock, writes
// again after it, runs the fill that reads those events (textversions.FillToHorizon), and reads
// the search with as_of at the cut.
package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchAtCutQuery is a query whose word no text of these tests holds but one: the message
// cutReadsCrossingFixture writes, whose keyword hit cutControlDegradedPage's fallback answers. The
// stand-in embedder maps it to queryVector(), so elsewhere only the meaning arms find anything for
// it.
const searchAtCutQuery = "wibbleflorp"

// fillTextVersions runs the keyword table's fill once, up to the event horizon
// (textversions.FillToHorizon): every event committed before the call has its rows after it.
func fillTextVersions(t *testing.T, database *store.Store) {
	t.Helper()
	if err := textversions.FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
}

// asOfReachMargin is the margin the stores of the as-of searches' servers compute the keyword
// table's reach with (store.Store.TextVersionsReachMargin), on the server and on the fill alike:
// 50 ms where every serving process computes it with 1 s, so each search at a cut waits that much
// less on the database's clock (fillTextVersionsPast).
const asOfReachMargin = 50 * time.Millisecond

// fillTextVersionsPast waits until the keyword table's fill has stored a reach at or past cut, so
// a search at cut reads the stored reach alone (TextVersionsAt): it is neither refused nor made to
// compute the reach again. A reach stays the store's margin (TextVersionsReachMargin; zero is 1 s)
// behind the database's clock, and behind every transaction still open
// (store.ComputeTextVersionsReach), so it first waits until that clock is that margin past cut
// (awaitDatabasePast), reading only the clock.
func fillTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	awaitDatabasePast(t, database, cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second)))
	// The fill's batch stores the reach it computes, where that is later than the one stored, even
	// when it reads no event (textversions' fill); the query reads the stored reach as
	// TextVersionsAt does: the cursor row's, of rules no earlier than TextVersionsRules, null while
	// none is stored.
	testwait.Until(t, "the keyword table's fill to store a reach at or past the cut "+cut.String()+" (the reach it stored)", func() (string, bool) {
		fillTextVersions(t, database)
		var stored *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)
		`, store.TextVersionsRules).Scan(&stored); err != nil {
			t.Fatalf("read the keyword table's stored reach: %v", err)
		}
		if stored == nil {
			return "none", false
		}
		return stored.Format(time.RFC3339Nano), !stored.Before(cut.Time())
	})
}

// searchAtCutWorld is a server with a stand-in embedder (fakeEmbedder) and one issue of its own
// project, which every post of a test is written on.
type searchAtCutWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
	embedder *fakeEmbedder
	issue    string
	spec     string
}

// newSearchAtCutWorld starts the server and writes project with an issue of title and spec.
func newSearchAtCutWorld(t *testing.T, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	return newSearchAtCutWorldWith(t, testServerOptions{}, project, title, spec)
}

// newSearchAtCutWorldWith is newSearchAtCutWorld on a server built with options, whose embedder
// is the world's own.
func newSearchAtCutWorldWith(t *testing.T, options testServerOptions, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	options.embedder = embedder
	// The server returns the store it reads, which is a traced one where options.tracer is set
	// (newRegisteredTestServer replaces the store then), so the margin goes on that store, before
	// the first request reads it.
	handler, database, _, served := newRegisteredTestServer(t, options)
	database.TextVersionsReachMargin = asOfReachMargin
	issue := createInteractionIssue(t, handler, project, title, spec)
	return &searchAtCutWorld{handler: handler, database: database, served: served, embedder: embedder, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

// settle finishes the server's detached work and waits for the event horizon.
func (w *searchAtCutWorld) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
}

// cut settles the writes so far and takes the database's clock as the cut.
func (w *searchAtCutWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	w.settle(t)
	return databaseCut(t, w.database)
}

// fill settles the writes so far and fills the keyword table past cut.
func (w *searchAtCutWorld) fill(t *testing.T, cut asof.Cut) {
	t.Helper()
	w.settle(t)
	fillTextVersionsPast(t, w.database, cut)
}

// comment writes a comment of body on the issue as alice and answers its id.
func (w *searchAtCutWorld) comment(t *testing.T, body string) string {
	t.Helper()
	return decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments",
		map[string]any{"body": body}, "alice")).ID
}

// message writes an issue message of body on the issue as alice and answers its id.
func (w *searchAtCutWorld) message(t *testing.T, body string) string {
	t.Helper()
	return decodeBody[model.Message](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages",
		map[string]any{"body": body}, "alice")).ID
}

// edit writes body as the new body of the post at path (/api/v1/comments/{id} or
// /api/v1/messages/{id}), as alice, its author.
func (w *searchAtCutWorld) edit(t *testing.T, path, body string) {
	t.Helper()
	asOfWrite(t, w.handler, http.MethodPatch, path, map[string]any{"body": body}, "alice")
}

// embedPost maps every window of the comment or message id of kind ("comment" or "message") to
// vector, so the stand-in embedder answers it once the queue drains.
func (w *searchAtCutWorld) embedPost(t *testing.T, kind, id string, vector []float32) {
	t.Helper()
	embedWindowsAs(t, w.database, w.embedder, kind+"_block", kind+"/"+id, vector)
}

// searchAnswer is a search as the tests read it: the decoded answer, its JSON as an object, and
// the pointers Dispatch-As-Of-Absent names.
type searchAnswer struct {
	displaymodel.SearchResponse
	raw    map[string]any
	absent []string
}

// hit is the result of kind and id, or nil.
func (a searchAnswer) hit(kind, id string) *displaymodel.SearchResult {
	for index := range a.Results {
		if a.Results[index].Kind == kind && a.Results[index].ID == id {
			return &a.Results[index]
		}
	}
	return nil
}

// searchAt reads GET /api/v1/search/results with query at cut as alice, and fails the test unless
// it answers 200 and names the cut in Dispatch-As-Of.
func (w *searchAtCutWorld) searchAt(t *testing.T, query url.Values, cut asof.Cut) searchAnswer {
	t.Helper()
	return w.searchAtAs(t, query, cut, "alice")
}

// searchAtAs is searchAt as login.
func (w *searchAtCutWorld) searchAtAs(t *testing.T, query url.Values, cut asof.Cut, login string) searchAnswer {
	t.Helper()
	target := withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
	response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	answer := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, response),
		absent: absentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))}
	if err := json.Unmarshal(response.Body.Bytes(), &answer.raw); err != nil {
		t.Fatalf("GET %s: decode the answer: %v", target, err)
	}
	return answer
}

// searchNow reads GET /api/v1/search/results with query at the present as alice.
func (w *searchAtCutWorld) searchNow(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	return searchResponseOn(t, w.handler, "/api/v1/search/results", query.Encode())
}

// keywords is a keyword-only search of q.
func keywords(q string) url.Values { return url.Values{"q": {q}, "keywords_only": {"true"}} }

// meaning is a search of q with its meaning arms.
func meaning(q string) url.Values { return url.Values{"q": {q}} }

// requireNoWord fails t when any result or snippet of answer holds word: no result may be an
// item whose text in the answer, its owner's title or name, holds it, and no snippet may show it.
func requireNoWord(t *testing.T, answer searchAnswer, word, why string) {
	t.Helper()
	for _, result := range answer.Results {
		texts := []string{result.Snippet, result.Owner.Title, result.Owner.Name}
		if result.Issue != nil {
			texts = append(texts, result.Issue.Title)
		}
		if result.Artifact != nil {
			texts = append(texts, result.Artifact.Name)
		}
		for _, text := range texts {
			if strings.Contains(strings.ToLower(text), word) {
				t.Errorf("%s: the %s %s holds %q in %q", why, result.Kind, result.ID, word, text)
			}
		}
	}
}

// TestAPastTimeKeywordSearchFindsTheTextThen: a keyword search at a cut finds each item by the
// text it had at the cut and by no later text. An issue retitled after the cut is found by its
// old title and not its new one; a comment edited after the cut by its old words and not its new
// ones; a comment written after the cut, and an answer given after the cut, not at all; a
// document by the version it had at the cut, not by a version made after it; and a comment the
// cut left alone is found as it stood. Each snippet holds only text at the cut.
//
// A search that narrows by status, author or updated_since, or whose query has no word to rank
// by, reads each post kind's matches whole (ranksFirstAtACut, searchAsOfPosts), and each of its
// filters reads the state at the cut: the status the issue had at the cut (text_issues reads the
// issues shadow), the edited_at a comment had at the cut (searchAsOfEditedAt reads the comments
// shadow), the post's author, and, for a query of stop words and an excluded word, the post's
// text at the cut. The issue's status and the comment's edit change after the cut. So the present
// answers the status and updated_since rows otherwise, and so would a search at the cut that read
// the present status or edited_at.
func TestAPastTimeKeywordSearchFindsTheTextThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASKW", "Chart the lagoon soundings", "The survey's first notes.")
	kept := w.comment(t, "The beacon tower stands on the point.")
	changed := w.comment(t, "The ferry leaves at dawn.")
	ask := createSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass", "Steel")
	notes := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	// The tugboat comment is edited once before the cut and once after it.
	tugboat := w.comment(t, "The tugboat idles.")
	var tugboatWritten time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, tugboat).
		Scan(&tugboatWritten); err != nil {
		t.Fatalf("read the tugboat comment's created_at: %v", err)
	}
	// Wait past a microsecond after created_at so edited_at sits at least two microseconds later
	// and the midpoint between them stays strictly after created_at at PostgreSQL's microsecond
	// precision.
	awaitDatabasePast(t, w.database, tugboatWritten.Add(time.Microsecond))
	w.edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier.")
	var tugboatEdited time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select edited_at from comments where id = $1`, tugboat).
		Scan(&tugboatEdited); err != nil {
		t.Fatalf("read the tugboat comment's edited_at: %v", err)
	}
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())

	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"title": "Chart the estuary soundings"}, "alice")
	w.edit(t, "/api/v1/comments/"+changed, "The hovercraft leaves at dusk.")
	added := w.comment(t, "The zeppelin arrives on Tuesday.")
	answerSearchAsk(t, w.handler, ask, map[string]any{"text": "Keep the quadrant instead."})
	asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides and the gazetteer.\n")
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"status": "backlog"}, "alice")
	w.edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier at noon.")
	// The present reads run once the server's detached work after these writes has ended; they
	// read no keyword table, so they run before the fill's wait for its reach.
	w.settle(t)

	// The present finds the text written after the cut, so its absence at the cut is the cut's.
	present := map[string][2]string{
		"estuary": {"issue", w.issue}, "hovercraft": {"comment", changed}, "zeppelin": {"comment", added},
		"quadrant": {"ask", ask}, "gazetteer": {"document", notes.ID},
	}
	for word, item := range present {
		now := searchAnswer{SearchResponse: w.searchNow(t, keywords(word))}
		if now.hit(item[0], item[1]) == nil {
			t.Fatalf("the present search for %q misses the %s %s that holds it now", word, item[0], item[1])
		}
	}
	if presentFerry := w.searchNow(t, keywords("ferry")).Total; presentFerry != 0 {
		t.Errorf("the comment's old word answers %d hits at the present; the present must answer none", presentFerry)
	}

	// Each row is a search that reads the matches whole, and whether it finds the post at the cut
	// and at the present.
	filtered := func(q, filter, value string) url.Values {
		query := keywords(q)
		query.Set(filter, value)
		return query
	}
	betweenEdits := tugboatWritten.Add(tugboatEdited.Sub(tugboatWritten) / 2).Format(time.RFC3339Nano)
	wholeReads := []struct {
		name       string
		query      url.Values
		kind, id   string
		atCut, now bool
	}{
		{"status: the issue's status at the cut", filtered("beacon", "status", "triage"), "comment", kept, true, false},
		{"status: the issue's status after the cut", filtered("beacon", "status", "backlog"), "comment", kept, false, true},
		{"updated_since between the comment's writing and its edit before the cut", filtered("tugboat", "updated_since", betweenEdits), "comment", tugboat, true, true},
		{"updated_since at the cut, between the comment's edit before it and its edit after it", filtered("tugboat", "updated_since", cut.Time().Format(time.RFC3339Nano)), "comment", tugboat, false, true},
		{"author: the post's author", filtered("beacon", "author", "alice"), "comment", kept, true, true},
		{"author: another author", filtered("beacon", "author", "bob"), "comment", kept, false, false},
		{"stop words and an excluded word that the post's text at the cut does not hold", keywords("the -ferry"), "comment", kept, true, true},
		{"stop words and an excluded word that the post's text at the cut holds", keywords("the -ferry"), "comment", changed, false, true},
	}
	for _, row := range wholeReads {
		now := searchAnswer{SearchResponse: w.searchNow(t, row.query)}
		if found := now.hit(row.kind, row.id) != nil; found != row.now {
			t.Errorf("%s: the present search for %s finds the %s %s: %t, want %t", row.name, row.query.Encode(), row.kind, row.id, found, row.now)
		}
	}

	w.fill(t, cut)

	for word := range present {
		at := w.searchAt(t, keywords(word), cut)
		if len(at.Results) != 0 || at.Total != 0 {
			t.Errorf("the search at the cut for %q, which only text written after the cut holds, answers %+v", word, at.Results)
		}
	}

	found := []struct {
		word, kind, id string
		later          []string
	}{
		{"lagoon", "issue", w.issue, []string{"estuary"}},
		{"ferry", "comment", changed, []string{"hovercraft", "dusk"}},
		{"beacon", "comment", kept, nil},
		{"sextant", "ask", ask, []string{"quadrant"}},
		{"almanac", "document", notes.ID, []string{"gazetteer"}},
	}
	for _, row := range found {
		at := w.searchAt(t, keywords(row.word), cut)
		hit := at.hit(row.kind, row.id)
		if hit == nil {
			t.Errorf("the search at the cut for %q misses the %s %s, whose text at the cut holds it: %+v", row.word, row.kind, row.id, at.Results)
			continue
		}
		if !strings.Contains(hit.Snippet, "<mark>") {
			t.Errorf("the %s %s found for %q at the cut has the snippet %q, which marks no word", row.kind, row.id, row.word, hit.Snippet)
		}
		for _, later := range row.later {
			requireNoWord(t, at, later, "the search at the cut for "+row.word)
		}
	}
	if gone := w.searchAt(t, keywords("ferry"), cut); gone.Total == 0 {
		t.Errorf("the comment's old word answers %d hits at the cut; the cut must answer one", gone.Total)
	}
	for _, row := range wholeReads {
		if found := w.searchAt(t, row.query, cut).hit(row.kind, row.id) != nil; found != row.atCut {
			t.Errorf("%s: the search at the cut for %s finds the %s %s: %t, want %t", row.name, row.query.Encode(), row.kind, row.id, found, row.atCut)
		}
	}
}

// A later cut proves that the changed text and late embedding, rather than their vectors, keep
// these message windows out of the earlier cut. "rope" also checks that the changed message keeps
// its keyword rank without a meaning contribution.
func TestAPastTimeMeaningSearchSkipsAnItemChangedSinceTheCut(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASME", "Rig the schooner", "The rigging plan.")
	w.embedder.vectors["rope"] = queryVector()
	unchanged := w.message(t, "The keel needs fresh varnish.")
	changed := w.message(t, "The mast needs new rope.")
	w.embedPost(t, "message", unchanged, angledVector(0.9, 2))
	w.embedPost(t, "message", changed, angledVector(0.85, 3))
	processAllPending(t, w.database, w.embedder)
	late := w.message(t, "The hull needs caulking.")
	w.embedPost(t, "message", late, angledVector(0.8, 4))
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())

	// The edit leaves the old windows until the block-index tick; the late window is embedded now.
	w.edit(t, "/api/v1/messages/"+changed, "The mast needs new rope and tar.")
	processAllPending(t, w.database, w.embedder)
	later := w.cut(t)
	w.fill(t, later)

	after := w.searchAt(t, meaning(searchAtCutQuery), later)
	for _, id := range []string{unchanged, changed, late} {
		if after.hit("message", id) == nil {
			t.Fatalf("the meaning search at the later cut misses the message %s: %+v", id, after.Results)
		}
	}
	laterRope := w.searchAt(t, meaning("rope"), later)
	laterKeywords := w.searchAt(t, keywords("rope"), later)
	if laterRope.hit("message", changed) == nil || laterKeywords.hit("message", changed) == nil ||
		laterRope.hit("message", changed).Rank <= laterKeywords.hit("message", changed).Rank {
		t.Fatalf("at the later cut the edited message's window does not add to its rank for \"rope\": %+v, %+v", laterRope.Results, laterKeywords.Results)
	}

	at := w.searchAt(t, meaning(searchAtCutQuery), cut)
	if at.Degraded != "" {
		t.Fatalf("the search at the cut is degraded (%s): its meaning arms did not run", at.Degraded)
	}
	if at.hit("message", unchanged) == nil {
		t.Errorf("the meaning search at the cut misses the message the cut left alone: %+v", at.Results)
	}
	if at.hit("message", changed) != nil {
		t.Errorf("the meaning search at the cut finds the message edited after the cut by its window")
	}
	if at.hit("message", late) != nil {
		t.Errorf("the meaning search at the cut finds the message whose window was embedded after the cut")
	}

	atRope := w.searchAt(t, meaning("rope"), cut)
	atKeywords := w.searchAt(t, keywords("rope"), cut)
	byMeaning, byKeyword := atRope.hit("message", changed), atKeywords.hit("message", changed)
	switch {
	case byMeaning == nil || byKeyword == nil:
		t.Errorf("the search at the cut for \"rope\" misses the message whose words held it then: %+v, %+v", atRope.Results, atKeywords.Results)
	case byMeaning.Rank != byKeyword.Rank:
		t.Errorf("the edited message ranks %v at the cut with its meaning arms and %v with its keywords alone: its window counted", byMeaning.Rank, byKeyword.Rank)
	}
	if atRope.hit("message", unchanged) == nil {
		t.Errorf("the search at the cut for \"rope\" misses the message the cut left alone, which its window finds")
	}
	if atRope.hit("message", late) != nil {
		t.Errorf("the search at the cut for \"rope\" finds the message whose window was embedded after the cut")
	}
}

// The reserved windows crowd the ask and message limits for their author but not for another
// reader. A depth of one gives the issue arm the same control without thousands of issues.
// Emptying each hidden-node set must crowd the targets out for the other reader too; main's
// per-window probes must fail the hidden-set index check in both project scopes.
func TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const project = "ASVI"
	const reservedNearest, reservedPast = 2, 3
	statements := &statementCounter{}
	// The test reads its searches' answers and statements, not their speed, so the meaning statement's
	// 9 s share of the bound at a cut is a product bound it does not mean to race: it takes a value
	// past any run.
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, cutStatementBound: pastTheRun}, project, "Rig the schooner", "The rigging plan.")
	issue := func(title, spec string) string {
		return asOfIssue(t, w.handler, map[string]any{"project": project, "title": title, "spec": spec}).Key
	}
	// An arm with no filler is not crowded: the issue arm.
	type arm struct{ kind, filler, reserved, target string }
	arms := []arm{
		{"message", w.message(t, "The hold is dry."), w.message(t, "The anchor chain is rusted."), w.message(t, "The sails are mended.")},
		{"ask", createSearchAsk(t, w.handler, w.issue, "Is the bilge pumped?"), createSearchAsk(t, w.handler, w.issue, "Is the rudder sound?"),
			createSearchAsk(t, w.handler, w.issue, "Is the bowsprit braced?")},
		{"issue", "", issue("Caulk the hull", "The caulking plan."), issue("Tar the shrouds", "The tarring plan.")},
	}
	w.settle(t)
	windowOwedOwners(t, w.served.deps)
	for index, items := range arms {
		embedAt := func(id string, similarity float64, axis int) {
			embedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds[items.kind], cutItem{kind: items.kind, id: id}.owner(),
				angledVector(similarity, axis))
		}
		reserved := 0.5
		if items.filler != "" {
			embedAt(items.filler, 0.5, 2+3*index)
		} else {
			// The reserved issue's one window stands where the crowd of a crowded arm's reserved
			// item does, nearer than its target.
			reserved = 0.9
		}
		embedAt(items.reserved, reserved, 3+3*index)
		embedAt(items.target, 0.7, 4+3*index)
	}
	processAllPending(t, w.database, w.embedder)
	w.settle(t)
	for index, items := range arms {
		reserveForItsAuthor(t, w.database, items.kind, items.reserved)
		crowd := func(item string, rows int, similarity float64) {
			crowdOneItemsWindows(t, w.database, w.embedder, items.kind, cutItem{kind: items.kind, id: item}.owner(), project, rows,
				angledVector(similarity, 1+20*index))
		}
		if items.filler != "" {
			crowd(items.filler, searchWindowCandidates-reservedNearest, 0.95)
			crowd(items.reserved, reservedNearest+reservedPast, 0.9)
		}
	}
	recordEmbeddingProjectKeyFill(t, w.database, true)
	cut := w.cut(t)
	w.fill(t, cut)
	for _, reader := range []string{"alice", "bob"} {
		at := w.searchAtAs(t, meaning(searchAtCutQuery), cut, reader)
		if at.Degraded != "" {
			t.Fatalf("the search at the cut as %s is degraded (%s): its meaning arms did not run", reader, at.Degraded)
		}
		for _, items := range arms {
			if found := at.hit(items.kind, items.reserved) != nil; found != (reader == "alice") {
				t.Errorf("the search at the cut as %s finds the reserved %s: %t", reader, items.kind, found)
			}
			want := reader == "bob" || items.filler == ""
			if found := at.hit(items.kind, items.target) != nil; found != want {
				t.Errorf("the search at the cut as %s finds the %s past the hidden windows: %t, want %t", reader, items.kind, found, want)
			}
		}
	}

	// The meaning statements the searches of every project and of one project at the cut send.
	sent := map[meaningProjectScope]explaintest.Statement{}
	for scope, query := range map[meaningProjectScope]url.Values{
		meaningEveryProject: meaning(searchAtCutQuery),
		meaningOneProject:   {"q": {searchAtCutQuery}, "project": {project}},
	} {
		sent[scope] = cutReadsMeaningStatement(t, statements, w.handler, "/api/v1/search/results?"+query.Encode(), cut)
	}
	every := sent[meaningEveryProject]
	if depth, _ := every.Args[cutArgDepth].(int); depth != contracts.SearchKindDepth {
		t.Fatalf("the meaning statement takes $%d as %#v, want the depth %d", cutArgDepth+1, every.Args[cutArgDepth], contracts.SearchKindDepth)
	}
	// Each set of hidden nodes of a kind opens its where clause with the same test of the kind
	// (searchAsOfHiddenNode), which the control plants on. A set the control did not empty would
	// still refuse the reserved item's windows.
	sets := map[string]int{"issue": 1, "ask": 2, "message": 2}
	emptied := every.SQL
	for _, items := range arms {
		kind := items.kind
		set := "where item_node.kind = '" + kind + "'"
		if held := strings.Count(emptied, set); held != sets[items.kind] {
			t.Fatalf("the meaning statement holds %d sets of the %s nodes (%q), want %d, the sets its %s arm tests: the control plants on each", held, kind, set, sets[items.kind], items.kind)
		}
		emptied = strings.ReplaceAll(emptied, set, "where false and item_node.kind = '"+kind+"'")
	}
	for _, depth := range []int{contracts.SearchKindDepth, 1} {
		for _, side := range []struct {
			reader, name, sql string
			reserved, target  bool
		}{
			{"alice", "the meaning statement the search at the cut sent", every.SQL, true, false},
			{"bob", "the meaning statement the search at the cut sent", every.SQL, false, true},
			{"bob", "the same statement with the set of each arm's kind made empty", emptied, false, false},
		} {
			args := slices.Clone(every.Args)
			args[cutArgDepth] = depth
			// The acting credential, which the caller's viewer and the snippet-origin flag and cut
			// follow (searchMeaningQueryArguments).
			args[searchMeaningSeenParam-1] = refs.VisibilityArg(model.Actor{Kind: "user", ID: side.reader})
			run := searchAnswer{SearchResponse: cutReadResponse(t, w.database, explaintest.Statement{SQL: side.sql, Args: args}, 0)}
			for _, items := range arms {
				if crowded := items.filler != ""; crowded != (depth == contracts.SearchKindDepth) {
					continue
				}
				if found := run.hit(items.kind, items.reserved) != nil; found != side.reserved {
					t.Errorf("%s, run as %s at a depth of %d, finds the reserved %s: %t, want %t", side.name, side.reader, depth, items.kind, found, side.reserved)
				}
				if found := run.hit(items.kind, items.target) != nil; found != side.target {
					t.Errorf("%s, run as %s at a depth of %d, finds the %s past the hidden windows: %t, want %t", side.name, side.reader, depth, items.kind, found, side.target)
				}
			}
		}
	}

	// A deployment's graph_nodes holds a node for every item of each kind, nearly all of them
	// 'project', where the fixture holds a few of each kind, which any index of the table reads
	// alike. So the test writes searchWindowCandidates visible nodes of each kind, and the plans
	// below say which read the set's query lets the planner take, not which read a few rows cost
	// least by.
	if _, err := w.database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select k.kind, 'visible-' || n, k.kind, 'project', 'live', now(), '{"kind":"user","id":"carol"}'::jsonb, 0
		  from unnest(array['issue', 'artifact', 'comment', 'ask', 'message']) k(kind), generate_series(1, $1) n`,
		searchWindowCandidates); err != nil {
		t.Fatalf("write the visible nodes of each kind: %v", err)
	}
	if _, err := w.database.Pool.Exec(t.Context(), "analyze graph_nodes"); err != nil {
		t.Fatalf("analyze graph_nodes: %v", err)
	}
	for _, scope := range []struct {
		name  string
		scope meaningProjectScope
	}{{"every project", meaningEveryProject}, {"one project", meaningOneProject}} {
		_, head := cutHiddenSetReads(t, w.database, sent[scope.scope], "the statement of a search of "+scope.name+" at the cut")
		for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
			for _, problem := range head[kind] {
				t.Error(problem)
			}
		}
		mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, scope.scope), cut)
		if err != nil {
			t.Fatalf("bind main's statement of a search of %s to the cut: %v", scope.name, err)
		}
		what := "main's statement of a search of " + scope.name + " at the cut"
		// Main's statement takes the head's arguments up to the vector arms' reach, which it reads none of.
		mainArgs := sent[scope.scope].Args[:searchAsOfVectorsFirst-1]
		plan, main := cutHiddenSetReads(t, w.database, explaintest.Statement{SQL: mainSQL, Args: mainArgs}, what)
		for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
			explaintest.RequireControlFails(t, what, "its "+kind+" arm, which probes graph_nodes by its primary key (refs.VisibleKind)",
				"a read of the set through "+hiddenNodesIndex+" from that probe", plan, func(tb testing.TB) {
					for _, problem := range main[kind] {
						tb.Errorf("%s", problem)
					}
				})
		}
	}
}

// An issue search at a cut that names one project finds that project's issue and not a nearer one
// of another project its reader may also read, which the search of every project finds. A set
// that ranks issues but neither asks nor messages runs one meaning text for a search of every
// project and of one (TestEverySearchStatementAtACutRunsInsideItsBoundedTransaction counts it
// so): its issue arm reads the projects each arm's arrays name, the walked and the exact ones
// (meaningVectorParams), so the statement the scoped search sends names the project alone in
// them.
//
// Control: that statement run with the project dropped from every arm's arrays no longer finds
// the project's issue, so the arrays bound what the scoped read reads.
func TestAnIssueSearchAtACutOfOneProjectReadsThatProjectAlone(t *testing.T) {
	t.Parallel()
	const project, other = "ISCA", "ISCB"
	statements := &statementCounter{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: statements, cutStatementBound: pastTheRun}, project, "Rig the schooner", "The rigging plan.")
	near := createInteractionIssue(t, w.handler, other, "Caulk the hull", "The caulking plan.").Key
	w.settle(t)
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["issue"], w.issue, angledVector(0.7, 3))
	embedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["issue"], near, angledVector(0.9, 4))
	processAllPending(t, w.database, w.embedder)
	recordEmbeddingProjectKeyFill(t, w.database, true)
	cut := w.cut(t)
	w.fill(t, cut)

	issues := func(scope url.Values) url.Values {
		scope["q"], scope["kind"] = []string{searchAtCutQuery}, []string{"issue"}
		return scope
	}
	if every := w.searchAt(t, issues(url.Values{}), cut); every.hit("issue", w.issue) == nil || every.hit("issue", near) == nil {
		t.Fatalf("the issue search of every project at the cut misses %s or %s: %+v", w.issue, near, every.Results)
	}
	if scoped := w.searchAt(t, issues(url.Values{"project": {project}}), cut); scoped.hit("issue", w.issue) == nil || scoped.hit("issue", near) != nil {
		t.Errorf("the issue search of %s at the cut answers %+v, want %s and not %s of %s", project, scoped.Results, w.issue, near, other)
	}
	sent := searchStatementSent(t, statements, w.handler,
		withAsOf(t, "/api/v1/search/results?"+issues(url.Values{"project": {project}}).Encode(), cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_issue_candidates") }, cutRoutedPageCheck(0))
	reach := len(sent.Args) - (2*len(meaningVectorArmKinds) + 1)
	var named []string
	for at := reach; at < len(sent.Args)-1; at++ {
		projects, ok := sent.Args[at].([]string)
		if !ok {
			t.Fatalf("the statement's argument $%d is %#v, want an arm's array of projects", at+1, sent.Args[at])
		}
		named = append(named, projects...)
	}
	if slices.Sort(named); !slices.Equal(slices.Compact(named), []string{project}) {
		t.Fatalf("the arms' arrays of the issue search of %s at the cut name %v, want %s alone", project, named, project)
	}
	run := func(args []any) searchAnswer {
		return searchAnswer{SearchResponse: cutReadResponse(t, w.database, explaintest.Statement{SQL: sent.SQL, Args: args}, 0)}
	}
	if read := run(sent.Args); read.hit("issue", w.issue) == nil || read.hit("issue", near) != nil {
		t.Errorf("the statement the issue search of %s at the cut sent answers %+v, want %s and not %s", project, read.Results, w.issue, near)
	}
	dropped := slices.Clone(sent.Args)
	for at := reach; at < len(dropped)-1; at++ {
		dropped[at] = slices.DeleteFunc(slices.Clone(dropped[at].([]string)), func(name string) bool { return name == project })
	}
	if read := run(dropped); read.hit("issue", w.issue) != nil {
		t.Errorf("the statement with %s dropped from every arm's arrays still finds %s: %+v, so the arrays do not bound the scoped read",
			project, w.issue, read.Results)
	}
}

// hiddenNodesIndex is the partial index of the graph_nodes rows refs.VisibleKind can refuse
// (migration 20261207023303), which each set of hidden nodes of a meaning arm at a cut reads
// (searchAsOfHiddenNode).
const hiddenNodesIndex = "graph_nodes_hidden"

// cutHiddenSetReads plans statement, a meaning statement of a search at a cut, under the meaning
// scan's settings with sequential scans off, as every plan test of this package reads its plan
// (explainSearch), and answers the plan and, for each meaning arm by its kind (meaningArms), each
// read of graph_nodes in the arm that is not through hiddenNodesIndex, one phrase each that names
// the arm, the read and what (the statement), or a phrase that the arm reads no graph_nodes at
// all. An arm at a cut reads graph_nodes for its sets of hidden nodes alone (searchAsOfHiddenNode),
// and every such read in the arm is judged.
// A Bitmap Heap Scan is judged by the Bitmap Index Scans under it, which name the index it reads.
func cutHiddenSetReads(t *testing.T, database *store.Store, statement explaintest.Statement, what string) (json.RawMessage, map[string][]string) {
	t.Helper()
	plan := explainSearch(t, database, statement, append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off"), "costs off", what, 1)
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the plan of %s holds no kinds union:\n%s", what, explaintest.Outline(t, plan))
	}
	problems := map[string][]string{}
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		nodes, planned := arms[searchMeaningArmKinds[kind]]
		if !planned {
			t.Fatalf("the plan of %s holds no %s arm:\n%s", what, kind, explaintest.Outline(t, plan))
		}
		read := false
		for _, at := range nodes {
			if tree.relationOf(t, at, catalog) != "graph_nodes" {
				continue
			}
			read = true
			if node := tree.nodes[at]; node.Type != "Bitmap Heap Scan" && node.Index != hiddenNodesIndex {
				problems[kind] = append(problems[kind], fmt.Sprintf("the %s arm of %s reads graph_nodes by %s, not through %s", kind, what, node, hiddenNodesIndex))
			}
		}
		if !read {
			problems[kind] = append(problems[kind], fmt.Sprintf("the %s arm of %s reads no graph_nodes, so it tests its items against no set of hidden nodes", kind, what))
		}
	}
	return plan, problems
}

// TestASearchAtACutTheFillHasNotReachedIsRefused (decision 7): a search at a cut the keyword
// table's fill has not reached answers 409 AS_OF_SEARCH_NOT_FILLED, which names the time the fill
// reached in its message and in Dispatch-As-Of-Filled-Through, and no result: on a database whose
// fill has reached no time, it names none; on one whose fill stands before a comment written
// after it, the reach is before that comment, and a cut the fill has reached is answered.
func TestASearchAtACutTheFillHasNotReachedIsRefused(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASNF", "Fill the keyword table", "The fill's notes.")
	w.comment(t, "The lighthouse log, before the fill.")
	before := w.cut(t)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.handler, withAsOf(t, path+"?"+keywords("lighthouse").Encode(), before))
		if through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader); through != "" {
			t.Errorf("%s with no fill names %s %q, want none: the fill has reached no time", path, contracts.DispatchAsOfFilledThroughHeader, through)
		}
		if !strings.Contains(refusal.Body.String(), "no time") {
			t.Errorf("%s with no fill says %s, want that the fill has reached no time", path, refusal.Body.String())
		}
	}

	fillTextVersionsPast(t, w.database, before)
	unfilled := w.comment(t, "The lighthouse log, after the fill.")
	w.settle(t)
	var written time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `
		select created_at from events where type = 'comment.created' and payload->>'id' = $1`, unfilled).Scan(&written); err != nil {
		t.Fatalf("read the comment's event: %v", err)
	}
	cut := databaseCut(t, w.database)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.handler, withAsOf(t, path+"?"+keywords("lighthouse").Encode(), cut))
		through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader)
		reach, err := time.Parse(time.RFC3339Nano, through)
		if err != nil || !reach.Before(written) || !reach.Before(cut.Time()) {
			t.Fatalf("%s names %s %q, want a time before the unfilled comment's event at %s and the cut %s",
				path, contracts.DispatchAsOfFilledThroughHeader, through, written.Format(time.RFC3339Nano), cut)
		}
		if !strings.Contains(refusal.Body.String(), through) {
			t.Errorf("%s refuses with %s, which does not name the reach %s", path, refusal.Body.String(), through)
		}
	}
	// The refusal is the fill's: a cut it has reached is answered.
	if at := w.searchAt(t, keywords("lighthouse"), before); at.Total != 1 {
		t.Errorf("the search at a cut the fill reached answers %d results, want the comment written before it", at.Total)
	}
}

// requireNotFilled reads target as alice and fails the test unless it answers 409
// AS_OF_SEARCH_NOT_FILLED with no result.
func requireNotFilled(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	var refusal struct {
		Code    string          `json:"code"`
		Results json.RawMessage `json:"results"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusConflict || refusal.Code != contracts.DispatchAsOfSearchNotFilled || refusal.Results != nil {
		t.Fatalf("GET %s: status=%d body=%s, want 409 %s and no result", target, response.Code, response.Body.String(), contracts.DispatchAsOfSearchNotFilled)
	}
	return response
}

// The pre-delete searches distinguish removal from a fixture that never matched: keywords find
// both posts, and the retained message meaning arm finds the message without matching words.
func TestAPastTimeSearchFindsNoPostDeletedAfterTheCut(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASDL", "Count the shorebirds", "The count's notes.")
	comment := w.comment(t, "A note on the zebrafinch survey.")
	message := w.message(t, "The kingfisher count is due.")
	w.embedPost(t, "comment", comment, angledVector(0.9, 2))
	w.embedPost(t, "message", message, angledVector(0.85, 3))
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	w.fill(t, cut)
	then := map[string]searchAnswer{}
	for _, q := range []url.Values{keywords("zebrafinch"), keywords("kingfisher"), meaning(searchAtCutQuery)} {
		then[q.Encode()] = w.searchAt(t, q, cut)
	}
	if then[keywords("zebrafinch").Encode()].hit("comment", comment) == nil || then[keywords("kingfisher").Encode()].hit("message", message) == nil ||
		then[meaning(searchAtCutQuery).Encode()].hit("message", message) == nil {
		t.Fatalf("the search at the cut, read before the deletes, misses a post it must find: %+v", then)
	}
	awaitDatabasePast(t, w.database, cut.Time())

	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice")
	asOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
	w.fill(t, cut)
	var deletes int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from search_text_versions where body = '' and id = any($1)`, []string{comment, message}).Scan(&deletes); err != nil {
		t.Fatalf("read the deletes' versions: %v", err)
	}
	if deletes != 2 {
		t.Fatalf("the fill wrote %d versions of the deletes, want one of each", deletes)
	}

	for _, q := range []url.Values{keywords("zebrafinch"), keywords("kingfisher"), meaning(searchAtCutQuery), meaning("zebrafinch kingfisher")} {
		at := w.searchAt(t, q, cut)
		if at.hit("comment", comment) != nil || at.hit("message", message) != nil {
			t.Errorf("the search at the cut for %q finds a post deleted after the cut: %+v", q.Get("q"), at.Results)
		}
		requireNoWord(t, at, "zebrafinch", "the search at the cut for "+q.Get("q"))
		requireNoWord(t, at, "kingfisher", "the search at the cut for "+q.Get("q"))
	}
}

// TestAPastTimeSearchFindsAnEditedMessageByItsTextThen: an issue message edited before the cut and
// again after it is found at the cut by the text it had then, and never by the text before or
// after. The edit before the cut is longer than an event carries whole, with a word past what its
// event holds, so the fill reads that body whole from the message's body history.
func TestAPastTimeSearchFindsAnEditedMessageByItsTextThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASEM", "Count the waders", "The count's notes.")
	message := w.message(t, "The tern count is due.")
	paragraph := strings.Repeat("shoreline ", 2000)
	long := "The plover count is due.\n\n" + paragraph + "\n\n" + paragraph + "\n\nThe avocet count closes it."
	if eventBody, truncated := model.EventBody(long); !truncated || strings.Contains(eventBody, "avocet") {
		t.Fatalf("the edit before the cut rides whole in its event; the test needs one whose last word the event cuts")
	}
	w.edit(t, "/api/v1/messages/"+message, long)
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/messages/"+message, "The curlew count is due.")
	w.settle(t)
	if now := (searchAnswer{SearchResponse: w.searchNow(t, keywords("curlew"))}); now.hit("message", message) == nil {
		t.Fatalf("the present search for \"curlew\" misses the message edited after the cut")
	}
	w.fill(t, cut)

	for _, word := range []string{"plover", "avocet"} {
		at := w.searchAt(t, keywords(word), cut)
		hit := at.hit("message", message)
		if hit == nil {
			t.Errorf("the search at the cut for %q misses the message, whose text at the cut holds it: %+v", word, at.Results)
			continue
		}
		requireNoWord(t, at, "curlew", "the search at the cut for "+word)
		requireNoWord(t, at, "tern", "the search at the cut for "+word)
	}
	for _, word := range []string{"tern", "curlew"} {
		if at := w.searchAt(t, keywords(word), cut); at.hit("message", message) != nil {
			t.Errorf("the search at the cut for %q finds the message, whose text at the cut does not hold it", word)
		}
	}
}

// Equal search vectors do not prove equal historical text: case and punctuation changes must
// reject a message's old window, while its historical keyword hit keeps the original snippet.
func TestAnEditOfCaseOrPunctuationAloneIsAChangeForMeaningSearch(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASCP", "Rig the schooner", "The rigging plan.")
	message := w.message(t, "The keel needs fresh varnish")
	w.embedPost(t, "message", message, angledVector(0.9, 2))
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/messages/"+message, "the keel needs fresh varnish!")
	later := w.cut(t)
	w.fill(t, later)
	if after := w.searchAt(t, meaning(searchAtCutQuery), later); after.hit("message", message) == nil {
		t.Fatalf("the meaning search at a cut after the edit misses the message by its window: %+v", after.Results)
	}

	var sameVector, embeddedBefore bool
	if err := w.database.Pool.QueryRow(t.Context(), `
		select (select m.search from messages m where m.id = $1::text::uuid)
		         = (select v.search from search_text_versions v where v.kind = 'message' and v.id = $1::text order by v.event_seq limit 1),
		       (select bool_and(e.embedded_at <= $2) from embeddings e where e.kind = 'message_block' and split_part(e.id, '#', 1) = 'message/' || $1::text)`,
		message, cut.Time()).Scan(&sameVector, &embeddedBefore); err != nil {
		t.Fatalf("read the message's vector and windows: %v", err)
	}
	if !sameVector || !embeddedBefore {
		t.Fatalf("the edit changed the message's vector (%t the same) or its windows' embedding time (%t before the cut): the test needs neither", sameVector, embeddedBefore)
	}
	if at := w.searchAt(t, meaning(searchAtCutQuery), cut); at.hit("message", message) != nil {
		t.Errorf("the meaning search at the cut finds the message whose case and punctuation changed after the cut")
	}
	at := w.searchAt(t, keywords("varnish"), cut)
	if hit := at.hit("message", message); hit == nil || strings.Contains(hit.Snippet, "!") {
		t.Errorf("the keyword search at the cut finds the message as %+v, want it by its words with its text at the cut", hit)
	}
}

// TestAPastTimeSearchANDsItsWords (D2): a search at a cut ANDs the query's words. A query of two
// words that matched nothing at the cut, while text at the cut holds one of them and text written
// after the cut the other, answers no result at the cut, by keyword and by meaning. The same query
// searched before the cut was read finds the text that holds the one word, since a search of the
// present ranks by BM25 and any word may match, so a build that runs the present's statements at
// the cut answers a result.
func TestAPastTimeSearchANDsItsWords(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASBR", "Keep the light", "The keeper's notes.")
	held := w.comment(t, "The lighthouse keeps its log.")
	cut := w.cut(t)
	thenAnswer := w.searchNow(t, keywords("lighthouse marmalade"))
	if (searchAnswer{SearchResponse: thenAnswer}).hit("comment", held) == nil {
		t.Fatalf("the search of the present before the cut answers %+v, want the comment that holds one word of the query", thenAnswer.Results)
	}
	awaitDatabasePast(t, w.database, cut.Time())
	w.comment(t, "A marmalade jar on the windowsill.")
	w.fill(t, cut)

	for _, q := range []url.Values{keywords("lighthouse marmalade"), meaning("lighthouse marmalade")} {
		at := w.searchAt(t, q, cut)
		if len(at.Results) != 0 || at.Total != 0 || at.Reachable != 0 {
			t.Errorf("the search at the cut for %q answers %+v (total %d): a query that matched nothing at the cut answers no result", q.Encode(), at.Results, at.Total)
		}
	}
}

// TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone holds the answer the
// architect accepted for one shape of ask (dispatch://INFRA-7302, "Rulings on the implementer's
// report of 20:36Z"): an ask whose issue is of project A and did not exist at the cut, with its
// typed block in a document of project B. No route writes that shape; cmd/dispatch-seed does (its
// planAsks and planDocuments). At the cut the ask is of B, its document's project, since its issue
// did not exist then (searchAsOfAskProject), but its copy in meaning_vectors lies in A's partition,
// its present issue's (meaning_vectors_owner), so a search of B at the cut, which reads B's
// partition alone, does not find it, as main's statement of one project, whose walk read the
// windows of B alone, did not (searchAsOfAskWindowProject). A search of every project reads A's
// partition and finds it. A search of A reads A's partition and drops it, since it is not of A at
// the cut.
func TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const home, other = "SEEA", "SEEB"
	w := newSearchAtCutWorld(t, home, "Rig the schooner", "The rigging plan.")
	createSuggestionProject(t, w.handler, other)
	document := createProjectDocument(t, w.handler, other, "Seamanship", "# Seamanship\n\nThe watch bill.\n")
	ask := createSearchAsk(t, w.handler, w.issue, "Is the bowsprit braced?")
	seedExec(t, w.database, "the ask's typed block in a document of "+other,
		`update public.asks set block_artifact_id = $1, block_id = 'seeded-block' where id = $2`, document.ID, ask)
	w.settle(t)
	embedWindowsAs(t, w.database, w.embedder, "ask_part", cutItem{kind: "ask", id: ask}.owner(), angledVector(0.9, 3))
	processAllPending(t, w.database, w.embedder)
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	var partition string
	if err := w.database.Pool.QueryRow(ctx, `select project_key from public.meaning_vectors where kind = 'ask_part' and owner_id = $1 limit 1`, ask).Scan(&partition); err != nil || partition != home {
		t.Fatalf("the ask's copy lies in the partition of %q (%v), want %s's, its issue's", partition, err, home)
	}
	recordEmbeddingProjectKeyFill(t, w.database, true)
	cut := w.cut(t)
	w.fill(t, cut)
	// The issue did not exist at the cut: each of its state events, and its present row's last
	// change, after it.
	after := cut.Time().Add(time.Minute)
	seedExec(t, w.database, "the issue's state events after the cut",
		`update public.events set created_at = $1 where issue_key = $2 and type like 'issue.%'`, after, w.issue)
	seedExec(t, w.database, "the issue's present row changed after the cut",
		`update public.issues set updated_at = $1 where key = $2`, after, w.issue)

	for _, search := range []struct {
		name, project string
		found         bool
	}{{"a search of " + other, other, false}, {"a search of every project", "", true}, {"a search of " + home, home, false}} {
		query := meaning(searchAtCutQuery)
		if search.project != "" {
			query.Set("project", search.project)
		}
		at := w.searchAt(t, query, cut)
		if at.Degraded != "" {
			t.Fatalf("%s at the cut is degraded (%s): its meaning arms did not run", search.name, at.Degraded)
		}
		if found := at.hit("ask", ask) != nil; found != search.found {
			t.Errorf("%s at the cut finds the seeded ask: %t, want %t", search.name, found, search.found)
		}
	}
	parameters := searchParameters{text: searchAtCutQuery, project: other, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, meaningOneProject), cut)
	if err != nil {
		t.Fatalf("bind main's statement of one project to the cut: %v", err)
	}
	main := searchAnswer{SearchResponse: cutReadResponse(t, w.database, explaintest.Statement{SQL: mainSQL,
		Args: searchMeaningQueryArguments(asof.WithCut(ctx, cut), parameters, queryVector(), w.embedder.Identity())}, 0)}
	if main.hit("ask", ask) != nil {
		t.Errorf("main's statement of a search of %s at the cut finds the seeded ask, want it missed as the head misses it", other)
	}
}
