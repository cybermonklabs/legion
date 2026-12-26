package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const searchAtCutQuery = "wibbleflorp"

func fillTextVersions(t *testing.T, database *store.Store) {
	t.Helper()
	defer cutPhaseBegin(t, "keyword_fill_paced", false).end()
	if err := textversions.FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
}

const asOfReachMargin = 50 * time.Millisecond

func fillTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	fillTextVersionsPastWith(t, database, cut, func() { fillTextVersions(t, database) })
}

func fillOfflineTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	fillTextVersionsPastWith(t, database, cut, func() {
		defer cutPhaseBegin(t, "keyword_fill_offline", false).end()
		if err := textversions.FillToHorizonUnpaced(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
	})
}

func fillTextVersionsPastWith(t *testing.T, database *store.Store, cut asof.Cut, fill func()) {
	t.Helper()
	defer cutPhaseBegin(t, "keyword_fill_and_reach", false).end()
	wait := cutPhaseBegin(t, "keyword_reach_clock_wait", false)
	awaitDatabasePast(t, database, cut.Time().Add(cmp.Or(database.TextVersionsReachMargin, time.Second)))
	wait.end()
	testwait.Until(t, "the keyword table's fill to store a reach at or past the cut "+cut.String()+" (the reach it stored)", func() (string, bool) {
		fill()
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

type searchAtCutWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
	embedder *fakeEmbedder
	issue    string
	spec     string
}

func newSearchAtCutWorld(t *testing.T, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	return newSearchAtCutWorldWith(t, testServerOptions{}, project, title, spec)
}

func newSearchAtCutWorldWith(t *testing.T, options testServerOptions, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: queryVector()}}
	options.embedder = embedder
	handler, database, _, served := newRegisteredTestServer(t, options)
	database.TextVersionsReachMargin = asOfReachMargin
	issue := createInteractionIssue(t, handler, project, title, spec)
	return &searchAtCutWorld{handler: handler, database: database, served: served, embedder: embedder, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

func (w *searchAtCutWorld) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
}

func (w *searchAtCutWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	w.settle(t)
	return databaseCut(t, w.database)
}

func (w *searchAtCutWorld) fill(t *testing.T, cut asof.Cut) {
	t.Helper()
	w.settle(t)
	fillTextVersionsPast(t, w.database, cut)
}

func (w *searchAtCutWorld) comment(t *testing.T, body string) string {
	t.Helper()
	return decodeBody[model.Comment](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments",
		map[string]any{"body": body}, "alice")).ID
}

func (w *searchAtCutWorld) message(t *testing.T, body string) string {
	t.Helper()
	return decodeBody[model.Message](t, asOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages",
		map[string]any{"body": body}, "alice")).ID
}

func (w *searchAtCutWorld) edit(t *testing.T, path, body string) {
	t.Helper()
	asOfWrite(t, w.handler, http.MethodPatch, path, map[string]any{"body": body}, "alice")
}

func (w *searchAtCutWorld) embedPost(t *testing.T, kind, id string, vector []float32) {
	t.Helper()
	embedWindowsAs(t, w.database, w.embedder, kind+"_block", kind+"/"+id, vector)
}

type searchAnswer struct {
	displaymodel.SearchResponse
	raw    map[string]any
	absent []string
}

func (a searchAnswer) hit(kind, id string) *displaymodel.SearchResult {
	for index := range a.Results {
		if a.Results[index].Kind == kind && a.Results[index].ID == id {
			return &a.Results[index]
		}
	}
	return nil
}

func (w *searchAtCutWorld) searchAt(t *testing.T, query url.Values, cut asof.Cut) searchAnswer {
	t.Helper()
	return w.searchAtAs(t, query, cut, "alice")
}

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

func (w *searchAtCutWorld) searchNow(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	return searchResponseOn(t, w.handler, "/api/v1/search/results", query.Encode())
}

func keywords(q string) url.Values { return url.Values{"q": {q}, "keywords_only": {"true"}} }

func meaning(q string) url.Values { return url.Values{"q": {q}} }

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

func TestAPastTimeKeywordSearchFindsTheTextThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASKW", "Chart the lagoon soundings", "The survey's first notes.")
	kept := w.comment(t, "The beacon tower stands on the point.")
	changed := w.comment(t, "The ferry leaves at dawn.")
	ask := createSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass", "Steel")
	notes := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	tugboat := w.comment(t, "The tugboat idles.")
	var tugboatWritten time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, tugboat).
		Scan(&tugboatWritten); err != nil {
		t.Fatalf("read the tugboat comment's created_at: %v", err)
	}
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
	w.settle(t)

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

func TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const project = "ASVI"
	const reservedNearest, reservedPast = 2, 3
	w := newSearchAtCutWorldWith(t, testServerOptions{cutStatementBound: pastTheRun}, project, "Rig the schooner", "The rigging plan.")
	issue := func(title, spec string) string {
		return asOfIssue(t, w.handler, map[string]any{"project": project, "title": title, "spec": spec}).Key
	}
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
}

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
	}
	if at := w.searchAt(t, keywords("lighthouse"), before); at.Total != 1 {
		t.Errorf("the search at a cut the fill reached answers %d results, want the comment written before it", at.Total)
	}
}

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

type cutPhaseSpan struct {
	t       *testing.T
	id      uint64
	parent  uint64
	test    string
	search  string
	phase   string
	start   time.Time
	coarse  bool
	backend uint32
	outcome string
}

type cutPhaseCounter struct {
	Known bool   `json:"known"`
	Value string `json:"value,omitempty"`
	Error string `json:"unknown,omitempty"`
}

type cutPhaseSnapshot struct {
	StartNS int64                      `json:"start_ns"`
	EndNS   int64                      `json:"end_ns"`
	Values  map[string]cutPhaseCounter `json:"values"`
}

type cutPhaseRecord struct {
	Event     string            `json:"event"`
	PID       int               `json:"pid"`
	Span      uint64            `json:"span"`
	Parent    uint64            `json:"parent"`
	Test      string            `json:"test"`
	Scenario  string            `json:"scenario,omitempty"`
	Reader    string            `json:"reader,omitempty"`
	Search    string            `json:"search,omitempty"`
	Phase     string            `json:"phase"`
	OffsetNS  int64             `json:"offset_ns"`
	StartNS   int64             `json:"start_ns"`
	ElapsedNS int64             `json:"elapsed_ns"`
	Wall      string            `json:"wall"`
	Complete  bool              `json:"complete"`
	Outcome   string            `json:"outcome,omitempty"`
	Backend   uint32            `json:"backend_pid,omitempty"`
	Snapshot  *cutPhaseSnapshot `json:"snapshot,omitempty"`
	File      string            `json:"file,omitempty"`
	Sample    string            `json:"sample,omitempty"`
	Run       int               `json:"run,omitempty"`
}

var cutPhaseEpoch = time.Now()

var cutPhaseState = struct {
	sync.Mutex
	next   uint64
	active map[string][]*cutPhaseSpan
}{active: make(map[string][]*cutPhaseSpan)}

var cutPhaseCgroups = sync.OnceValue(func() map[string]string {
	paths := make(map[string]string)
	groups, groupErr := os.ReadFile("/proc/self/cgroup")
	mounts, mountErr := os.ReadFile("/proc/self/mountinfo")
	if groupErr != nil || mountErr != nil {
		return paths
	}
	for _, group := range strings.Split(string(groups), "\n") {
		parts := strings.SplitN(group, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, mount := range strings.Split(string(mounts), "\n") {
			before, after, ok := strings.Cut(mount, " - ")
			fields, filesystem := strings.Fields(before), strings.Fields(after)
			if !ok || len(fields) < 5 || len(filesystem) < 3 {
				continue
			}
			unified := parts[1] == "" && filesystem[0] == "cgroup2"
			cpu := cutPhaseHasController(parts[1], "cpu") && filesystem[0] == "cgroup" && cutPhaseHasController(filesystem[2], "cpu")
			accounting := cutPhaseHasController(parts[1], "cpuacct") && filesystem[0] == "cgroup" && cutPhaseHasController(filesystem[2], "cpuacct")
			if !unified && !cpu && !accounting {
				continue
			}
			root, member := filepath.Clean(fields[3]), filepath.Clean(parts[2])
			if member != root && root != "/" && !strings.HasPrefix(member, root+"/") {
				continue
			}
			directory := filepath.Join(fields[4], strings.TrimPrefix(strings.TrimPrefix(member, root), "/"))
			if unified || cpu {
				paths["cgroup_cpu_stat"] = filepath.Join(directory, "cpu.stat")
			}
			if unified {
				paths["cgroup_cpu_max"] = filepath.Join(directory, "cpu.max")
				paths["cgroup_cpu_pressure"] = filepath.Join(directory, "cpu.pressure")
			}
			if cpu {
				paths["cgroup_cpu_quota_us"] = filepath.Join(directory, "cpu.cfs_quota_us")
				paths["cgroup_cpu_period_us"] = filepath.Join(directory, "cpu.cfs_period_us")
			}
			if accounting {
				paths["cgroup_cpu_usage_ns"] = filepath.Join(directory, "cpuacct.usage")
			}
		}
	}
	return paths
})

func cutPhaseHasController(controllers, want string) bool {
	for controller := range strings.SplitSeq(controllers, ",") {
		if controller == want {
			return true
		}
	}
	return false
}

func cutPhaseEnabled(name string) bool {
	root, _, _ := strings.Cut(name, "/")
	return root == "TestASearchAtACutKeepsMainsWindowsAndAnswersAfterOneInTwoChanges" ||
		root == "TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCapAfterOneInTwentyChanges"
}

func cutPhaseBegin(t *testing.T, phase string, coarse bool) *cutPhaseSpan {
	return cutPhaseBeginFor(t, t.Name(), phase, coarse, 0)
}

func cutPhaseBeginFor(t *testing.T, name, phase string, coarse bool, backend uint32) *cutPhaseSpan {
	if !cutPhaseEnabled(name) {
		return nil
	}
	span := &cutPhaseSpan{t: t, test: name, phase: phase, start: time.Now(), coarse: coarse, backend: backend}
	var snapshot *cutPhaseSnapshot
	if coarse {
		snapshot = cutPhaseTakeSnapshot(backend)
	}
	cutPhaseState.Lock()
	defer cutPhaseState.Unlock()
	cutPhaseState.next++
	span.id = cutPhaseState.next
	for owner := name; owner != ""; {
		if stack := cutPhaseState.active[owner]; len(stack) > 0 {
			span.search = stack[len(stack)-1].search
			span.parent = stack[len(stack)-1].id
			break
		}
		at := strings.LastIndexByte(owner, '/')
		if at < 0 {
			break
		}
		owner = owner[:at]
	}
	if phase == "search_naming_the_project" {
		span.search = "naming_the_project"
	}
	cutPhaseState.active[name] = append(cutPhaseState.active[name], span)
	record := span.record("start", span.start)
	record.Snapshot = snapshot
	cutPhaseWrite(t, record)
	return span
}

func (span *cutPhaseSpan) end() {
	if span == nil {
		return
	}
	failure := recover()
	now := time.Now()
	var snapshot *cutPhaseSnapshot
	if span.coarse {
		snapshot = cutPhaseTakeSnapshot(span.backend)
	}
	cutPhaseState.Lock()
	stack := cutPhaseState.active[span.test]
	at := len(stack) - 1
	for at >= 0 && stack[at] != span {
		at--
	}
	if at >= 0 {
		for pending := len(stack) - 1; pending > at; pending-- {
			record := stack[pending].record("end", now)
			record.Outcome = "interrupted"
			if span.phase == "reader_full_lifetime" && stack[pending].phase == "reader_synchronous_cleanup" {
				record.Complete, record.Outcome = true, "returned"
				record.Snapshot = snapshot
				if span.t.Failed() {
					record.Outcome = "test_failed"
				}
			}
			cutPhaseWrite(span.t, record)
		}
		record := span.record("end", now)
		record.Complete, record.Outcome = failure == nil, "returned"
		if span.t.Failed() {
			record.Outcome = "test_failed"
		}
		if span.outcome != "" {
			record.Outcome = span.outcome
		}
		if failure != nil {
			record.Complete = false
			record.Outcome = "panic"
		}
		record.Snapshot = snapshot
		cutPhaseWrite(span.t, record)
		cutPhaseState.active[span.test] = stack[:at]
	}
	cutPhaseState.Unlock()
	if failure != nil {
		panic(failure)
	}
}

func (span *cutPhaseSpan) record(event string, now time.Time) cutPhaseRecord {
	record := cutPhaseRecord{Event: event, PID: os.Getpid(), Span: span.id, Parent: span.parent,
		Test: span.test, Phase: span.phase, OffsetNS: now.Sub(cutPhaseEpoch).Nanoseconds(),
		StartNS: span.start.Sub(cutPhaseEpoch).Nanoseconds(), ElapsedNS: now.Sub(span.start).Nanoseconds(),
		Wall: now.UTC().Format(time.RFC3339Nano), Backend: span.backend}
	record.Search = span.search
	parts := strings.Split(span.test, "/")
	if len(parts) > 1 {
		record.Scenario = parts[1]
	}
	if len(parts) > 3 {
		record.Reader = parts[3]
	}
	if len(parts) > 4 {
		record.Search = strings.Join(parts[4:], "/")
	}
	return record
}

func cutPhaseBracketCleanup(t *testing.T) func() {
	return func() {
		if cutPhaseEnabled(t.Name()) {
			t.Cleanup(func() { cutPhaseBegin(t, "reader_synchronous_cleanup", true) })
		}
	}
}

func cutPhaseWrite(t *testing.T, record cutPhaseRecord) {
	line, err := json.Marshal(record)
	if err != nil {
		t.Errorf("encode search phase: %v", err)
		return
	}
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		t.Logf("SEARCH_PHASE %s", line)
		return
	}
	path := filepath.Join(directory, fmt.Sprintf("search-cut-phases-%d.jsonl", os.Getpid()))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Errorf("open search phase ledger: %v", err)
		return
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Errorf("write search phase ledger: %v", err)
	}
}

func cutPhaseReadCounter(path string) cutPhaseCounter {
	value, err := os.ReadFile(path)
	if err != nil {
		return cutPhaseCounter{Error: err.Error()}
	}
	return cutPhaseCounter{Known: true, Value: strings.TrimSpace(string(value))}
}

func cutPhaseProcessCounters(values map[string]cutPhaseCounter, prefix, process string) {
	stat := cutPhaseReadCounter(filepath.Join("/proc", process, "stat"))
	if stat.Error != "" {
		values[prefix+"_stat"] = stat
		return
	}
	open, close := strings.IndexByte(stat.Value, '('), strings.LastIndex(stat.Value, ") ")
	if open < 0 || close <= open {
		values[prefix+"_stat"] = cutPhaseCounter{Error: "unrecognized process stat"}
		return
	}
	fields := strings.Fields(stat.Value[close+2:])
	if len(fields) < 20 {
		values[prefix+"_stat"] = cutPhaseCounter{Error: "short process stat"}
		return
	}
	values[prefix+"_comm"] = cutPhaseCounter{Known: true, Value: stat.Value[open+1 : close]}
	for name, at := range map[string]int{"state": 0, "user_ticks": 11, "system_ticks": 12, "threads": 17, "start_ticks": 19} {
		values[prefix+"_"+name] = cutPhaseCounter{Known: true, Value: fields[at]}
	}
	if prefix == "backend" {
		values["backend_proc_correlation"] = cutPhaseCounter{Error: "PID candidate only; server host and PID namespace are not established"}
		if stat.Value[open+1:close] == "postgres" {
			values["backend_schedstat_cpu_delay_timeslices"] = cutPhaseReadCounter(filepath.Join("/proc", process, "schedstat"))
		} else {
			values["backend_schedstat_cpu_delay_timeslices"] = cutPhaseCounter{Error: "PID candidate is not named postgres"}
		}
	}
}

func cutPhaseTakeSnapshot(backend uint32) *cutPhaseSnapshot {
	snapshot := &cutPhaseSnapshot{StartNS: time.Since(cutPhaseEpoch).Nanoseconds(), Values: make(map[string]cutPhaseCounter)}
	cutPhaseProcessCounters(snapshot.Values, "go_process", "self")
	snapshot.Values["node_cpu_pressure"] = cutPhaseReadCounter("/proc/pressure/cpu")
	paths := cutPhaseCgroups()
	for _, name := range []string{"cgroup_cpu_stat", "cgroup_cpu_max", "cgroup_cpu_pressure", "cgroup_cpu_quota_us", "cgroup_cpu_period_us", "cgroup_cpu_usage_ns"} {
		if path, ok := paths[name]; ok {
			snapshot.Values[name] = cutPhaseReadCounter(path)
			snapshot.Values[name+"_path"] = cutPhaseCounter{Known: true, Value: path}
		} else {
			snapshot.Values[name] = cutPhaseCounter{Error: "counter is not resolved from this process's cgroup mounts"}
		}
	}
	if backend != 0 {
		cutPhaseProcessCounters(snapshot.Values, "backend", strconv.FormatUint(uint64(backend), 10))
	}
	snapshot.EndNS = time.Since(cutPhaseEpoch).Nanoseconds()
	return snapshot
}

func (span *cutPhaseSpan) retainSample(sample string, run int, original []byte) {
	if span == nil {
		return
	}
	cutPhaseState.Lock()
	defer cutPhaseState.Unlock()
	record := span.record("sample", time.Now())
	record.Sample, record.Run = sample, run
	record.Complete = true
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		span.t.Logf("SEARCH_EXPLAIN span=%d sample=%s run=%d original=%s", span.id, sample, run, original)
	} else {
		record.File = fmt.Sprintf("search-cut-explain-%d-%d-%s-%d.json", os.Getpid(), span.id, sample, run)
		if err := os.WriteFile(filepath.Join(directory, record.File), original, 0o644); err != nil {
			span.t.Errorf("retain original search EXPLAIN JSON: %v", err)
			record.Complete = false
			record.Outcome = "write_failed"
		}
	}
	cutPhaseWrite(span.t, record)
}
