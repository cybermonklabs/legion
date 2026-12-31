//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/searchcuttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/filltest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func fillOfflineTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	apitest.FillTextVersionsPastWith(t, database, cut, func() {
		if err := filltest.ToHorizonUnpaced(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
	})
}

func meaning(q string) url.Values { return url.Values{"q": {q}} }

func requireNoWord(t *testing.T, answer searchcuttest.Answer, word, why string) {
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
	w := searchcuttest.NewWorld(t, "ASKW", "Chart the lagoon soundings", "The survey's first notes.")
	kept := w.Comment(t, "The beacon tower stands on the point.")
	changed := w.Comment(t, "The ferry leaves at dawn.")
	ask := apitest.CreateSearchAsk(t, w.Handler, w.Issue, "Which sextant do we keep?", "Brass", "Steel")
	notes := apitest.AsOfUpload(t, w.Handler, "/api/v1/issues/"+w.Issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n")
	tugboat := w.Comment(t, "The tugboat idles.")
	var tugboatWritten time.Time
	if err := w.Database.Pool.QueryRow(t.Context(), `select created_at from comments where id = $1`, tugboat).
		Scan(&tugboatWritten); err != nil {
		t.Fatalf("read the tugboat comment's created_at: %v", err)
	}
	apitest.AwaitDatabasePast(t, w.Database, tugboatWritten.Add(time.Microsecond))
	w.Edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier.")
	var tugboatEdited time.Time
	if err := w.Database.Pool.QueryRow(t.Context(), `select edited_at from comments where id = $1`, tugboat).
		Scan(&tugboatEdited); err != nil {
		t.Fatalf("read the tugboat comment's edited_at: %v", err)
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())

	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.Issue, map[string]any{"title": "Chart the estuary soundings"}, "alice")
	w.Edit(t, "/api/v1/comments/"+changed, "The hovercraft leaves at dusk.")
	added := w.Comment(t, "The zeppelin arrives on Tuesday.")
	apitest.AnswerSearchAsk(t, w.Handler, ask, map[string]any{"text": "Keep the quadrant instead."})
	apitest.AsOfUpload(t, w.Handler, "/api/v1/issues/"+w.Issue, "notes.md", "# Notes\n\nThe almanac lists the tides and the gazetteer.\n")
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.Issue, map[string]any{"status": "backlog"}, "alice")
	w.Edit(t, "/api/v1/comments/"+tugboat, "The tugboat idles by the pier at noon.")
	w.Settle(t)

	present := map[string][2]string{
		"estuary": {"issue", w.Issue}, "hovercraft": {"comment", changed}, "zeppelin": {"comment", added},
		"quadrant": {"ask", ask}, "gazetteer": {"document", notes.ID},
	}
	for word, item := range present {
		now := searchcuttest.Answer{SearchResponse: w.SearchNow(t, apitest.Keywords(word))}
		if now.Hit(item[0], item[1]) == nil {
			t.Fatalf("the present search for %q misses the %s %s that holds it now", word, item[0], item[1])
		}
	}
	if presentFerry := w.SearchNow(t, apitest.Keywords("ferry")).Total; presentFerry != 0 {
		t.Errorf("the comment's old word answers %d hits at the present; the present must answer none", presentFerry)
	}

	filtered := func(q, filter, value string) url.Values {
		query := apitest.Keywords(q)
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
		{"stop words and an excluded word that the post's text at the cut does not hold", apitest.Keywords("the -ferry"), "comment", kept, true, true},
		{"stop words and an excluded word that the post's text at the cut holds", apitest.Keywords("the -ferry"), "comment", changed, false, true},
	}
	for _, row := range wholeReads {
		now := searchcuttest.Answer{SearchResponse: w.SearchNow(t, row.query)}
		if found := now.Hit(row.kind, row.id) != nil; found != row.now {
			t.Errorf("%s: the present search for %s finds the %s %s: %t, want %t", row.name, row.query.Encode(), row.kind, row.id, found, row.now)
		}
	}

	w.Fill(t, cut)

	for word := range present {
		at := w.SearchAt(t, apitest.Keywords(word), cut)
		if len(at.Results) != 0 || at.Total != 0 {
			t.Errorf("the search at the cut for %q, which only text written after the cut holds, answers %+v", word, at.Results)
		}
	}

	found := []struct {
		word, kind, id string
		later          []string
	}{
		{"lagoon", "issue", w.Issue, []string{"estuary"}},
		{"ferry", "comment", changed, []string{"hovercraft", "dusk"}},
		{"beacon", "comment", kept, nil},
		{"sextant", "ask", ask, []string{"quadrant"}},
		{"almanac", "document", notes.ID, []string{"gazetteer"}},
	}
	for _, row := range found {
		at := w.SearchAt(t, apitest.Keywords(row.word), cut)
		hit := at.Hit(row.kind, row.id)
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
	if gone := w.SearchAt(t, apitest.Keywords("ferry"), cut); gone.Total == 0 {
		t.Errorf("the comment's old word answers %d hits at the cut; the cut must answer one", gone.Total)
	}
	for _, row := range wholeReads {
		if found := w.SearchAt(t, row.query, cut).Hit(row.kind, row.id) != nil; found != row.atCut {
			t.Errorf("%s: the search at the cut for %s finds the %s %s: %t, want %t", row.name, row.query.Encode(), row.kind, row.id, found, row.atCut)
		}
	}
}

func TestAPastTimeMeaningSearchSkipsAnItemChangedSinceTheCut(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, aPastTimeMeaningSearchSkipsAnItemChangedSinceTheCut)
}

func aPastTimeMeaningSearchSkipsAnItemChangedSinceTheCut(t *testing.T, options testserver.TestServerOptions) {
	w := searchcuttest.NewWorldWith(t, options, "ASME", "Rig the schooner", "The rigging plan.")
	w.Embedder.Vectors["rope"] = apitest.QueryVector()
	unchanged := w.Message(t, "The keel needs fresh varnish.")
	changed := w.Message(t, "The mast needs new rope.")
	w.EmbedPost(t, "message", unchanged, apitest.AngledVector(0.9, 2))
	w.EmbedPost(t, "message", changed, apitest.AngledVector(0.85, 3))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	late := w.Message(t, "The hull needs caulking.")
	w.EmbedPost(t, "message", late, apitest.AngledVector(0.8, 4))
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())

	w.Edit(t, "/api/v1/messages/"+changed, "The mast needs new rope and tar.")
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	later := w.Cut(t)
	w.Fill(t, later)

	after := w.SearchAt(t, meaning(searchcuttest.Query), later)
	for _, id := range []string{unchanged, changed, late} {
		if after.Hit("message", id) == nil {
			t.Fatalf("the meaning search at the later cut misses the message %s: %+v", id, after.Results)
		}
	}
	laterRope := w.SearchAt(t, meaning("rope"), later)
	laterKeywords := w.SearchAt(t, apitest.Keywords("rope"), later)
	if laterRope.Hit("message", changed) == nil || laterKeywords.Hit("message", changed) == nil ||
		laterRope.Hit("message", changed).Rank <= laterKeywords.Hit("message", changed).Rank {
		t.Fatalf("at the later cut the edited message's window does not add to its rank for \"rope\": %+v, %+v", laterRope.Results, laterKeywords.Results)
	}

	for _, query := range []url.Values{meaning(searchcuttest.Query), {"q": {searchcuttest.Query}, "author": {"alice"}}} {
		at := w.SearchAt(t, query, cut)
		if at.Degraded != "" {
			t.Fatalf("the search at the cut for %s is degraded (%s): its meaning arms did not run", query.Encode(), at.Degraded)
		}
		if at.Hit("message", unchanged) == nil {
			t.Errorf("the meaning search at the cut for %s misses the message the cut left alone: %+v", query.Encode(), at.Results)
		}
		if at.Hit("message", changed) != nil {
			t.Errorf("the meaning search at the cut for %s finds the message edited after the cut by its window", query.Encode())
		}
		if at.Hit("message", late) != nil {
			t.Errorf("the meaning search at the cut for %s finds the message whose window was embedded after the cut", query.Encode())
		}
	}

	atRope := w.SearchAt(t, meaning("rope"), cut)
	atKeywords := w.SearchAt(t, apitest.Keywords("rope"), cut)
	byMeaning, byKeyword := atRope.Hit("message", changed), atKeywords.Hit("message", changed)
	switch {
	case byMeaning == nil || byKeyword == nil:
		t.Errorf("the search at the cut for \"rope\" misses the message whose words held it then: %+v, %+v", atRope.Results, atKeywords.Results)
	case byMeaning.Rank != byKeyword.Rank:
		t.Errorf("the edited message ranks %v at the cut with its meaning arms and %v with its keywords alone: its window counted", byMeaning.Rank, byKeyword.Rank)
	}
	if atRope.Hit("message", unchanged) == nil {
		t.Errorf("the search at the cut for \"rope\" misses the message the cut left alone, which its window finds")
	}
	if atRope.Hit("message", late) != nil {
		t.Errorf("the search at the cut for \"rope\" finds the message whose window was embedded after the cut")
	}
}

func TestAMeaningSearchAtACutCountsNoWindowOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const project = "ASVI"
	const reservedNearest, reservedPast = 2, 3
	w := searchcuttest.NewWorldWith(t, testserver.TestServerOptions{CutStatementBound: apitest.PastTheRun}, project, "Rig the schooner", "The rigging plan.")
	issue := func(title, spec string) string {
		return apitest.AsOfIssue(t, w.Handler, map[string]any{"project": project, "title": title, "spec": spec}).Key
	}
	type arm struct{ kind, filler, reserved, target string }
	arms := []arm{
		{"message", w.Message(t, "The hold is dry."), w.Message(t, "The anchor chain is rusted."), w.Message(t, "The sails are mended.")},
		{"ask", apitest.CreateSearchAsk(t, w.Handler, w.Issue, "Is the bilge pumped?"), apitest.CreateSearchAsk(t, w.Handler, w.Issue, "Is the rudder sound?"),
			apitest.CreateSearchAsk(t, w.Handler, w.Issue, "Is the bowsprit braced?")},
		{"issue", "", issue("Caulk the hull", "The caulking plan."), issue("Tar the shrouds", "The tarring plan.")},
	}
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.Served)))
	for index, items := range arms {
		embedAt := func(id string, similarity float64, axis int) {
			apitest.EmbedWindowsAs(t, w.Database, w.Embedder, searchMeaningArmKinds[items.kind], cutItem{kind: items.kind, id: id}.owner(),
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
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	w.Settle(t)
	for index, items := range arms {
		apitest.ReserveForItsAuthor(t, w.Database, items.kind, items.reserved)
		crowd := func(item string, rows int, similarity float64) {
			crowdOneItemsWindows(t, w.Database, w.Embedder, items.kind, cutItem{kind: items.kind, id: item}.owner(), project, rows,
				apitest.AngledVector(similarity, 1+20*index))
		}
		if items.filler != "" {
			crowd(items.filler, core.SearchWindowCandidatesForTest-reservedNearest, 0.95)
			crowd(items.reserved, reservedNearest+reservedPast, 0.9)
		}
	}
	cut := w.Cut(t)
	w.Fill(t, cut)
	for _, reader := range []string{"alice", "bob"} {
		at := w.SearchAtAs(t, meaning(searchcuttest.Query), cut, reader)
		if at.Degraded != "" {
			t.Fatalf("the search at the cut as %s is degraded (%s): its meaning arms did not run", reader, at.Degraded)
		}
		for _, items := range arms {
			if found := at.Hit(items.kind, items.reserved) != nil; found != (reader == "alice") {
				t.Errorf("the search at the cut as %s finds the reserved %s: %t", reader, items.kind, found)
			}
			want := reader == "bob" || items.filler == ""
			if found := at.Hit(items.kind, items.target) != nil; found != want {
				t.Errorf("the search at the cut as %s finds the %s past the hidden windows: %t, want %t", reader, items.kind, found, want)
			}
		}
	}
}

func TestAnIssueSearchAtACutOfOneProjectReadsThatProjectAlone(t *testing.T) {
	t.Parallel()
	const project, other = "ISCA", "ISCB"
	statements := &apitest.StatementCounter{}
	w := searchcuttest.NewWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: apitest.PastTheRun}, project, "Rig the schooner", "The rigging plan.")
	near := apitest.CreateInteractionIssue(t, w.Handler, other, "Caulk the hull", "The caulking plan.").Key
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.Served)))
	apitest.EmbedWindowsAs(t, w.Database, w.Embedder, searchMeaningArmKinds["issue"], w.Issue, apitest.AngledVector(0.7, 3))
	apitest.EmbedWindowsAs(t, w.Database, w.Embedder, searchMeaningArmKinds["issue"], near, apitest.AngledVector(0.9, 4))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)

	issues := func(scope url.Values) url.Values {
		scope["q"], scope["kind"] = []string{searchcuttest.Query}, []string{"issue"}
		return scope
	}
	if every := w.SearchAt(t, issues(url.Values{}), cut); every.Hit("issue", w.Issue) == nil || every.Hit("issue", near) == nil {
		t.Fatalf("the issue search of every project at the cut misses %s or %s: %+v", w.Issue, near, every.Results)
	}
	if scoped := w.SearchAt(t, issues(url.Values{"project": {project}}), cut); scoped.Hit("issue", w.Issue) == nil || scoped.Hit("issue", near) != nil {
		t.Errorf("the issue search of %s at the cut answers %+v, want %s and not %s of %s", project, scoped.Results, w.Issue, near, other)
	}
	sent := searchStatementSent(t, statements, w.Handler,
		testserver.WithAsOf(t, "/api/v1/search/results?"+issues(url.Values{"project": {project}}).Encode(), cut), cut.String(), "meaning statements",
		func(sql string) bool { return strings.Contains(sql, "meaning_issue_candidates") }, cutRoutedPageCheck(0))
	run := func(args []any) searchcuttest.Answer {
		return searchcuttest.Answer{SearchResponse: cutReadResponse(t, w.Database, explaintest.Statement{SQL: sent.SQL, Args: args}, 0)}
	}
	if read := run(sent.Args); read.Hit("issue", w.Issue) == nil || read.Hit("issue", near) != nil {
		t.Errorf("the statement the issue search of %s at the cut sent answers %+v, want %s and not %s", project, read.Results, w.Issue, near)
	}
	renamed := slices.Clone(sent.Args)
	at := slices.Index(renamed, any(project))
	if at < 0 {
		t.Fatalf("the issue search of %s at the cut binds its project nowhere", project)
	}
	renamed[at] = other
	if read := run(renamed); read.Hit("issue", w.Issue) != nil || read.Hit("issue", near) == nil {
		t.Errorf("control: the statement bound to %s answers %+v, want %s and not %s, so its bound project is what limits it",
			other, read.Results, near, w.Issue)
	}
}

func TestASearchAtACutTheFillHasNotReachedIsRefused(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASNF", "Fill the keyword table", "The fill's notes.")
	w.Comment(t, "The lighthouse log, before the fill.")
	before := w.Cut(t)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.Handler, testserver.WithAsOf(t, path+"?"+apitest.Keywords("lighthouse").Encode(), before))
		if through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader); through != "" {
			t.Errorf("%s with no fill names %s %q, want none: the fill has reached no time", path, contracts.DispatchAsOfFilledThroughHeader, through)
		}
	}

	apitest.FillTextVersionsPast(t, w.Database, before)
	unfilled := w.Comment(t, "The lighthouse log, after the fill.")
	w.Settle(t)
	var written time.Time
	if err := w.Database.Pool.QueryRow(t.Context(), `
		select created_at from events where type = 'comment.created' and payload->>'id' = $1`, unfilled).Scan(&written); err != nil {
		t.Fatalf("read the comment's event: %v", err)
	}
	cut := apitest.DatabaseCut(t, w.Database)
	for _, path := range []string{"/api/v1/search", "/api/v1/search/results"} {
		refusal := requireNotFilled(t, w.Handler, testserver.WithAsOf(t, path+"?"+apitest.Keywords("lighthouse").Encode(), cut))
		through := refusal.Header().Get(contracts.DispatchAsOfFilledThroughHeader)
		reach, err := time.Parse(time.RFC3339Nano, through)
		if err != nil || !reach.Before(written) || !reach.Before(cut.Time()) {
			t.Fatalf("%s names %s %q, want a time before the unfilled comment's event at %s and the cut %s",
				path, contracts.DispatchAsOfFilledThroughHeader, through, written.Format(time.RFC3339Nano), cut)
		}
	}
	if at := w.SearchAt(t, apitest.Keywords("lighthouse"), before); at.Total != 1 {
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
	testserver.WithMeaningVectorArms(t, aPastTimeSearchFindsNoPostDeletedAfterTheCut)
}

func aPastTimeSearchFindsNoPostDeletedAfterTheCut(t *testing.T, options testserver.TestServerOptions) {
	w := searchcuttest.NewWorldWith(t, options, "ASDL", "Count the shorebirds", "The count's notes.")
	comment := w.Comment(t, "A note on the zebrafinch survey.")
	message := w.Message(t, "The kingfisher count is due.")
	w.EmbedPost(t, "comment", comment, apitest.AngledVector(0.9, 2))
	w.EmbedPost(t, "message", message, apitest.AngledVector(0.85, 3))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	then := map[string]searchcuttest.Answer{}
	for _, q := range []url.Values{apitest.Keywords("zebrafinch"), apitest.Keywords("kingfisher"), meaning(searchcuttest.Query)} {
		then[q.Encode()] = w.SearchAt(t, q, cut)
	}
	if then[apitest.Keywords("zebrafinch").Encode()].Hit("comment", comment) == nil || then[apitest.Keywords("kingfisher").Encode()].Hit("message", message) == nil ||
		then[meaning(searchcuttest.Query).Encode()].Hit("message", message) == nil {
		t.Fatalf("the search at the cut, read before the deletes, misses a post it must find: %+v", then)
	}
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())

	apitest.AsOfWrite(t, w.Handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice")
	apitest.AsOfWrite(t, w.Handler, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
	w.Fill(t, cut)
	var deletes int
	if err := w.Database.Pool.QueryRow(t.Context(), `
		select count(*) from search_text_versions where body = '' and id = any($1)`, []string{comment, message}).Scan(&deletes); err != nil {
		t.Fatalf("read the deletes' versions: %v", err)
	}
	if deletes != 2 {
		t.Fatalf("the fill wrote %d versions of the deletes, want one of each", deletes)
	}

	for _, q := range []url.Values{apitest.Keywords("zebrafinch"), apitest.Keywords("kingfisher"), meaning(searchcuttest.Query), meaning("zebrafinch kingfisher")} {
		at := w.SearchAt(t, q, cut)
		if at.Hit("comment", comment) != nil || at.Hit("message", message) != nil {
			t.Errorf("the search at the cut for %q finds a post deleted after the cut: %+v", q.Get("q"), at.Results)
		}
		requireNoWord(t, at, "zebrafinch", "the search at the cut for "+q.Get("q"))
		requireNoWord(t, at, "kingfisher", "the search at the cut for "+q.Get("q"))
	}
}

func TestAPastTimeSearchFindsACommentWrittenAfterALaterReleasesDirectPost(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "LTRP", "Chart the channel markers", "The survey's first notes.")
	post := uuid.NewString()
	for _, event := range []struct{ kind, id, body string }{
		{"comment.created", post, "The cormorant nests by the build."},
		{"comment.answered", uuid.NewString(), "The cormorant left."},
		{"comment.edited", post, "The cormorant nests by the nightly build."},
		{"comment.deleted", post, ""},
	} {
		apitest.SeedExec(t, w.Database, "a "+event.kind+" of a direct post", `
			insert into events (seq, type, actor, payload, notify)
			values (0, $1, '{"kind":"user","id":"alice"}', jsonb_build_object('id', $2::text, 'direct_session_id', 's-direct', 'body', $3::text), false)
		`, event.kind, event.id, event.body)
	}
	kept := w.Comment(t, "The lighthouse keeper signed the log.")
	cut := w.Cut(t)
	if err := filltest.ToHorizon(t.Context(), w.Database, events.NewHorizon(w.Database.Pool), versions.HeadForm); err != nil {
		t.Errorf("the keyword fill stopped at the direct post: %v", err)
	} else {
		w.Fill(t, cut)
	}

	if w.SearchAt(t, apitest.Keywords("lighthouse"), cut).Hit("comment", kept) == nil {
		t.Error("the search at the cut misses the comment written after the direct post")
	}
	if found := w.SearchAt(t, apitest.Keywords("cormorant"), cut); found.Total != 0 {
		t.Errorf("the search at the cut finds %d items by the direct post's word, want none", found.Total)
	}
	var held int
	if err := w.Database.Pool.QueryRow(t.Context(), `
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
	w := searchcuttest.NewWorld(t, "ASEM", "Count the waders", "The count's notes.")
	message := w.Message(t, "The tern count is due.")
	paragraph := strings.Repeat("shoreline ", 2000)
	long := "The plover count is due.\n\n" + paragraph + "\n\n" + paragraph + "\n\nThe avocet count closes it."
	if eventBody, truncated := model.EventBody(long); !truncated || strings.Contains(eventBody, "avocet") {
		t.Fatalf("the edit before the cut rides whole in its event; the test needs one whose last word the event cuts")
	}
	w.Edit(t, "/api/v1/messages/"+message, long)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())
	w.Edit(t, "/api/v1/messages/"+message, "The curlew count is due.")
	w.Settle(t)
	if now := (searchcuttest.Answer{SearchResponse: w.SearchNow(t, apitest.Keywords("curlew"))}); now.Hit("message", message) == nil {
		t.Fatalf("the present search for \"curlew\" misses the message edited after the cut")
	}
	w.Fill(t, cut)

	for _, word := range []string{"plover", "avocet"} {
		at := w.SearchAt(t, apitest.Keywords(word), cut)
		hit := at.Hit("message", message)
		if hit == nil {
			t.Errorf("the search at the cut for %q misses the message, whose text at the cut holds it: %+v", word, at.Results)
			continue
		}
		requireNoWord(t, at, "curlew", "the search at the cut for "+word)
		requireNoWord(t, at, "tern", "the search at the cut for "+word)
	}
	for _, word := range []string{"tern", "curlew"} {
		if at := w.SearchAt(t, apitest.Keywords(word), cut); at.Hit("message", message) != nil {
			t.Errorf("the search at the cut for %q finds the message, whose text at the cut does not hold it", word)
		}
	}
}

// TestAPastTimeSearchFindsAChangedDocumentByItsWordsAndItsIssuesStatusThen: a document whose text
// and whose issue's status both changed after the cut is found at it by the words it held then, under
// the status its issue had then, and by neither the words nor the status it has now.
func TestAPastTimeSearchFindsAChangedDocumentByItsWordsAndItsIssuesStatusThen(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASDS", "Splice the halyard", "The splicing notes.")
	restate := func(status string) {
		t.Helper()
		apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.Issue, map[string]any{"status": status}, "alice")
	}
	upload := func(text string) string {
		t.Helper()
		return apitest.AsOfUpload(t, w.Handler, "/api/v1/issues/"+w.Issue, "rigging.md", "# Rigging\n\n"+text+"\n").ID
	}
	restate("backlog")
	document := upload("The marlinspike lies aft.")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())
	upload("The belaying pin lies aft.")
	restate("icebox")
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
			at := w.SearchAt(t, query, cut)
			hit := at.Hit("document", document)
			if (hit != nil) != search.found {
				t.Errorf("%s, the search at the cut for %s under the status %q finds the document: %t, want %t", mode, search.word, search.status, hit != nil, search.found)
			}
			if hit != nil && (!strings.Contains(hit.Snippet, "marlinspike") || hit.Owner.Status != "backlog") {
				t.Errorf("%s, the search at the cut for %s shows the snippet %q under the status %s, want the text and the status then", mode, search.word, hit.Snippet, hit.Owner.Status)
			}
		}
	}
}

func TestAnEditOfCaseOrPunctuationAloneIsAChangeForMeaningSearch(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASCP", "Rig the schooner", "The rigging plan.")
	message := w.Message(t, "The keel needs fresh varnish")
	w.EmbedPost(t, "message", message, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())
	w.Edit(t, "/api/v1/messages/"+message, "the keel needs fresh varnish!")
	later := w.Cut(t)
	w.Fill(t, later)
	if after := w.SearchAt(t, meaning(searchcuttest.Query), later); after.Hit("message", message) == nil {
		t.Fatalf("the meaning search at a cut after the edit misses the message by its window: %+v", after.Results)
	}

	var sameVector, embeddedBefore bool
	if err := w.Database.Pool.QueryRow(t.Context(), `
		select (select m.search from messages m where m.id = $1::text::uuid)
		         = (select v.search from search_text_versions v where v.kind = 'message' and v.id = $1::text order by v.event_seq limit 1),
		       (select bool_and(e.embedded_at <= $2) from embeddings e where e.kind = 'message_block' and split_part(e.id, '#', 1) = 'message/' || $1::text)`,
		message, cut.Time()).Scan(&sameVector, &embeddedBefore); err != nil {
		t.Fatalf("read the message's vector and windows: %v", err)
	}
	if !sameVector || !embeddedBefore {
		t.Fatalf("the edit changed the message's vector (%t the same) or its windows' embedding time (%t before the cut): the test needs neither", sameVector, embeddedBefore)
	}
	if at := w.SearchAt(t, meaning(searchcuttest.Query), cut); at.Hit("message", message) != nil {
		t.Errorf("the meaning search at the cut finds the message whose case and punctuation changed after the cut")
	}
	at := w.SearchAt(t, apitest.Keywords("varnish"), cut)
	if hit := at.Hit("message", message); hit == nil || strings.Contains(hit.Snippet, "!") {
		t.Errorf("the keyword search at the cut finds the message as %+v, want it by its words with its text at the cut", hit)
	}
}

// The cosine distance of a zero vector is NaN, which PostgreSQL ranks above every similarity and JSON
// cannot hold. pgvector's index leaves such a vector out, and a comparison of every text reads it.
func TestAPastTimeSearchLeavesOutATextWhoseVectorIsZero(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASZV", "Rig the schooner", "The rigging plan.")
	near, zero := w.Message(t, "The keel needs fresh varnish"), w.Message(t, "The mast needs a new stay")
	w.EmbedPost(t, "message", near, apitest.AngledVector(0.9, 2))
	w.EmbedPost(t, "message", zero, make([]float32, embed.Dimension))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	for _, project := range []string{"", "ASZV"} {
		query := meaning(searchcuttest.Query)
		if project != "" {
			query.Set("project", project)
		}
		at := w.SearchAt(t, query, cut)
		if at.Hit("message", near) == nil || at.Hit("message", zero) != nil || at.Degraded != "" {
			t.Errorf("the search at the cut of the project %q answers %+v, degraded %q, want the message near the query and not the one with a zero vector", project, at.Results, at.Degraded)
		}
	}
}

func TestAPastTimeSearchANDsItsWords(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASBR", "Keep the light", "The keeper's notes.")
	held := w.Comment(t, "The lighthouse keeps its log.")
	cut := w.Cut(t)
	thenAnswer := w.SearchNow(t, apitest.Keywords("lighthouse marmalade"))
	if (searchcuttest.Answer{SearchResponse: thenAnswer}).Hit("comment", held) == nil {
		t.Fatalf("the search of the present before the cut answers %+v, want the comment that holds one word of the query", thenAnswer.Results)
	}
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())
	w.Comment(t, "A marmalade jar on the windowsill.")
	w.Fill(t, cut)

	for _, q := range []url.Values{apitest.Keywords("lighthouse marmalade"), meaning("lighthouse marmalade")} {
		at := w.SearchAt(t, q, cut)
		if len(at.Results) != 0 || at.Total != 0 || at.Reachable != 0 {
			t.Errorf("the search at the cut for %q answers %+v (total %d): a query that matched nothing at the cut answers no result", q.Encode(), at.Results, at.Total)
		}
	}
}

// TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone holds the answer for one
// shape of ask: an ask whose issue is of project A and did not exist at the cut, with its typed
// block in a document of project B. No route writes that shape; cmd/dispatch-seed does (its
// planAsks and planDocuments). At the cut the ask is of B, its document's project, since its issue
// did not exist then (searchAsOfAskProject), but its copy in meaning_vectors lies in A's partition,
// its present issue's (meaning_vectors_owner), so a search of B at the cut, which reads B's
// partition alone, does not find it, as main's statement of one project, whose walk read the
// windows of B alone, did not (searchAsOfAskWindowProject). A search of every project reads A's
// partition and finds it. A search of A reads A's partition and drops it, since it is not of A at
// the cut. The server has its vector arms on, and each search's record names them.
func TestASeededCrossProjectAskAtACutIsFoundBySearchesOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const home, other = "SEEA", "SEEB"
	w := searchcuttest.NewWorldWith(t, testserver.TestServerOptions{MeaningVectorArms: true}, home, "Rig the schooner", "The rigging plan.")
	apitest.CreateSuggestionProject(t, w.Handler, other)
	document := testserver.CreateProjectDocument(t, w.Handler, other, "Seamanship", "# Seamanship\n\nThe watch bill.\n")
	ask := apitest.CreateSearchAsk(t, w.Handler, w.Issue, "Is the bowsprit braced?")
	apitest.SeedExec(t, w.Database, "the ask's typed block in a document of "+other,
		`update public.asks set block_artifact_id = $1, block_id = 'seeded-block' where id = $2`, document.ID, ask)
	w.Settle(t)
	apitest.EmbedWindowsAs(t, w.Database, w.Embedder, "ask_part", cutItem{kind: "ask", id: ask}.owner(), apitest.AngledVector(0.9, 3))
	apitest.ProcessAllPending(t, w.Database, w.Embedder)
	if err := w.Database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	var partition string
	if err := w.Database.Pool.QueryRow(ctx, `select project_key from public.meaning_vectors where kind = 'ask_part' and owner_id = $1 limit 1`, ask).Scan(&partition); err != nil || partition != home {
		t.Fatalf("the ask's copy lies in the partition of %q (%v), want %s's, its issue's", partition, err, home)
	}
	cut := w.Cut(t)
	w.Fill(t, cut)
	after := cut.Time().Add(time.Minute)
	apitest.SeedExec(t, w.Database, "the issue's state events after the cut",
		`update public.events set created_at = $1 where issue_key = $2 and type like 'issue.%'`, after, w.Issue)
	apitest.SeedExec(t, w.Database, "the issue's present row changed after the cut",
		`update public.issues set updated_at = $1 where key = $2`, after, w.Issue)

	for _, search := range []struct {
		name, project string
		found         bool
	}{{"a search of " + other, other, false}, {"a search of every project", "", true}, {"a search of " + home, home, false}} {
		query := meaning(searchcuttest.Query)
		if search.project != "" {
			query.Set("project", search.project)
		}
		at := w.SearchAt(t, query, cut)
		if at.Degraded != "" {
			t.Fatalf("%s at the cut is degraded (%s): its meaning arms did not run", search.name, at.Degraded)
		}
		if shape := searchShapeOf(t, w.Served, w.Database, at.SearchID); !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
			t.Errorf("%s at the cut ran as %q, so no arm over meaning_vectors answered it", search.name, shape)
		}
		if found := at.Hit("ask", ask) != nil; found != search.found {
			t.Errorf("%s at the cut finds the seeded ask: %t, want %t", search.name, found, search.found)
		}
	}
	parameters := core.SearchParameters{Text: searchcuttest.Query, Project: other, Limit: core.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}
	mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, core.MeaningOneProjectForTest), cut)
	if err != nil {
		t.Fatalf("bind main's statement of one project to the cut: %v", err)
	}
	main := searchcuttest.Answer{SearchResponse: cutReadResponse(t, w.Database, explaintest.Statement{SQL: mainSQL,
		Args: core.SearchMeaningQueryArgumentsForTest(asof.WithCut(ctx, cut), parameters, apitest.QueryVector(), w.Embedder.Identity())}, 0)}
	if main.Hit("ask", ask) != nil {
		t.Errorf("main's statement of a search of %s at the cut finds the seeded ask, want it missed as the head misses it", other)
	}
}
