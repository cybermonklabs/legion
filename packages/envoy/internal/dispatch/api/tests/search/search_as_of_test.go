//go:build testhooks

package search_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/filltest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const searchAtCutQuery = "wibbleflorp"

func fillOfflineTextVersionsPast(t testing.TB, database *store.Store, cut asof.Cut) {
	t.Helper()
	apitest.FillTextVersionsPastWith(t, database, cut, func() {
		if err := filltest.ToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
	})
}

type searchAtCutWorld struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	embedder *apitest.FakeEmbedder
	issue    string
	spec     string
}

func newSearchAtCutWorld(t *testing.T, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	return newSearchAtCutWorldWith(t, testserver.TestServerOptions{}, project, title, spec)
}

func newSearchAtCutWorldWith(t *testing.T, options testserver.TestServerOptions, project, title, spec string) *searchAtCutWorld {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}}
	options.Embedder = embedder
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	issue := apitest.CreateInteractionIssue(t, handler, project, title, spec)
	return &searchAtCutWorld{handler: handler, database: database, served: served, embedder: embedder, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

func (w *searchAtCutWorld) Settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.served)
	testserver.SafeHorizon(t, w.served)
}

func (w *searchAtCutWorld) Cut(t *testing.T) asof.Cut {
	t.Helper()
	w.Settle(t)
	return apitest.DatabaseCut(t, w.database)
}

func (w *searchAtCutWorld) Fill(t *testing.T, cut asof.Cut) {
	t.Helper()
	w.Settle(t)
	apitest.FillTextVersionsPast(t, w.database, cut)
}

func (w *searchAtCutWorld) Comment(t *testing.T, body string) string {
	t.Helper()
	return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments",
		map[string]any{"body": body}, "alice")).ID
}

func (w *searchAtCutWorld) Message(t *testing.T, body string) string {
	t.Helper()
	return apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages",
		map[string]any{"body": body}, "alice")).ID
}

func (w *searchAtCutWorld) Edit(t *testing.T, path, body string) {
	t.Helper()
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, path, map[string]any{"body": body}, "alice")
}

func (w *searchAtCutWorld) embedPost(t *testing.T, kind, id string, vector []float32) {
	t.Helper()
	apitest.EmbedWindowsAs(t, w.database, w.embedder, kind+"_block", kind+"/"+id, vector)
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
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
	return answerAtCut(t, target, cut, apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, login))
}

func answerAtCut(t *testing.T, target string, cut asof.Cut, response *httptest.ResponseRecorder) searchAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	answer := searchAnswer{SearchResponse: apitest.DecodeBody[displaymodel.SearchResponse](t, response),
		absent: apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))}
	if err := json.Unmarshal(response.Body.Bytes(), &answer.raw); err != nil {
		t.Fatalf("GET %s: decode the answer: %v", target, err)
	}
	return answer
}

func (w *searchAtCutWorld) searchNow(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	return apitest.SearchResponseOn(t, w.handler, "/api/v1/search/results", query.Encode())
}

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

// The pages of a search at a past time hold the hundred comments that its reader may read and that hold
// the word most often, in that order and none beyond, though comments of a private project and
// comments deleted since hold it more often. This does not prove that the ranking keeps exactly a
// hundred: one that keeps more costs time and changes no answer, so no answer can show it.
func TestTheBestHundredCommentsAtACutFillThePages(t *testing.T) {
	t.Parallel()
	const beyond = 6
	w := newSearchAtCutWorld(t, "BORDER", "Keep the light", "The keeper's notes.")
	hidden := apitest.CreateInteractionIssue(t, w.handler, "BORDERH", "Keep the other light", "Other notes.").Key
	body := func(times int) string { return strings.TrimSpace(strings.Repeat("lagoon ", times)) }
	readable := make([]string, contracts.SearchKindDepth+beyond)
	for index := range readable {
		readable[index] = w.Comment(t, body(len(readable)-index))
	}
	for index := range 4 {
		apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/issues/"+hidden+"/comments", map[string]any{"body": body(len(readable) + 10 + index)}, "alice")
	}
	deleted := []string{w.Comment(t, body(len(readable)+1)), w.Comment(t, body(len(readable)+2))}
	testserver.MakeProjectPrivate(t, w.database, *api.ServerDepsForTest(w.served), "BORDERH")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	for _, id := range deleted {
		apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}
	w.Fill(t, cut)
	hold := func(name string, query url.Values) {
		t.Helper()
		var got []string
		for offset := 0; offset <= contracts.SearchKindDepth; offset += searchkit.SearchMaxLimit {
			query.Set("limit", strconv.Itoa(searchkit.SearchMaxLimit))
			query.Set("offset", strconv.Itoa(offset))
			page := w.searchAtAs(t, query, cut, "bob")
			if page.Total != len(readable) || page.Reachable != contracts.SearchKindDepth || page.Degraded != "" {
				t.Errorf("%s: the page at %d counts %d, reaches %d and is degraded %q, want %d, %d and not", name, offset, page.Total, page.Reachable, page.Degraded, len(readable), contracts.SearchKindDepth)
			}
			for _, result := range page.Results {
				got = append(got, result.ID)
			}
		}
		if want := readable[:contracts.SearchKindDepth]; !slices.Equal(got, want) {
			t.Errorf("%s: the pages hold %d comments, want the best %d in order:\n got %v\nwant %v", name, len(got), len(want), got, want)
		}
	}
	hold("by words alone", apitest.Keywords("lagoon"))
	hold("by meaning", meaning("lagoon"))
	hold("by meaning in one project", url.Values{"q": {"lagoon"}, "project": {"BORDER"}})
	*api.ServerSearchBesideWaitForTest(w.served) = apitest.PastTheRun
	hold("by meaning on two connections", meaning("lagoon"))
	testserver.AwaitBackgroundWrites(t, w.served)
	if len(testserver.SearchRecordsWhere(t, w.database, "steps @> $1::jsonb", `[{"name":"second_connection","outcome":"ok"}]`)) == 0 {
		t.Error("no search got a second connection, want one at least for the last pages")
	}
}

// A search at a past time counts no direct post, and no direct post takes the place of a comment in
// its list. One comment of an issue holds the word once. One direct post holds it once too, and as
// many as a list can show of one kind hold it twice, so each of these ranks before the comment.
func TestASearchAtACutCountsNoDirectPost(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "DRCT", "Keep the light", "The keeper's notes.")
	comment := w.Comment(t, "lagoon")
	apitest.SeedExec(t, w.database, "the direct posts and their versions", `
		with posts as (
			insert into comments (author, body, direct_session_id)
			select '{"kind":"user","id":"alice"}', case when n = 0 then 'lagoon' else 'lagoon lagoon' end, $1
			  from generate_series(0, $2::int) n
			returning id, body, created_at
		)
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', id::text, null, 'DRCT', 0, 0, created_at, body, 'event', search_vector('', search_text(body)) from posts`,
		apitest.DirectSession, contracts.SearchKindDepth)
	cut := w.Cut(t)
	w.Fill(t, cut)
	for name, query := range map[string]url.Values{"by words alone": apitest.Keywords("lagoon"), "by meaning": meaning("lagoon")} {
		at := w.searchAt(t, query, cut)
		if at.Total != 1 || len(at.Results) != 1 || at.hit("comment", comment) == nil {
			t.Errorf("%s: the search at the cut counts %d and lists %+v, want the comment %s alone", name, at.Total, at.Results, comment)
		}
	}
}

func TestAPastTimeKeywordSearchFindsTheTextThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASKW", "Chart the lagoon soundings", "The survey's first notes.")
	kept := w.Comment(t, "The beacon tower stands on the point.")
	changed := w.Comment(t, "The ferry leaves at dawn.")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep for the soundings?", "Brass", "Steel")
	notes := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	tugboat := w.Comment(t, "The tugboat idles.")
	windlass := w.Message(t, "The windlass turns for the soundings, and the soundings wait.")
	var tugboatWritten time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, tugboat).
		Scan(&tugboatWritten); err != nil {
		t.Fatalf("read the tugboat comment's created_at: %v", err)
	}
	apitest.AwaitDatabasePast(t, w.database, tugboatWritten.Add(time.Microsecond))
	w.Edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier.")
	var tugboatEdited time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select edited_at from comments where id = $1`, tugboat).
		Scan(&tugboatEdited); err != nil {
		t.Fatalf("read the tugboat comment's edited_at: %v", err)
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"title": "Chart the estuary soundings"}, "alice")
	w.Edit(t, "/api/v1/comments/"+changed, "The hovercraft leaves at dusk.")
	added := w.Comment(t, "The zeppelin arrives on Tuesday.")
	apitest.AnswerSearchAsk(t, w.handler, ask, map[string]any{"text": "Keep the quadrant instead."})
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides and the gazetteer.\n")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"status": "backlog"}, "alice")
	w.Edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier at noon.")
	w.Settle(t)

	present := map[string][2]string{
		"estuary": {"issue", w.issue}, "hovercraft": {"comment", changed}, "zeppelin": {"comment", added},
		"quadrant": {"ask", ask}, "gazetteer": {"document", notes.ID},
	}
	for word, item := range present {
		now := searchAnswer{SearchResponse: w.searchNow(t, apitest.Keywords(word))}
		if now.hit(item[0], item[1]) == nil {
			t.Fatalf("the present search for %q misses the %s %s that holds it now", word, item[0], item[1])
		}
	}
	if presentFerry := w.searchNow(t, apitest.Keywords("ferry")).Total; presentFerry != 0 {
		t.Errorf("the comment's old word answers %d hits at the present; the present must answer none", presentFerry)
	}

	filtered := func(q, filter, value string) url.Values {
		query := apitest.Keywords(q)
		query.Set(filter, value)
		return query
	}
	betweenEdits := tugboatWritten.Add(tugboatEdited.Sub(tugboatWritten) / 2).Format(time.RFC3339Nano)
	type wholeRead struct {
		name       string
		query      url.Values
		kind, id   string
		atCut, now bool
	}
	wholeReads := []wholeRead{
		{"status: the issue's status at the cut", filtered("beacon", "status", "triage"), "comment", kept, true, false},
		{"status: the issue's status after the cut", filtered("beacon", "status", "backlog"), "comment", kept, false, true},
		{"updated_since between the comment's writing and its edit before the cut", filtered("tugboat", "updated_since", betweenEdits), "comment", tugboat, true, true},
		{"updated_since at the cut, between the comment's edit before it and its edit after it", filtered("tugboat", "updated_since", cut.Time().Format(time.RFC3339Nano)), "comment", tugboat, false, true},
		{"author: the post's author", filtered("beacon", "author", "alice"), "comment", kept, true, true},
		{"author: another author", filtered("beacon", "author", "bob"), "comment", kept, false, false},
		{"stop words and an excluded word that the post's text at the cut does not hold", apitest.Keywords("the -ferry"), "comment", kept, true, true},
		{"stop words and an excluded word that the post's text at the cut holds", apitest.Keywords("the -ferry"), "comment", changed, false, true},
	}
	for _, item := range []struct {
		word, kind, id string
		holdsItNow     bool
	}{
		{"lagoon", "issue", w.issue, false}, {"sextant", "ask", ask, true}, {"windlass", "comment", windlass, true},
	} {
		for _, filter := range []struct {
			name, value string
			atCut, now  bool
		}{
			{"status", "triage", true, false}, {"status", "backlog", false, true},
			{"author", "alice", true, true}, {"author", "bob", false, false},
			{"updated_since", cut.Time().Add(-time.Hour).Format(time.RFC3339Nano), true, true},
			{"updated_since", cut.Time().Format(time.RFC3339Nano), false, false},
		} {
			wholeReads = append(wholeReads, wholeRead{"the " + item.kind + " by its " + filter.name, filtered(item.word, filter.name, filter.value),
				item.kind, item.id, filter.atCut, filter.now && item.holdsItNow})
		}
	}
	for _, row := range wholeReads {
		now := searchAnswer{SearchResponse: w.searchNow(t, row.query)}
		if found := now.hit(row.kind, row.id) != nil; found != row.now {
			t.Errorf("%s: the present search for %s finds the %s %s: %t, want %t", row.name, row.query.Encode(), row.kind, row.id, found, row.now)
		}
	}

	w.Fill(t, cut)

	for word := range present {
		at := w.searchAt(t, apitest.Keywords(word), cut)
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
		{"windlass", "comment", windlass, nil},
		{"almanac", "document", notes.ID, []string{"gazetteer"}},
	}
	for _, row := range found {
		at := w.searchAt(t, apitest.Keywords(row.word), cut)
		hit := at.hit(row.kind, row.id)
		if hit == nil {
			t.Errorf("the search at the cut for %q misses the %s %s, whose text at the cut holds it: %+v", row.word, row.kind, row.id, at.Results)
			continue
		}
		if !strings.Contains(hit.Snippet, "<mark>") {
			t.Errorf("the %s %s found for %q at the cut has the snippet %q, which marks no word", row.kind, row.id, row.word, hit.Snippet)
		}
		if hit.Owner.Title != "Chart the lagoon soundings" || hit.Owner.Status != model.IssueStatusTriage {
			t.Errorf("the %s %s found for %q at the cut has the owner %+v, want its issue's title and status at the cut", row.kind, row.id, row.word, hit.Owner)
		}
		for _, later := range row.later {
			requireNoWord(t, at, later, "the search at the cut for "+row.word)
		}
	}
	for _, query := range []url.Values{apitest.Keywords("soundings"), filtered("soundings", "author", "alice")} {
		at := w.searchAt(t, query, cut)
		for _, item := range [][2]string{{"issue", w.issue}, {"ask", ask}, {"comment", windlass}} {
			var want float64
			if err := w.database.Pool.QueryRow(t.Context(), `
				select ts_rank_cd(v.search, plainto_tsquery('english', 'soundings'), 32)::float8 / 61
				  from public.search_text_versions v
				 where v.kind = $1 and v.id = $2 and v.started_at <= $3
				 order by v.event_seq desc limit 1`, item[0], item[1], cut.Time()).Scan(&want); err != nil {
				t.Fatalf("rank the version of the %s %s at the cut: %v", item[0], item[1], err)
			}
			if hit := at.hit(item[0], item[1]); hit == nil || math.Abs(hit.Rank-want) > 1e-9 {
				t.Errorf("the search at the cut for %s answers the %s %s as %+v, want it with the rank %v of its version at the cut", query.Encode(), item[0], item[1], hit, want)
			}
		}
	}
	if gone := w.searchAt(t, apitest.Keywords("ferry"), cut); gone.Total == 0 {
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
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{MeaningVectorArms: core.MeaningVectorArmsOn}, "ASME", "Rig the schooner", "The rigging plan.")
	w.embedder.Vectors["rope"] = apitest.QueryVector()
	unchanged := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the keel need fresh varnish?")
	changed := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the mast need new rope?")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+unchanged, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+changed, apitest.AngledVector(0.85, 3))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	late := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the hull need caulking?")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+late, apitest.AngledVector(0.8, 4))
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+changed, map[string]any{"question": "Does the mast need new rope and tar?"}, "alice")
	apitest.ProcessAllPending(t, w.database, w.embedder)
	later := w.Cut(t)
	w.Fill(t, later)

	after := w.searchAt(t, meaning(searchAtCutQuery), later)
	for _, id := range []string{unchanged, changed, late} {
		if after.hit("ask", id) == nil {
			t.Fatalf("the meaning search at the later cut misses the ask %s: %+v", id, after.Results)
		}
	}
	laterRope := w.searchAt(t, meaning("rope"), later)
	laterKeywords := w.searchAt(t, apitest.Keywords("rope"), later)
	if laterRope.hit("ask", changed) == nil || laterKeywords.hit("ask", changed) == nil ||
		laterRope.hit("ask", changed).Rank <= laterKeywords.hit("ask", changed).Rank {
		t.Fatalf("at the later cut the edited ask's window does not add to its rank for \"rope\": %+v, %+v", laterRope.Results, laterKeywords.Results)
	}
	if laterRope.hit("ask", changed).BlockID == nil {
		t.Errorf("at the later cut the edited ask, which its words and its window find for \"rope\", names no block")
	}

	for _, query := range []url.Values{meaning(searchAtCutQuery), {"q": {searchAtCutQuery}, "author": {"alice"}}} {
		at := w.searchAt(t, query, cut)
		if at.Degraded != "" {
			t.Fatalf("the search at the cut for %s is degraded (%s): its meaning arms did not run", query.Encode(), at.Degraded)
		}
		if hit, want := at.hit("ask", unchanged), 0.4*0.9/61; hit == nil || math.Abs(hit.Rank-want) > 1e-6 {
			t.Errorf("the meaning search at the cut for %s answers the ask the cut left alone as %+v, want it with the rank %v of its window", query.Encode(), hit, want)
		}
		if at.hit("ask", changed) != nil {
			t.Errorf("the meaning search at the cut for %s finds the ask edited after the cut by its window", query.Encode())
		}
		if at.hit("ask", late) != nil {
			t.Errorf("the meaning search at the cut for %s finds the ask whose window was embedded after the cut", query.Encode())
		}
	}

	atRope := w.searchAt(t, meaning("rope"), cut)
	atKeywords := w.searchAt(t, apitest.Keywords("rope"), cut)
	byMeaning, byKeyword := atRope.hit("ask", changed), atKeywords.hit("ask", changed)
	switch {
	case byMeaning == nil || byKeyword == nil:
		t.Errorf("the search at the cut for \"rope\" misses the ask whose words held it then: %+v, %+v", atRope.Results, atKeywords.Results)
	case byMeaning.Rank != byKeyword.Rank:
		t.Errorf("the edited ask ranks %v at the cut with its meaning arms and %v with its keywords alone: its window counted", byMeaning.Rank, byKeyword.Rank)
	}
	if atRope.hit("ask", unchanged) == nil {
		t.Errorf("the search at the cut for \"rope\" misses the ask the cut left alone, which its window finds")
	}
	if atRope.hit("ask", late) != nil {
		t.Errorf("the search at the cut for \"rope\" finds the ask whose window was embedded after the cut")
	}
}

func TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const project = "ASVI"
	const reservedNearest, reservedPast = 2, 3
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{CutStatementBound: apitest.PastTheRun}, project, "Rig the schooner", "The rigging plan.")
	issue := func(title, spec string) string {
		return apitest.AsOfIssue(t, w.handler, map[string]any{"project": project, "title": title, "spec": spec}).Key
	}
	type arm struct{ kind, filler, reserved, target string }
	arms := []arm{
		{"ask", apitest.CreateSearchAsk(t, w.handler, w.issue, "Is the bilge pumped?"), apitest.CreateSearchAsk(t, w.handler, w.issue, "Is the rudder sound?"),
			apitest.CreateSearchAsk(t, w.handler, w.issue, "Is the bowsprit braced?")},
		{"issue", "", issue("Caulk the hull", "The caulking plan."), issue("Tar the shrouds", "The tarring plan.")},
	}
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	for index, items := range arms {
		embedAt := func(id string, similarity float64, axis int) {
			apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds[items.kind], cutItem{kind: items.kind, id: id}.owner(),
				apitest.AngledVector(similarity, axis))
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
	apitest.ProcessAllPending(t, w.database, w.embedder)
	w.Settle(t)
	for index, items := range arms {
		apitest.ReserveForItsAuthor(t, w.database, items.kind, items.reserved)
		crowd := func(item string, rows int, similarity float64) {
			crowdOneItemsWindows(t, w.database, w.embedder, items.kind, cutItem{kind: items.kind, id: item}.owner(), project, rows,
				apitest.AngledVector(similarity, 1+20*index))
		}
		if items.filler != "" {
			crowd(items.filler, searchkit.SearchWindowCandidatesForTest-reservedNearest, 0.95)
			crowd(items.reserved, reservedNearest+reservedPast, 0.9)
		}
	}
	cut := w.Cut(t)
	w.Fill(t, cut)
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

// TestAMeaningSearchAtACutAnswersByItsWordsAloneWhileTheFillRuns: while the fill of meaning_vectors has not
// ended, and while no read of the fill's record has answered, a text can lack its copy, so a search by meaning
// at a past time answers by its words alone and is marked. The control is the same search once the fill has
// ended.
func TestAMeaningSearchAtACutAnswersByItsWordsAloneWhileTheFillRuns(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASFR", "Rig the schooner", "The rigging plan.")
	worded := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the "+searchAtCutQuery+" need fresh varnish?")
	meant := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the keel need caulking?")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+meant, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	if done := w.searchAt(t, meaning(searchAtCutQuery), cut); done.Degraded != "" || done.hit("ask", meant) == nil || done.hit("ask", worded) == nil {
		t.Fatalf("control: once the fill has ended the search at the cut is marked %q and answers %+v, want both asks and no mark", done.Degraded, done.Results)
	}
	for _, stage := range []struct {
		name  string
		done  bool
		state core.FillState
		held  int64
	}{
		{"while the fill runs", false, core.FillNotDone, 0},
		{"while no read of the fill's record has answered", true, core.FillUnread, math.MaxInt64},
	} {
		apitest.SeedExec(t, w.database, "the fill's record", `update public.meaning_vectors_fill set done = $1`, stage.done)
		core.FillRecordReadLastForTest(&w.served.MeaningVectorsFill).Store(int32(stage.state))
		core.FillRecordReadRereadAtForTest(&w.served.MeaningVectorsFill).Store(stage.held)
		running := w.searchAt(t, meaning(searchAtCutQuery), cut)
		if running.Degraded != contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("%s the search at the cut is marked %q, want %q", stage.name, running.Degraded, contracts.SearchDegradedEmbedderUnavailable)
		}
		if running.hit("ask", worded) == nil || running.hit("ask", meant) != nil {
			t.Errorf("%s the search at the cut answers %+v, want the ask with the word and not the one its meaning alone finds", stage.name, running.Results)
		}
	}
}

func TestAnIssueSearchAtACutOfOneProjectReadsThatProjectAlone(t *testing.T) {
	t.Parallel()
	const project, other = "ISCA", "ISCB"
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: apitest.PastTheRun}, project, "Rig the schooner", "The rigging plan.")
	near := apitest.CreateInteractionIssue(t, w.handler, other, "Caulk the hull", "The caulking plan.").Key
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["issue"], w.issue, apitest.AngledVector(0.7, 3))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["issue"], near, apitest.AngledVector(0.9, 4))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)

	issues := func(scope url.Values) url.Values {
		scope["q"], scope["kind"] = []string{searchAtCutQuery}, []string{"issue"}
		return scope
	}
	if every := w.searchAt(t, issues(url.Values{}), cut); every.hit("issue", w.issue) == nil || every.hit("issue", near) == nil {
		t.Fatalf("the issue search of every project at the cut misses %s or %s: %+v", w.issue, near, every.Results)
	}
	scoped := w.searchAt(t, issues(url.Values{"project": {project}}), cut)
	if scoped.hit("issue", w.issue) == nil || scoped.hit("issue", near) != nil {
		t.Errorf("the issue search of %s at the cut answers %+v, want %s and not %s of %s", project, scoped.Results, w.issue, near, other)
	}
	api.ServerDetachedForTest(w.served).Wait()
	if record := oneSearchRecord(t, w.database, "id = $1::uuid", scoped.SearchID); record.Shape != searchkit.SearchShapeMeaningAsOfScopedForTest {
		t.Errorf("the issue search of %s at the cut records the shape %q, want %q", project, record.Shape, searchkit.SearchShapeMeaningAsOfScopedForTest)
	}
	sent := searchStatementSent(t, statements, w.handler,
		testserver.WithAsOf(t, "/api/v1/search/results?"+issues(url.Values{"project": {project}}).Encode(), cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_issue_candidates") }, cutRoutedPageCheck(0))
	run := func(args []any) searchAnswer {
		return searchAnswer{SearchResponse: cutReadResponse(t, w.database, explaintest.Statement{SQL: sent.SQL, Args: args}, 0)}
	}
	if read := run(sent.Args); read.hit("issue", w.issue) == nil || read.hit("issue", near) != nil {
		t.Errorf("the statement the issue search of %s at the cut sent answers %+v, want %s and not %s", project, read.Results, w.issue, near)
	}
	renamed := slices.Clone(sent.Args)
	at := slices.Index(renamed, any(project))
	if at < 0 {
		t.Fatalf("the issue search of %s at the cut binds its project nowhere", project)
	}
	renamed[at] = other
	if read := run(renamed); read.hit("issue", w.issue) != nil || read.hit("issue", near) == nil {
		t.Errorf("control: the statement bound to %s answers %+v, want %s and not %s, so its bound project is what limits it",
			other, read.Results, near, w.issue)
	}
}

func TestASearchAtACutTheFillHasNotReachedIsRefused(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASNF", "Fill the keyword table", "The fill's notes.")
	w.Comment(t, "The lighthouse log, before the fill.")
	before := w.Cut(t)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.handler, testserver.WithAsOf(t, path+"?"+apitest.Keywords("lighthouse").Encode(), before))
		if through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader); through != "" {
			t.Errorf("%s with no fill names %s %q, want none: the fill has reached no time", path, contracts.DispatchAsOfFilledThroughHeader, through)
		}
	}

	apitest.FillTextVersionsPast(t, w.database, before)
	unfilled := w.Comment(t, "The lighthouse log, after the fill.")
	w.Settle(t)
	var written time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `
		select created_at from events where type = 'comment.created' and payload->>'id' = $1`, unfilled).Scan(&written); err != nil {
		t.Fatalf("read the comment's event: %v", err)
	}
	cut := apitest.DatabaseCut(t, w.database)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.handler, testserver.WithAsOf(t, path+"?"+apitest.Keywords("lighthouse").Encode(), cut))
		through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader)
		reach, err := time.Parse(time.RFC3339Nano, through)
		if err != nil || !reach.Before(written) || !reach.Before(cut.Time()) {
			t.Fatalf("%s names %s %q, want a time before the unfilled comment's event at %s and the cut %s",
				path, contracts.DispatchAsOfFilledThroughHeader, through, written.Format(time.RFC3339Nano), cut)
		}
	}
	if at := w.searchAt(t, apitest.Keywords("lighthouse"), before); at.Total != 1 {
		t.Errorf("the search at a cut the fill reached answers %d results, want the comment written before it", at.Total)
	}
}

func requireNotFilled(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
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
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{MeaningVectorArms: core.MeaningVectorArmsOn}, "ASDL", "Count the shorebirds", "The count's notes.")
	comment := w.Comment(t, "A note on the zebrafinch survey.")
	message := w.MovedPost(t, "The kingfisher count is due.")
	w.embedPost(t, "comment", comment, apitest.AngledVector(0.9, 2))
	w.embedPost(t, "comment", message, apitest.AngledVector(0.85, 3))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	then := map[string]searchAnswer{}
	for _, q := range []url.Values{apitest.Keywords("zebrafinch"), apitest.Keywords("kingfisher")} {
		then[q.Encode()] = w.searchAt(t, q, cut)
	}
	if then[apitest.Keywords("zebrafinch").Encode()].hit("comment", comment) == nil || then[apitest.Keywords("kingfisher").Encode()].hit("comment", message) == nil {
		t.Fatalf("the search at the cut, read before the deletes, misses a post it must find: %+v", then)
	}
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
	w.Fill(t, cut)
	var deletes int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from search_text_versions where body = '' and id = any($1)`, []string{comment, message}).Scan(&deletes); err != nil {
		t.Fatalf("read the deletes' versions: %v", err)
	}
	if deletes != 2 {
		t.Fatalf("the fill wrote %d versions of the deletes, want one of each", deletes)
	}

	for _, q := range []url.Values{apitest.Keywords("zebrafinch"), apitest.Keywords("kingfisher"), meaning(searchAtCutQuery), meaning("zebrafinch kingfisher")} {
		at := w.searchAt(t, q, cut)
		if at.hit("comment", comment) != nil || at.hit("comment", message) != nil {
			t.Errorf("the search at the cut for %q finds a post deleted after the cut: %+v", q.Get("q"), at.Results)
		}
		requireNoWord(t, at, "zebrafinch", "the search at the cut for "+q.Get("q"))
		requireNoWord(t, at, "kingfisher", "the search at the cut for "+q.Get("q"))
	}
}

func TestAPastTimeSearchFindsACommentWrittenAfterALaterReleasesDirectPost(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "LTRP", "Chart the channel markers", "The survey's first notes.")
	post := uuid.NewString()
	for _, event := range []struct{ kind, id, body string }{
		{"comment.created", post, "The cormorant nests by the build."},
		{"comment.answered", uuid.NewString(), "The cormorant left."},
		{"comment.edited", post, "The cormorant nests by the nightly build."},
		{"comment.deleted", post, ""},
	} {
		apitest.SeedExec(t, w.database, "a "+event.kind+" of a direct post", `
			insert into events (seq, type, actor, payload, notify)
			values (0, $1, '{"kind":"user","id":"alice"}', jsonb_build_object('id', $2::text, 'direct_session_id', 's-direct', 'body', $3::text), false)
		`, event.kind, event.id, event.body)
	}
	kept := w.Comment(t, "The lighthouse keeper signed the log.")
	cut := w.Cut(t)
	if err := filltest.ToHorizon(t.Context(), w.database, events.NewHorizon(w.database.Pool), versions.HeadForm); err != nil {
		t.Errorf("the keyword fill stopped at the direct post: %v", err)
	} else {
		w.Fill(t, cut)
	}

	if w.searchAt(t, apitest.Keywords("lighthouse"), cut).hit("comment", kept) == nil {
		t.Error("the search at the cut misses the comment written after the direct post")
	}
	if found := w.searchAt(t, apitest.Keywords("cormorant"), cut); found.Total != 0 {
		t.Errorf("the search at the cut finds %d items by the direct post's word, want none", found.Total)
	}
	var held int
	if err := w.database.Pool.QueryRow(t.Context(), `
		select count(*) from search_text_versions v where v.id = $1 or strpos(v::text, 'cormorant') > 0
	`, post).Scan(&held); err != nil {
		t.Fatalf("read the keyword table's rows of the direct post: %v", err)
	}
	if held != 0 {
		t.Errorf("the keyword table holds %d rows of the direct post, want none", held)
	}
}

func TestAPastTimeSearchFindsAnEditedMessageByItsTextThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASEM", "Count the waders", "The count's notes.")
	message := w.Message(t, "The tern count is due.")
	paragraph := strings.Repeat("shoreline ", 2000)
	long := "The plover count is due.\n\n" + paragraph + "\n\n" + paragraph + "\n\nThe avocet count closes it."
	if eventBody, truncated := model.EventBody(long); !truncated || strings.Contains(eventBody, "avocet") {
		t.Fatalf("the edit before the cut rides whole in its event; the test needs one whose last word the event cuts")
	}
	w.Edit(t, "/api/v1/messages/"+message, long)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Edit(t, "/api/v1/messages/"+message, "The curlew count is due.")
	w.Settle(t)
	if now := (searchAnswer{SearchResponse: w.searchNow(t, apitest.Keywords("curlew"))}); now.hit("comment", message) == nil {
		t.Fatalf("the present search for \"curlew\" misses the message edited after the cut")
	}
	w.Fill(t, cut)

	for _, word := range []string{"plover", "avocet"} {
		at := w.searchAt(t, apitest.Keywords(word), cut)
		hit := at.hit("comment", message)
		if hit == nil {
			t.Errorf("the search at the cut for %q misses the message, whose text at the cut holds it: %+v", word, at.Results)
			continue
		}
		requireNoWord(t, at, "curlew", "the search at the cut for "+word)
		requireNoWord(t, at, "tern", "the search at the cut for "+word)
	}
	for _, word := range []string{"tern", "curlew"} {
		if at := w.searchAt(t, apitest.Keywords(word), cut); at.hit("comment", message) != nil {
			t.Errorf("the search at the cut for %q finds the message, whose text at the cut does not hold it", word)
		}
	}
}

// TestAPastTimeSearchFindsAChangedDocumentByItsWordsAndItsIssuesStatusThen: a document whose text
// and whose issue's status both changed after the cut is found at it by the words it held then, under
// the status its issue had then, and by neither the words nor the status it has now. It is shown under
// the name it had then.
func TestAPastTimeSearchFindsAChangedDocumentByItsWordsAndItsIssuesStatusThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASDS", "Splice the halyard", "The splicing notes.")
	restate := func(status string) {
		t.Helper()
		apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]any{"status": status}, "alice")
	}
	upload := func(text string) string {
		t.Helper()
		return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "# Rigging\n\n"+text+"\n").ID
	}
	restate("backlog")
	document := upload("The marlinspike lies aft.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	upload("The belaying pin lies aft.")
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/artifacts/"+document, map[string]any{"name": "belaying.md"}, "alice")
	restate("icebox")
	storetest.MakeVersionWords(t, w.database)
	w.Fill(t, cut)

	for mode, words := range map[string]func(string) url.Values{"by keywords": apitest.Keywords, "by meaning": meaning} {
		for _, search := range []struct {
			word, status string
			found        bool
		}{
			{"marlinspike", "", true}, {"marlinspike", "backlog", true}, {"marlinspike", "icebox", false}, {"belaying", "", false},
		} {
			query := words(search.word)
			if search.status != "" {
				query.Set("status", search.status)
			}
			at := w.searchAt(t, query, cut)
			hit := at.hit("document", document)
			if (hit != nil) != search.found {
				t.Errorf("%s, the search at the cut for %s under the status %q finds the document: %t, want %t", mode, search.word, search.status, hit != nil, search.found)
			}
			if hit != nil && (!strings.Contains(hit.Snippet, "marlinspike") || hit.Owner.Status != "backlog") {
				t.Errorf("%s, the search at the cut for %s shows the snippet %q under the status %s, want the text and the status then", mode, search.word, hit.Snippet, hit.Owner.Status)
			}
			if hit != nil && (hit.Artifact == nil || hit.Artifact.Name != "rigging.md") {
				t.Errorf("%s, the search at the cut for %s shows the document as %+v, want the name it had then, rigging.md", mode, search.word, hit.Artifact)
			}
		}
	}
}

// TestASearchAtACutFindsTheDocumentsThatStoodThen: which documents that changed since a cut a search at
// it finds, by their dates. A document's row is dated up to an hour later than its first version, and
// two versions can be dated against the order of their numbers, so neither date alone tells it. A
// document without its first version is found while its row stood at the cut. One whose row is dated
// more than an hour after the cut is not, whatever its versions say, and neither is one whose first
// version is dated after the cut while its row is.
func TestASearchAtACutFindsTheDocumentsThatStoodThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASFT", "Coil the lines", "The coiling notes.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	const standing, later = "The marlinspike lies aft.", "The belaying pin lies aft."
	type version struct {
		number int
		dated  time.Duration
		text   string
	}
	documents := []struct {
		slug     string
		row      time.Duration
		versions []version
		found    bool
		id       string
	}{
		{slug: "row-long-before", row: -time.Minute, versions: []version{{1, -time.Hour, standing}, {2, time.Minute, later}}, found: true},
		{slug: "row-after-and-first-at-the-cut", row: time.Second, versions: []version{{1, 0, standing}, {2, time.Minute, later}}, found: true},
		{slug: "row-an-hour-after", row: time.Hour, versions: []version{{1, -time.Microsecond, standing}, {2, 2 * time.Hour, later}}, found: true},
		{slug: "row-more-than-an-hour-after", row: time.Hour + time.Microsecond, versions: []version{{1, -time.Microsecond, standing}, {2, 2 * time.Hour, later}}},
		{slug: "changed-twice-since", row: -time.Minute, versions: []version{{1, -time.Hour, standing}, {2, time.Minute, later}, {3, 2 * time.Minute, later}}, found: true},
		{slug: "never-changed", row: time.Second, versions: []version{{1, 0, standing}}, found: true},
		{slug: "made-after", row: time.Second, versions: []version{{1, time.Microsecond, standing}}},
		{slug: "made-after-and-changed", row: time.Second, versions: []version{{1, time.Microsecond, standing}, {2, time.Minute, standing}}},
		{slug: "first-version-gone", row: -time.Hour, versions: []version{{2, -time.Minute, standing}, {3, time.Minute, later}}, found: true},
		{slug: "first-version-gone-and-row-after", row: time.Second, versions: []version{{2, -time.Minute, standing}, {3, time.Minute, later}}},
		{slug: "the-higher-number-dated-earlier", row: -time.Hour, versions: []version{{1, -time.Microsecond, later}, {2, -time.Millisecond, standing}, {3, time.Minute, later}}, found: true},
		{slug: "the-first-dated-after-the-second", row: time.Second, versions: []version{{1, time.Microsecond, later}, {2, -time.Microsecond, standing}, {3, time.Minute, later}}},
	}
	for at := range documents {
		document := &documents[at]
		if err := w.database.Pool.QueryRow(t.Context(), `
			insert into artifacts (project_key, slug, name, kind, created_by, created_at)
			values ('ASFT', $1, $1, 'doc', '{"kind":"user","id":"alice"}', $2) returning id::text`, document.slug, cut.Time().Add(document.row)).Scan(&document.id); err != nil {
			t.Fatal(err)
		}
		for _, version := range document.versions {
			apitest.SeedExec(t, w.database, "a version of "+document.slug, `insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4)`,
				document.id, version.number, version.text, cut.Time().Add(version.dated))
		}
	}
	storetest.MakeVersionWords(t, w.database)

	for mode, words := range map[string]func(string) url.Values{"by keywords": apitest.Keywords, "by meaning": meaning} {
		at := w.searchAt(t, words("marlinspike"), cut)
		for _, document := range documents {
			if found := at.hit("document", document.id) != nil; found != document.found {
				t.Errorf("%s, the search at the cut finds the document %s: %t, want %t", mode, document.slug, found, document.found)
			}
		}
	}
}

func TestAnEditOfCaseOrPunctuationAloneIsAChangeForMeaningSearch(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASCP", "Rig the schooner", "The rigging plan.")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the keel need fresh varnish")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": "does the keel need fresh varnish!"}, "alice")
	later := w.Cut(t)
	w.Fill(t, later)
	if after := w.searchAt(t, meaning(searchAtCutQuery), later); after.hit("ask", ask) == nil {
		t.Fatalf("the meaning search at a cut after the edit misses the ask by its window: %+v", after.Results)
	}

	var sameVector, embeddedBefore bool
	if err := w.database.Pool.QueryRow(t.Context(), `
		select (select k.search from asks k where k.id = $1::text::uuid)
		         = (select v.search from search_text_versions v where v.kind = 'ask' and v.id = $1::text order by v.event_seq limit 1),
		       (select bool_and(e.embedded_at <= $2) from embeddings e where e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || $1::text)`,
		ask, cut.Time()).Scan(&sameVector, &embeddedBefore); err != nil {
		t.Fatalf("read the ask's vector and windows: %v", err)
	}
	if !sameVector || !embeddedBefore {
		t.Fatalf("the edit changed the ask's vector (%t the same) or its windows' embedding time (%t before the cut): the test needs neither", sameVector, embeddedBefore)
	}
	if at := w.searchAt(t, meaning(searchAtCutQuery), cut); at.hit("ask", ask) != nil {
		t.Errorf("the meaning search at the cut finds the ask whose case and punctuation changed after the cut")
	}
	at := w.searchAt(t, apitest.Keywords("varnish"), cut)
	if hit := at.hit("ask", ask); hit == nil || strings.Contains(hit.Snippet, "!") {
		t.Errorf("the keyword search at the cut finds the ask as %+v, want it by its words with its text at the cut", hit)
	}
}

// The cosine distance of a zero vector is NaN, which PostgreSQL ranks above every similarity and JSON
// cannot hold. pgvector's index leaves such a vector out, and a comparison of every text reads it.
func TestAPastTimeSearchLeavesOutATextWhoseVectorIsZero(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASZV", "Rig the schooner", "The rigging plan.")
	near, zero := apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the keel need fresh varnish?"), apitest.CreateSearchAsk(t, w.handler, w.issue, "Does the mast need a new stay?")
	for ask, vector := range map[string][]float32{near: apitest.AngledVector(0.9, 2), zero: make([]float32, embed.Dimension)} {
		apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["ask"], refs.ItemAsk.WindowOwnerKey(ask), vector)
	}
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	for _, project := range []string{"", "ASZV"} {
		query := meaning(searchAtCutQuery)
		if project != "" {
			query.Set("project", project)
		}
		at := w.searchAt(t, query, cut)
		if at.hit("ask", near) == nil || at.hit("ask", zero) != nil || at.Degraded != "" {
			t.Errorf("the search at the cut of the project %q answers %+v, degraded %q, want the ask near the query and not the one with a zero vector", project, at.Results, at.Degraded)
		}
	}
}

func TestAPastTimeSearchANDsItsWords(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASBR", "Keep the light", "The keeper's notes.")
	held := w.Comment(t, "The lighthouse keeps its log.")
	cut := w.Cut(t)
	thenAnswer := w.searchNow(t, apitest.Keywords("lighthouse marmalade"))
	if (searchAnswer{SearchResponse: thenAnswer}).hit("comment", held) == nil {
		t.Fatalf("the search of the present before the cut answers %+v, want the comment that holds one word of the query", thenAnswer.Results)
	}
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	w.Comment(t, "A marmalade jar on the windowsill.")
	w.Fill(t, cut)

	for _, q := range []url.Values{apitest.Keywords("lighthouse marmalade"), meaning("lighthouse marmalade")} {
		at := w.searchAt(t, q, cut)
		if len(at.Results) != 0 || at.Total != 0 || at.Reachable != 0 {
			t.Errorf("the search at the cut for %q answers %+v (total %d): a query that matched nothing at the cut answers no result", q.Encode(), at.Results, at.Total)
		}
	}
}

// TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone holds the answer for one
// shape of ask: an ask whose issue is of project A and did not exist at the cut, with its typed
// block in a document of project B. No route writes that shape; cmd/dispatch-seed does (its
// planAsks and planDocuments). At the cut the ask is of B, its document's project, since its issue
// did not exist then (searchAsOfAskProject), but its windows are of A, its present issue's project,
// so a search of B at the cut, which reads the windows of B alone, does not find it, as main's
// statement of one project does not (searchAsOfAskWindowProject). A search of every project reads
// them and finds it. A search of A reads them and drops it, since it is not of A at the cut. The
// server has its vector arms on, but no search at a past time runs them, on one connection or on two:
// none of its statements reads meaning_vectors by itself, as one of a search of the present does, and its
// record says so. Such a search compares the copies in search_texts_copied alone, each text under its own
// project.
func TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const home, other = "SEEA", "SEEB"
	sent := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{MeaningVectorArms: core.MeaningVectorArmsOn, Tracer: sent, CutStatementBound: apitest.PastTheRun}, home, "Rig the schooner", "The rigging plan.")
	apitest.CreateSuggestionProject(t, w.handler, other)
	document := testserver.CreateProjectDocument(t, w.handler, other, "Seamanship", "# Seamanship\n\nThe watch bill.\n")
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Is the bowsprit braced?")
	facts.ExecItems(t, w.database.Pool,
		`update public.asks set block_artifact_id = $1, block_id = 'seeded-block' where id = $2`, document.ID, ask)
	w.Settle(t)
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", cutItem{kind: "ask", id: ask}.owner(), apitest.AngledVector(0.9, 3))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	var partition string
	if err := w.database.Pool.QueryRow(ctx, `select project_key from public.meaning_vectors where kind = 'ask_part' and owner_id = $1 limit 1`, ask).Scan(&partition); err != nil || partition != home {
		t.Fatalf("the ask's copy lies in the partition of %q (%v), want %s's, its issue's", partition, err, home)
	}
	cut := w.Cut(t)
	w.Fill(t, cut)
	after := cut.Time().Add(time.Minute)
	apitest.SeedExec(t, w.database, "the issue's state events after the cut",
		`update public.events set created_at = $1 where issue_key = $2 and type like 'issue.%'`, after, w.issue)
	apitest.SeedExec(t, w.database, "the issue's present row changed after the cut",
		`update public.issues set updated_at = $1 where key = $2`, after, w.issue)

	for _, search := range []struct {
		name, project string
		found         bool
	}{{"a search of " + other, other, false}, {"a search of every project", "", true}, {"a search of " + home, home, false}} {
		query := meaning(searchAtCutQuery)
		if search.project != "" {
			query.Set("project", search.project)
		}
		mark := sent.Mark()
		at := w.searchAt(t, query, cut)
		if at.Degraded != "" {
			t.Fatalf("%s at the cut is degraded (%s): its meaning arms did not run", search.name, at.Degraded)
		}
		target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
		requireSameAnswerOnTwoConnections(t, w.served, w.handler, sent, target, apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"))
		arms := func() int {
			return sent.Containing(mark, "from meaning_vectors ") + sent.Containing(mark, "from public.meaning_vectors ")
		}
		if read := arms(); read != 0 {
			t.Errorf("%s at the cut sent %d statements that read meaning_vectors by themselves, want none", search.name, read)
		}
		mark = sent.Mark()
		if w.searchNow(t, query); arms() == 0 {
			t.Errorf("%s of the present sent no statement that reads meaning_vectors, so the count above shows nothing", search.name)
		}
		if shape := searchShapeOf(t, w.served, w.database, at.SearchID); strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Errorf("%s at the cut ran as %q, want no arm over meaning_vectors", search.name, shape)
		}
		if found := at.hit("ask", ask) != nil; found != search.found {
			t.Errorf("%s at the cut finds the seeded ask: %t, want %t", search.name, found, search.found)
		}
	}
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: other, Limit: searchkit.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}
	mainSQL, err := asof.Bind(cutMainMeaningQuery(t, store.TextVersions{Cut: cut.Time()}, true, searchkit.MeaningOneProjectForTest), cut)
	if err != nil {
		t.Fatalf("bind main's statement of one project to the cut: %v", err)
	}
	main := searchAnswer{SearchResponse: cutReadResponse(t, w.database, explaintest.Statement{SQL: mainSQL,
		Args: searchkit.SearchMeaningQueryArgumentsForTest(asof.WithCut(ctx, cut), parameters, apitest.QueryVector(), w.embedder.Identity())}, 0)}
	if main.hit("ask", ask) != nil {
		t.Errorf("main's statement of a search of %s at the cut finds the seeded ask, want it missed as the head misses it", other)
	}
}
