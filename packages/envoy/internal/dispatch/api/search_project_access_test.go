package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const projectAccessWord = "quillwortage"

const projectAccessQuestion = "where is the quillwortage kept?"

type projectAccessFixture struct {
	handler  http.Handler
	database *store.Store
	served   *server
	answerer *scriptedAnswerer
	cut      asof.Cut
	items    map[string][]string
	token    string
}

func seedProjectAccess(t *testing.T, vault bool) projectAccessFixture {
	return seedProjectAccessWithAnswerer(t, vault, nil)
}

func seedProjectAccessWithAnswerer(t *testing.T, vault bool, custom Answerer) projectAccessFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &fakeEmbedder{vectors: map[string][]float32{projectAccessWord: queryVector()}}
	answerer := &scriptedAnswerer{searches: map[string][]string{projectAccessQuestion: {projectAccessWord}}}
	var answering Answerer = answerer
	if custom != nil {
		answering = custom
	}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, answerer: answering})
	database.TextVersionsReachMargin = asOfReachMargin
	fixture := projectAccessFixture{handler: handler, database: database, served: served, answerer: answerer,
		items: map[string][]string{}}
	projects := []string{"OPEN"}
	if vault {
		projects = append(projects, "VAULT")
	}
	axis := 2
	near := func() []float32 {
		axis++
		return angledVector(0.9, axis)
	}
	type window struct{ kind, owner string }
	var windows []window
	for _, project := range projects {
		title, spec := "The "+projectAccessWord+" survey", "Notes on the "+projectAccessWord+" survey."
		issue := createInteractionIssue(t, handler, project, title, spec)
		embedder.vectors[issueEmbeddingText(title, spec)] = near()
		ask := createSearchAsk(t, handler, issue.Key, "Where is the "+projectAccessWord+" kept?", "North shed", "South shed")
		answerSearchAsk(t, handler, ask, map[string]any{"text": "In the " + projectAccessWord + " shed."})
		message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The " + projectAccessWord + " arrived."}, "alice")
		comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A note on the " + projectAccessWord + "."}, "alice")
		document := createProjectDocument(t, handler, project, "Handbook", "# Handbook\n\nThe "+projectAccessWord+" handbook.\n")
		documentComment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
			map[string]any{"body": "On the " + projectAccessWord + " handbook."}, "alice")
		if documentComment.Code != http.StatusCreated {
			t.Fatalf("comment on %s's handbook: status=%d body=%s", project, documentComment.Code, documentComment.Body.String())
		}
		documentAsk := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
			map[string]any{"question": "Is the " + projectAccessWord + " handbook current?"}, "alice")
		if documentAsk.Code != http.StatusCreated {
			t.Fatalf("ask on %s's handbook: status=%d body=%s", project, documentAsk.Code, documentAsk.Body.String())
		}
		documentCommentID := decodeBody[model.Comment](t, documentComment).ID
		documentAskID := decodeBody[model.Ask](t, documentAsk).ID
		fixture.items[project] = []string{
			"issue " + issue.Key, "document " + issue.PrimaryArtifactID, "ask " + ask, "message " + message.ID,
			"comment " + comment.ID, "document " + document.ID, "comment " + documentCommentID, "ask " + documentAskID,
		}
		windows = append(windows, window{"ask_part", "ask/" + ask}, window{"message_block", "message/" + message.ID},
			window{"comment_block", "comment/" + comment.ID}, window{"comment_block", "comment/" + documentCommentID},
			window{"ask_part", "ask/" + documentAskID}, window{"document_block", issue.PrimaryArtifactID},
			window{"document_block", document.ID})
	}
	windowOwedOwners(t, deps)
	for _, window := range windows {
		embedWindowsAs(t, database, embedder, window.kind, window.owner, near())
	}
	processAllPending(t, database, embedder)
	seedMember(t, database, deps, "bob", "full", "")
	if vault {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the access writes: %v", err)
		}
		defer tx.Rollback(ctx)
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
			t.Fatalf("give VAULT to alice: %v", err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by, noWaitRestriction); err != nil {
			t.Fatalf("make VAULT private: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the access writes: %v", err)
		}
	}
	fixture.token = mintPersonalToken(t, handler, "alice", "reader", nil).Token
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	fixture.cut = databaseCut(t, database)
	fillTextVersionsPast(t, database, fixture.cut)
	if vault {
		seedVaultWalkCrowd(t, database, embedder)
	}
	return fixture
}

const projectAccessCrowd = 101

func seedVaultWalkCrowd(t *testing.T, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	ctx := context.Background()
	withoutEmbeddingsStamp(t, database, "seed VAULT's crowd of issue vectors", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select 'issue', 'VAULT-' || (9000 + n), 'an issue vector of VAULT', md5(n::text), md5(n::text), $1, $2::vector, now(), array['b1'], 'VAULT'
			from generate_series(1, $3) n
		`, embedder.Identity(), embed.Literal(angledVector(0.95, 2)), projectAccessCrowd); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update embeddings set project_key = null where kind = 'issue' and id = 'VAULT-1'`)
		return err
	})
}

func requireVaultWalkCrowd(t *testing.T, database *store.Store) {
	t.Helper()
	var crowd int
	var unlabelled bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from embeddings where kind = 'issue' and project_key = 'VAULT' and id like 'VAULT-9%'),
		       (select project_key is null from embeddings where kind = 'issue' and id = 'VAULT-1')
	`).Scan(&crowd, &unlabelled); err != nil {
		t.Fatalf("read VAULT's crowd: %v", err)
	}
	if crowd != projectAccessCrowd || !unlabelled {
		t.Fatalf("VAULT holds %d crowd vectors and VAULT-1's vector unlabelled %t, want %d and true", crowd, unlabelled, projectAccessCrowd)
	}
}

type projectAccessAnswer struct {
	hits      []string
	named     []string
	ranks     []string
	total     int
	reachable int
	degraded  string
}

func (f projectAccessFixture) search(t *testing.T, target, login string) projectAccessAnswer {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "token" {
		response = agentRequest(t, f.handler, http.MethodGet, target, nil, f.token)
	} else {
		response = dispatchRequest(t, f.handler, http.MethodGet, target, nil, login)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	var answer projectAccessAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, "/api/v2/") {
		page := decodeBody[searchResultsV2](t, response)
		results, answer.total, answer.reachable, answer.degraded = page.Items, page.Total, page.Reachable, page.Degraded
	} else {
		found := decodeBody[displaymodel.SearchResponse](t, response)
		results, answer.total, answer.reachable, answer.degraded = found.Results, found.Total, found.Reachable, found.Degraded
	}
	for _, result := range results {
		answer.hits = append(answer.hits, result.Kind+" "+result.ID)
		answer.named = append(answer.named, result.Owner.Project, result.Owner.Key, result.Href)
		answer.ranks = append(answer.ranks, fmt.Sprintf("%s %.9f", result.Kind, result.Rank))
	}
	slices.Sort(answer.ranks)
	return answer
}

func (f projectAccessFixture) asked(t *testing.T, login string) []going.Hit {
	t.Helper()
	body := map[string]any{"words": projectAccessQuestion}
	var response *httptest.ResponseRecorder
	if login == "token" {
		response = agentRequest(t, f.handler, http.MethodPost, "/api/v2/going-requests", body, f.token)
	} else {
		response = dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/going-requests", body, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("%s asks the answerer: status=%d body=%s", login, response.Code, response.Body.String())
	}
	f.served.detached.Wait()
	f.answerer.mu.Lock()
	defer f.answerer.mu.Unlock()
	hits, found := f.answerer.found[projectAccessWord]
	if !found || hits == nil {
		t.Fatalf("the answerer's search for %s found nothing or failed", login)
	}
	delete(f.answerer.found, projectAccessWord)
	return hits
}

func (f projectAccessFixture) related(t *testing.T, route, project, login string) *httptest.ResponseRecorder {
	t.Helper()
	switch route {
	case "GET v1":
		return dispatchRequest(t, f.handler, http.MethodGet,
			"/api/v1/projects/"+project+"/related?"+url.Values{"title": {projectAccessWord}}.Encode(), nil, login)
	case "POST v1":
		return dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/projects/"+project+"/related",
			map[string]any{"title": projectAccessWord}, login)
	}
	return dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/projects/"+project+"/related-searches?include=other_projects",
		map[string]any{"title": projectAccessWord}, login)
}

func suggestionItems(suggestions displaymodel.Suggestions) []string {
	var items []string
	for _, item := range append(slices.Clone(suggestions.Related), suggestions.OtherProjects...) {
		items = append(items, item.Kind+" "+item.ID+" "+item.Owner.Project)
	}
	return items
}

func namesVault(names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(name, "VAULT") })
}

func setVaultVisibility(t *testing.T, f projectAccessFixture, visibility string) {
	t.Helper()
	var restrict func(context.Context, pgx.Tx) error
	if visibility == model.ProjectPrivate {
		restrict = noWaitRestriction
	}
	accessWrite(t, f.database, "change VAULT's visibility", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, f.served.deps.Events, "VAULT", visibility, model.Actor{Kind: "user", ID: "alice"}, restrict)
		return err
	})
}

// TestPastTimeSearchUsesCurrentProjectAccess changes project access on either side of a cut.
// A nonmember can read the private-at-the-cut project once it is public, and cannot read the
// public-at-the-cut project after it becomes private. The owner is a positive control in both.
func TestPastTimeSearchUsesCurrentProjectAccess(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	privateCut := f.cut
	setVaultVisibility(t, f, model.ProjectPublic)

	check := func(cut asof.Cut, reader string, want bool) {
		t.Helper()
		for _, suffix := range []string{"", "&keywords_only=true"} {
			target := withAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(projectAccessWord)+"&project=VAULT"+suffix, cut)
			got := f.search(t, target, reader)
			if !want {
				if len(got.hits) != 0 || got.total != 0 || got.reachable != 0 || namesVault(got.named) {
					t.Errorf("%s reads VAULT at %s: hits %v, total %d, reachable %d, names %v", reader, target, got.hits, got.total, got.reachable, got.named)
				}
				continue
			}
			for _, item := range f.items["VAULT"] {
				if !slices.Contains(got.hits, item) {
					t.Errorf("%s reads %v at %s, want %s", reader, got.hits, target, item)
				}
			}
		}
	}
	check(privateCut, "bob", true)
	check(privateCut, "alice", true)

	awaitBackgroundWrites(t, f.served)
	safeHorizon(t, f.served)
	publicCut := databaseCut(t, f.database)
	fillTextVersionsPast(t, f.database, publicCut)
	setVaultVisibility(t, f, model.ProjectPrivate)
	check(publicCut, "bob", false)
	check(publicCut, "alice", true)
}

type accessTransitionResult struct {
	hits []going.Hit
	err  error
}

type accessTransitionAnswerer struct {
	first, second chan accessTransitionResult
	resume        chan struct{}
}

func (a *accessTransitionAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	hits, err := request.Search(ctx, projectAccessWord)
	a.first <- accessTransitionResult{hits: hits, err: err}
	if err != nil {
		return err
	}
	select {
	case <-a.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	hits, err = request.Search(ctx, projectAccessWord)
	a.second <- accessTransitionResult{hits: hits, err: err}
	if err != nil {
		return err
	}
	return emit(going.End(0, 0))
}

// TestAnswererUsesCurrentProjectAccessBetweenSearches changes the asker's access while one
// detached answer run is in progress. The first search is the positive control.
func TestAnswererUsesCurrentProjectAccessBetweenSearches(t *testing.T) {
	t.Parallel()
	answerer := &accessTransitionAnswerer{
		first: make(chan accessTransitionResult, 1), second: make(chan accessTransitionResult, 1), resume: make(chan struct{}, 1),
	}
	f := seedProjectAccessWithAnswerer(t, true, answerer)
	setVaultVisibility(t, f, model.ProjectPublic)
	defer close(answerer.resume)
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": projectAccessQuestion}, "bob")
	if response.Code != http.StatusCreated {
		t.Fatalf("ask answerer: status=%d body=%s", response.Code, response.Body.String())
	}
	first := testwait.Receive(t, "the first answerer search", answerer.first)
	if first.err != nil {
		t.Fatalf("first answerer search: %v", first.err)
	}
	for _, item := range f.items["VAULT"] {
		if !slices.ContainsFunc(first.hits, func(hit going.Hit) bool { return hit.Kind+" "+hit.ID == item }) {
			t.Errorf("first search returned %v, want %s while VAULT is public", first.hits, item)
		}
	}
	setVaultVisibility(t, f, model.ProjectPrivate)
	answerer.resume <- struct{}{}
	second := testwait.Receive(t, "the second answerer search", answerer.second)
	if second.err != nil {
		t.Fatalf("second answerer search: %v", second.err)
	}
	for _, hit := range second.hits {
		if slices.Contains(f.items["VAULT"], hit.Kind+" "+hit.ID) || strings.Contains(hit.Href, "VAULT") {
			t.Errorf("second search returned %s %s at %s after VAULT became private", hit.Kind, hit.ID, hit.Href)
		}
	}
	f.served.detached.Wait()
}

// TestSearchRefusesAnUnresolvedViewer holds the statement entry points to an explicit error
// before they read the database. A resolved restricted reader who sees no projects is valid:
// empty permissions must not be confused with a viewer that was never resolved.
func TestSearchRefusesAnUnresolvedViewer(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=quillwortage", nil)
	parameters := searchParameters{text: projectAccessWord, limit: searchDefaultLimit}
	empty := &server{}
	tests := []struct {
		name string
		run  func() error
	}{
		{"search", func() error {
			_, err := empty.runSearch(ctx, searchorigin.ForAnswerRun(request), parameters)
			return err
		}},
		{"keyword", func() error {
			_, err := empty.runKeywordSearch(ctx, parameters, searchStatementBound)
			return err
		}},
		{"meaning", func() error {
			_, err := empty.runMeaningSearch(ctx, parameters, readyEmbedding(queryVector()))
			return err
		}},
		{"related", func() error {
			_, err := empty.relatedSearch(ctx, nil, relatedKeywordStatement, "OPEN",
				model.Viewer{}, relatedTerms{TSQuery: "'quillwortage'"}, nil, false)
			return err
		}},
		{"other projects", func() error {
			_, err := empty.relatedOtherProjects(ctx, queryVector(), "OPEN", f.served.deps.Embedder.Identity(), model.Viewer{})
			return err
		}},
	}
	for _, test := range tests {
		if err := test.run(); !errors.Is(err, errSearchWithoutViewer) {
			t.Errorf("%s with no viewer: got %v, want the unresolved-viewer error", test.name, err)
		}
	}
	for _, viewer := range []func(context.Context) (model.Viewer, error){nil, fixedRelatedViewer(model.Viewer{})} {
		check, _ := f.served.runRelatedCheck(ctx, relatedInput{project: "OPEN", text: projectAccessWord, viewer: viewer}, time.Now())
		if check.Outcome != relatedNotMade || check.Missing != relatedSearchFailedMissing {
			t.Errorf("related check with no viewer: got %+v, want not made because search failed", check)
		}
	}
	seedExec(t, f.database, "a restricted member with no project", `insert into people (email, member_kind) values ('nobody@example.com', 'restricted')`)
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("nobody@example.com"))
	if err != nil || len(viewer.Sees) != 0 || !viewer.Restricted {
		t.Fatalf("resolve the restricted reader with no projects: viewer=%+v error=%v", viewer, err)
	}
	parameters.viewer = viewer
<<<<<<< 05a4f6ee
	found, err := f.served.runKeywordSearch(withRequestViewer(f.served.requestContext(ctx), model.BrowserActor("nobody@example.com")), parameters, searchStatementBound)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	found, err := f.served.runKeywordSearch(withRequestViewer(ctx, model.BrowserActor("nobody@example.com")), parameters, searchStatementBound)
=======
	reading := f.served.requestContext(withRequestViewer(ctx, model.BrowserActor("nobody@example.com")))
	found, err := f.served.runKeywordSearch(reading, parameters, searchStatementBound)
>>>>>>> origin/legion/i19-e812
	if err != nil || found.Total != 0 {
		t.Errorf("resolved reader of no projects: answer=%+v error=%v", found, err)
	}
}

func TestHiddenNumericIssueKeysChangeNoPublishedRank(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	visible := createInteractionIssue(t, handler, "ZULU", "Visible roster", "Crew notes.")
	seedMember(t, database, deps, "bob", "full", "")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	fixture := projectAccessFixture{handler: handler, database: database, served: served}
	targets := []string{
		"/api/v1/search?q=1&kind=issue&keywords_only=true",
		"/api/v2/search-results?q=1&kind=issue&keywords_only=true",
	}
	before := make([]projectAccessAnswer, len(targets))
	for index, target := range targets {
		before[index] = fixture.search(t, target, "bob")
		if !slices.Equal(before[index].hits, []string{"issue " + visible.Key}) ||
			!slices.Equal(before[index].ranks, []string{"issue 1.500000000"}) ||
			before[index].total != 1 || before[index].reachable != 1 {
			t.Fatalf("%s before the hidden issue: %+v; want only %s at rank 1.5, total 1, reachable 1",
				target, before[index], visible.Key)
		}
	}

	hidden := createInteractionIssue(t, handler, "ALPHA", "Hidden roster", "Other crew notes.")
	accessWrite(t, database, "hide the earlier numeric key", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "ALPHA", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "ALPHA", model.ProjectPrivate, by)
		return err
	})
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	for index, target := range targets {
		got := fixture.search(t, target, "bob")
		if !slices.Equal(got.hits, before[index].hits) || !slices.Equal(got.named, before[index].named) ||
			!slices.Equal(got.ranks, before[index].ranks) || got.total != before[index].total ||
			got.reachable != before[index].reachable || got.degraded != before[index].degraded {
			t.Errorf("%s changes after the hidden issue: before=%+v after=%+v", target, before[index], got)
		}
		owner := fixture.search(t, target, "alice")
		if !slices.Equal(owner.hits, []string{"issue " + hidden.Key, "issue " + visible.Key}) ||
			!slices.Equal(owner.ranks, []string{"issue 1.333333333", "issue 1.500000000"}) ||
			owner.total != 2 || owner.reachable != 2 {
			t.Errorf("%s as the owner: %+v; want %s then %s at ranks 1.5 and 1.333333333, total 2, reachable 2",
				target, owner, hidden.Key, visible.Key)
		}
	}
}

func TestNumericIssueKeysKeepExplicitPrecedenceAndProjectNarrowing(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "ZULU", "1 visible roster", "Crew notes.")
	createInteractionIssue(t, handler, "BRAVO", "1 harbour roster", "Dock notes.")
	createInteractionIssue(t, handler, "ZULU2", "1 hidden roster", "Other crew notes.")
	seedExec(t, database, "the longer explicit key", `update projects set next_number = 21 where key = 'ZULU'`)
	if key := createSearchIssue(t, handler, "ZULU", "Numbered roster", "Survey notes."); key != "ZULU-21" {
		t.Fatalf("created %s, want ZULU-21", key)
	}
	seedMember(t, database, deps, "bob", "full", "")
	accessWrite(t, database, "hide the first compact key", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "ZULU2", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "ZULU2", model.ProjectPrivate, by)
		return err
	})
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)

	cases := []struct {
		name  string
		query string
		login string
		ids   []string
		ranks []string
	}{
		{"readable project order", "q=1", "bob",
			[]string{"BRAVO-1", "ZULU-1"}, []string{"1.500000000", "1.333333333"}},
		{"number context keeps other projects", "q=1&number_project=ZULU", "bob",
			[]string{"ZULU-1", "BRAVO-1"}, []string{"1.500000000", ""}},
		{"project filter", "q=1&project=BRAVO", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"project overrides number context", "q=1&project=BRAVO&number_project=ZULU", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"explicit key overrides number context", "q=bravo1&number_project=ZULU", "bob",
			[]string{"BRAVO-1"}, []string{"1.500000000"}},
		{"hidden compact key keeps its position", "q=zulu21", "bob",
			[]string{"ZULU-21"}, []string{"1.333333333"}},
		{"authorized compact key order", "q=zulu21", "alice",
			[]string{"ZULU2-1", "ZULU-21"}, []string{"1.500000000", "1.333333333"}},
		{"project filter keeps explicit positions", "q=zulu21&project=ZULU&number_project=BRAVO", "alice",
			[]string{"ZULU-21"}, []string{"1.333333333"}},
	}
	for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
		for _, test := range cases {
			t.Run(route+"/"+test.name, func(t *testing.T) {
				target := route + "?" + test.query + "&kind=issue&keywords_only=true"
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, test.login)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: status=%d body=%s", target, test.login, response.Code, response.Body.String())
				}
				var results []displaymodel.SearchResult
				var total, reachable int
				if route == "/api/v2/search-results" {
					page := decodeBody[searchResultsV2](t, response)
					results, total, reachable = page.Items, page.Total, page.Reachable
				} else {
					page := decodeBody[displaymodel.SearchResponse](t, response)
					results, total, reachable = page.Results, page.Total, page.Reachable
				}
				if len(results) != len(test.ids) || total != len(test.ids) || reachable != len(test.ids) {
					t.Fatalf("results=%+v total=%d reachable=%d; want %v, total %d, reachable %d",
						results, total, reachable, test.ids, len(test.ids), len(test.ids))
				}
				for index, result := range results {
					if result.Kind != "issue" || result.ID != test.ids[index] {
						t.Errorf("result %d = %s %s, want issue %s", index, result.Kind, result.ID, test.ids[index])
					}
					if want := test.ranks[index]; want != "" {
						if got := fmt.Sprintf("%.9f", result.Rank); got != want {
							t.Errorf("%s rank = %s, want %s", result.ID, got, want)
						}
					} else if !(result.Rank > 0 && result.Rank < 1) {
						t.Errorf("%s rank = %g, want an ordinary keyword rank between 0 and 1", result.ID, result.Rank)
					}
				}
			})
		}
	}
	t.Run("a numeric text match with no numbered issue", func(t *testing.T) {
		comment := createThreadComment(t, handler, "ZULU-1", map[string]any{"body": "Manifest 47291 arrived."}, "alice")
		awaitBackgroundWrites(t, served)
		drainSearchItems(t, t.Context(), database)
		for _, route := range []string{"/api/v1/search", "/api/v2/search-results"} {
			target := route + "?q=47291&keywords_only=true"
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			var results []displaymodel.SearchResult
			var total, reachable int
			if route == "/api/v2/search-results" {
				page := decodeBody[searchResultsV2](t, response)
				results, total, reachable = page.Items, page.Total, page.Reachable
			} else {
				page := decodeBody[displaymodel.SearchResponse](t, response)
				results, total, reachable = page.Results, page.Total, page.Reachable
			}
			if len(results) != 1 || total != 1 || reachable != 1 {
				t.Fatalf("%s: results=%+v total=%d reachable=%d; want only comment %s, total=1, reachable=1",
					target, results, total, reachable, comment.ID)
			}
			if result := results[0]; result.Kind != "comment" || result.ID != comment.ID || result.Owner.Key != "ZULU-1" {
				t.Errorf("%s: result=%+v; want actual comment %s on ZULU-1, not a named issue", target, result, comment.ID)
			}
		}
	})
}

// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead: search, past-time search, the
// related-item check and the answerer hold every item to the projects their caller may read now
// (access.Resolve over the request's credential), before any candidate limit, count or rank.
// VAULT is private and alice's, and each of its items matches every search below. bob, a full
// member, reads no VAULT item in any route form or statement shape, no hit names VAULT, and every
// count he reads is the count he reads where VAULT was never written; alice reads VAULT's items,
// which is what shows each read can see them. alice's personal token, whose list names no
// project, reads as bob does.
// If this test fails because it is brittle, delete it.
func TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	held := seedProjectAccess(t, true)
	absent := seedProjectAccess(t, false)
	vault := held.items["VAULT"]
	requireVaultWalkCrowd(t, held.database)
	word := url.QueryEscape(projectAccessWord)

	type targetCase struct {
		name           string
		target         string
		everyVaultItem bool
		excludesVault  bool
	}
	present := []targetCase{
		{name: "/api/v1/search the word", target: "/api/v1/search?q=" + word, everyVaultItem: true},
		{name: "/api/v1/search conditions alone, keywords only", target: "/api/v1/search?q=the+-ferryboat&keywords_only=true", everyVaultItem: true},
		{name: "/api/v1/search the word, keywords only", target: "/api/v1/search?q=" + word + "&keywords_only=true"},
		{name: "/api/v1/search within VAULT", target: "/api/v1/search?q=" + word + "&project=VAULT"},
		{name: "/api/v1/search within VAULT, keywords only", target: "/api/v1/search?q=" + word + "&project=VAULT&keywords_only=true"},
		{name: "/api/v1/search within OPEN", target: "/api/v1/search?q=" + word + "&project=OPEN", excludesVault: true},
		{name: "/api/v1/search the word in triage", target: "/api/v1/search?q=" + word + "&status=triage"},
		{name: "/api/v1/search asks and messages alone", target: "/api/v1/search?q=" + word + "&kind=ask&kind=message"},
		{name: "/api/v1/search VAULT's issue key", target: "/api/v1/search?q=VAULT-1"},
		{name: "/api/v1/search a bare number", target: "/api/v1/search?q=1"},
		{name: "/api/v1/search/results the word", target: "/api/v1/search/results?q=" + word},
		{name: "/api/v1/search/results the word, keywords only", target: "/api/v1/search/results?q=" + word + "&keywords_only=true"},
		{name: "/api/v2/search-results the word", target: "/api/v2/search-results?q=" + word, everyVaultItem: true},
		{name: "/api/v2/search-results the word, keywords only", target: "/api/v2/search-results?q=" + word + "&keywords_only=true"},
		{name: "/api/v2/search-results within VAULT", target: "/api/v2/search-results?q=" + word + "&project=VAULT"},
		{name: "/api/v2/search-results within OPEN and VAULT", target: "/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT"},
		{name: "/api/v2/search-results within OPEN and VAULT, keywords only", target: "/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT&keywords_only=true"},
		{name: "/api/v2/search-results in a window of time", target: "/api/v2/search-results?q=" + word + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z"},
	}
	past := []targetCase{
		{name: "at the cut: /api/v1/search/results the word", target: "/api/v1/search/results?q=" + word, everyVaultItem: true},
		{name: "at the cut: /api/v1/search/results the word, keywords only", target: "/api/v1/search/results?q=" + word + "&keywords_only=true"},
		{name: "at the cut: /api/v1/search/results within VAULT", target: "/api/v1/search/results?q=" + word + "&project=VAULT"},
		{name: "at the cut: /api/v1/search/results the word in triage", target: "/api/v1/search/results?q=" + word + "&status=triage"},
		{name: "at the cut: /api/v1/search/results VAULT's issue key", target: "/api/v1/search/results?q=VAULT-1"},
	}
	type read struct {
		targetCase
		absentTarget string
	}
	var reads []read
	for _, target := range present {
		reads = append(reads, read{targetCase: target, absentTarget: target.target})
	}
	for _, target := range past {
		absentTarget := withAsOf(t, target.target, absent.cut)
		target.target = withAsOf(t, target.target, held.cut)
		reads = append(reads, read{targetCase: target, absentTarget: absentTarget})
	}
	t.Run("reads", func(t *testing.T) {
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				t.Parallel()
				never := absent.search(t, read.absentTarget, "bob")
				for _, reader := range []string{"bob", "token"} {
					got := held.search(t, read.target, reader)
					for _, hit := range got.hits {
						if slices.Contains(vault, hit) {
							t.Errorf("%s reads VAULT's %s", reader, hit)
						}
					}
					if namesVault(got.named) {
						t.Errorf("%s reads hits that name VAULT: %v", reader, got.named)
					}
					if got.total != never.total || got.reachable != never.reachable || len(got.hits) != len(never.hits) || got.degraded != never.degraded {
						t.Errorf("%s reads %d hits, total %d, reachable %d, degraded %q; where VAULT was never written %d, %d, %d, %q",
							reader, len(got.hits), got.total, got.reachable, got.degraded, len(never.hits), never.total, never.reachable, never.degraded)
					}
					if !slices.Equal(got.ranks, never.ranks) {
						t.Errorf("%s reads hits ranked %v; where VAULT was never written %v", reader, got.ranks, never.ranks)
					}
				}
				if read.excludesVault {
					return
				}
				alice := held.search(t, read.target, "alice")
				if alice.total <= never.total {
					t.Errorf("alice reads a total of %d, and bob %d: VAULT's items are not counted for the person who may read them", alice.total, never.total)
				}
				if read.everyVaultItem {
					for _, item := range vault {
						if !slices.Contains(alice.hits, item) {
							t.Errorf("alice reads %v, want VAULT's %s among them", alice.hits, item)
						}
					}
				}
			})
		}
	})

	t.Run("the filtered branch no route sends", func(t *testing.T) {
		ctx := context.Background()
		bob := model.Actor{Kind: "user", ID: "bob"}
		answer := func(fixture projectAccessFixture, project string, scoped bool) statementAnswer {
			t.Helper()
			viewer, err := access.Resolve(ctx, fixture.database.Pool, model.BrowserActor("bob"))
			if err != nil {
				t.Fatalf("resolve what bob may read: %v", err)
			}
			parameters := searchParameters{text: projectAccessWord, project: project, status: "triage",
				limit: searchMaxLimit, who: bob, viewer: viewer}
			statement := parameters.kinds.statements().meaningEvery
			if scoped {
				statement = parameters.kinds.statements().meaningScoped
			}
			arguments := presentMeaningArguments(t, ctx, fixture.database, parameters, queryVector(), fixture.served.deps.Embedder.Identity())
			return readStatementAnswer(t, ctx, fixture.database, statement, arguments, nil)
		}
		vaultItems := make([]string, 0, len(vault))
		for _, item := range vault {
			vaultItems = append(vaultItems, strings.Replace(item, " ", "/", 1))
		}
		every, never := answer(held, "", false), answer(absent, "", false)
		if leaked := slices.DeleteFunc(slices.Clone(every.items), func(item string) bool { return !slices.Contains(vaultItems, item) }); len(leaked) > 0 {
			t.Errorf("the statement of every project, filtered by status, answers bob VAULT's %v", leaked)
		}
		if every.total != never.total || every.reachable != never.reachable || len(every.items) != len(never.items) {
			t.Errorf("the statement of every project, filtered by status, answers bob %d items, total %d, reachable %d; where VAULT was never written %d, %d, %d",
				len(every.items), every.total, every.reachable, len(never.items), never.total, never.reachable)
		}
		if scoped := answer(held, "VAULT", true); len(scoped.items) != 0 || scoped.total != 0 {
			t.Errorf("the statement of VAULT, filtered by status, answers bob %v, total %d, want nothing", scoped.items, scoped.total)
		}
	})

	t.Run("any query word", func(t *testing.T) {
		open := createSearchIssue(t, held.handler, "OPEN", "grelk", "")
		secret := createSearchIssue(t, held.handler, "VAULT", "zarvex", "")
		target := "/api/v1/search?q=zarvex+grelk&keywords_only=true"
		bob, alice := held.search(t, target, "bob"), held.search(t, target, "alice")
		if !slices.Contains(bob.hits, "issue "+open) || slices.Contains(bob.hits, "issue "+secret) || namesVault(bob.named) {
			t.Errorf("bob's BM25 answer = %+v; want OPEN's matching issue and no VAULT item", bob)
		}
		if !slices.Contains(alice.hits, "issue "+open) || !slices.Contains(alice.hits, "issue "+secret) || alice.total <= bob.total {
			t.Errorf("alice's BM25 answer = %+v, bob's = %+v; want both issues and a greater total", alice, bob)
		}
	})

	t.Run("search coverage", func(t *testing.T) {
		fillCoverageCounts(t, held.database)
		fillCoverageCounts(t, absent.database)
		for _, target := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
			if refused := dispatchRequest(t, held.handler, http.MethodGet, target, nil, "bob"); refused.Code != http.StatusNotFound ||
				!strings.Contains(refused.Body.String(), `"code":"NOT_FOUND"`) {
				t.Errorf("bob reads %s: status=%d body=%s, want 404 NOT_FOUND", target, refused.Code, refused.Body.String())
			}
			if answered := dispatchRequest(t, held.handler, http.MethodGet, target, nil, "alice"); answered.Code != http.StatusOK {
				t.Errorf("alice reads %s: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
			if answered := dispatchRequest(t, absent.handler, http.MethodGet, target, nil, "bob"); answered.Code != http.StatusOK {
				t.Errorf("bob reads %s where no project is private: status=%d body=%s, want 200", target, answered.Code, answered.Body.String())
			}
		}
	})

	for _, route := range []string{"GET v1", "POST v1", "POST v2"} {
		t.Run("related "+route, func(t *testing.T) {
			refused, nobody := held.related(t, route, "VAULT", "bob"), held.related(t, route, "NOSUCH", "bob")
			if refused.Code != http.StatusNotFound || refused.Code != nobody.Code || refused.Body.String() != nobody.Body.String() {
				t.Errorf("bob's check of VAULT answers %d %s; of a project nobody holds %d %s",
					refused.Code, refused.Body.String(), nobody.Code, nobody.Body.String())
			}
			if own := held.related(t, route, "VAULT", "alice"); own.Code != http.StatusOK {
				t.Errorf("alice's check of VAULT: status=%d body=%s", own.Code, own.Body.String())
			} else if items := suggestionItems(decodeBody[displaymodel.Suggestions](t, own)); !namesVault(items) {
				t.Errorf("alice's check of VAULT offers %v, want VAULT's items", items)
			}
			bob := held.related(t, route, "OPEN", "bob")
			if bob.Code != http.StatusOK {
				t.Fatalf("bob's check of OPEN: status=%d body=%s", bob.Code, bob.Body.String())
			}
			offered := decodeBody[displaymodel.Suggestions](t, bob)
			if items := suggestionItems(offered); namesVault(items) {
				t.Errorf("bob's check of OPEN offers %v, which names VAULT", items)
			}
			if never := decodeBody[displaymodel.Suggestions](t, absent.related(t, route, "OPEN", "bob")); len(offered.Related) != len(never.Related) ||
				len(offered.OtherProjects) != len(never.OtherProjects) || offered.Search != never.Search {
				t.Errorf("bob's check of OPEN offers %v by %s; where VAULT was never written %v by %s",
					suggestionItems(offered), offered.Search, suggestionItems(never), never.Search)
			}
			if route == "GET v1" {
				return
			}
			alice := decodeBody[displaymodel.Suggestions](t, held.related(t, route, "OPEN", "alice"))
			if !slices.ContainsFunc(alice.OtherProjects, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Project == "VAULT" }) {
				t.Errorf("alice's check of OPEN offers the other projects' %v by %s, want VAULT's answered question",
					suggestionItems(alice), alice.Search)
			}
		})
	}

	t.Run("answerer", func(t *testing.T) {
		never := absent.asked(t, "bob")
		for _, reader := range []string{"bob", "token"} {
			hits := held.asked(t, reader)
			if len(hits) != len(never) {
				t.Errorf("the answerer's search for %s finds %d hits; where VAULT was never written %d", reader, len(hits), len(never))
			}
			for _, hit := range hits {
				if slices.Contains(vault, hit.Kind+" "+hit.ID) || strings.Contains(hit.Href, "VAULT") {
					t.Errorf("the answerer's search for %s finds VAULT's %s %s at %s", reader, hit.Kind, hit.ID, hit.Href)
				}
			}
		}
		alice := held.asked(t, "alice")
		for _, item := range vault {
			if !slices.ContainsFunc(alice, func(hit going.Hit) bool { return hit.Kind+" "+hit.ID == item }) {
				t.Errorf("the answerer's search for alice finds %v, want VAULT's %s among them", alice, item)
			}
		}
	})

	t.Run("an ask's check", func(t *testing.T) {
		for _, writer := range []string{"bob", "alice"} {
			response := dispatchRequest(t, held.handler, http.MethodPost, "/api/v1/issues/OPEN-1/asks",
				map[string]any{"question": projectAccessWord}, writer)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s asks on OPEN-1: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			offered := decodeBody[struct {
				Advice struct {
					Suggestions displaymodel.Suggestions `json:"suggestions"`
				} `json:"advice"`
			}](t, response).Advice.Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask on OPEN is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
	t.Run("an ask block's check", func(t *testing.T) {
		spec := strings.TrimPrefix(held.items["OPEN"][1], "document ")
		for _, writer := range []string{"bob", "alice"} {
			response := dispatchRequest(t, held.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits",
				insertAtEnd(":::ask{#asked-by-"+writer+"}\n"+projectAccessWord+"\n:::"), writer)
			if response.Code != http.StatusOK {
				t.Fatalf("%s adds an ask block to OPEN-1's spec: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			checks, present := decisionBlockChecksOf(t, response)
			if !present || len(checks) != 1 || checks[0].Suggestions == nil {
				t.Fatalf("%s's edit answers decision_block_checks %+v (present %t), want one with its suggestions", writer, checks, present)
			}
			offered := *checks[0].Suggestions
			if vaultOffered := namesVault(suggestionItems(offered)); vaultOffered != (writer == "alice") {
				t.Errorf("%s's ask block on OPEN-1's spec is offered %v by %s; want VAULT's answered question offered to alice alone",
					writer, suggestionItems(offered), offered.Search)
			}
		}
	})
}

<<<<<<< 05a4f6ee
// TestASearchReadsARowOfNoProjectByItsOwnersRule keeps projectless words readable to full
// members and their canonical person parties, regardless of unrelated private projects.
// The broker credential proves alice, who authored both rows; its session name grants no access.
func TestASearchReadsARowOfNoProjectByItsOwnersRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const meaningQuery = "lodestarmeaning"
	embedder := &fakeEmbedder{vectors: map[string][]float32{meaningQuery: queryVector()}}
	rig := newBrokerTokenRigOn(t, testServerOptions{embedder: embedder})
	handler, database, deps := rig.handler, rig.database, rig.deps
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, "bob", "full", "")
	by := model.Actor{Kind: "user", ID: "alice"}
	fileComment := seedConversationFileComment(t, database)
	var fileAsk string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select a.id, '{"kind":"user","id":"alice"}', 'Where is the spare key kept?' from artifacts a where a.session_id = $1
		returning id::text
	`, conversationSession).Scan(&fileAsk); err != nil {
		t.Fatalf("store an ask on the conversation's file: %v", err)
	}
	seedExec(t, database, "the ask's window, at the query's own vector", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', 'ask/' || $1 || '#b1', 'Where is the spare key kept?', 'spare', 'spare', $2, $3::vector, now(), array['b1'])
	`, fileAsk, embedder.Identity(), embed.Literal(queryVector()))
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-the-broker-proved-for-the-conversations-session"
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Session = "alice", conversationSession
	rig.broker.Says(sessionToken, answer)
	reads := func(reader, target, kind, id string) bool {
		t.Helper()
		response := httptest.NewRecorder()
		if reader == "alice's broker credential" {
			handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, sessionToken, nil))
		} else {
			response = dispatchRequest(t, handler, http.MethodGet, target, nil, reader)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", reader, response.Code, response.Body.String())
		}
		return slices.ContainsFunc(decodeBody[displaymodel.SearchResponse](t, response).Results, func(result displaymodel.SearchResult) bool {
			return result.Kind == kind && result.ID == id
		})
	}
	check := func(state string, rows []struct {
		reader string
		want   bool
	}) {
		t.Helper()
		for _, row := range rows {
			if got := reads(row.reader, "/api/v1/search?q=zebraquill&keywords_only=true", "comment", fileComment); got != row.want {
				t.Errorf("%s, %s reads the comment on the conversation's file: %t, want %t", state, row.reader, got, row.want)
			}
			if got := reads(row.reader, "/api/v1/search?q="+meaningQuery, "ask", fileAsk); got != row.want {
				t.Errorf("%s, %s reads the ask on the conversation's file by its meaning: %t, want %t", state, row.reader, got, row.want)
			}
		}
	}
	check("while no project is private", []struct {
		reader string
		want   bool
	}{{"alice's broker credential", true}, {"bob", true}, {carol, false}})
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	check("once HOME is private", []struct {
		reader string
		want   bool
	}{{"alice's broker credential", true}, {"bob", true}, {carol, false}})
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
// TestASearchReadsARowOfNoProjectByItsOwnersRule keeps projectless words readable to full
// members and their canonical person parties, regardless of unrelated private projects.
// The broker credential proves alice, who authored both rows; its session name grants no access.
func TestASearchReadsARowOfNoProjectByItsOwnersRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const meaningQuery = "lodestarmeaning"
	embedder := &fakeEmbedder{vectors: map[string][]float32{meaningQuery: queryVector()}}
	rig := newBrokerTokenRigOn(t, testServerOptions{embedder: embedder})
	handler, database, deps := rig.handler, rig.database, rig.deps
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedMember(t, database, deps, carol, "restricted", "HOME")
	seedMember(t, database, deps, "bob", "full", "")
	by := model.Actor{Kind: "user", ID: "alice"}
	fileComment := seedConversationFileComment(t, database)
	var fileAsk string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select a.id, '{"kind":"user","id":"alice"}', 'Where is the spare key kept?' from artifacts a where a.session_id = $1
		returning id::text
	`, conversationSession).Scan(&fileAsk); err != nil {
		t.Fatalf("store an ask on the conversation's file: %v", err)
	}
	seedExec(t, database, "the ask's window, at the query's own vector", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('ask_part', 'ask/' || $1 || '#b1', 'Where is the spare key kept?', 'spare', 'spare', $2, $3::vector, now(), array['b1'])
	`, fileAsk, embedder.Identity(), embed.Literal(queryVector()))
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-the-broker-proved-for-the-conversations-session"
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Session = "alice", conversationSession
	rig.broker.Says(sessionToken, answer)
	reads := func(reader, target, kind, id string) bool {
		t.Helper()
		response := httptest.NewRecorder()
		if reader == "alice's broker credential" {
			handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, sessionToken, nil))
		} else {
			response = dispatchRequest(t, handler, http.MethodGet, target, nil, reader)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", reader, response.Code, response.Body.String())
		}
		return slices.ContainsFunc(decodeBody[displaymodel.SearchResponse](t, response).Results, func(result displaymodel.SearchResult) bool {
			return result.Kind == kind && result.ID == id
		})
	}
	check := func(state string, rows []struct {
		reader string
		want   bool
	}) {
		t.Helper()
		for _, row := range rows {
			if got := reads(row.reader, "/api/v1/search?q=zebraquill&keywords_only=true", "comment", fileComment); got != row.want {
				t.Errorf("%s, %s reads the comment on the conversation's file: %t, want %t", state, row.reader, got, row.want)
			}
			if got := reads(row.reader, "/api/v1/search?q="+meaningQuery, "ask", fileAsk); got != row.want {
				t.Errorf("%s, %s reads the ask on the conversation's file by its meaning: %t, want %t", state, row.reader, got, row.want)
			}
		}
	}
	check("while no project is private", []struct {
		reader string
		want   bool
	}{{"alice's broker credential", true}, {"bob", true}, {carol, false}})
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, by)
		return err
	})
	check("once HOME is private", []struct {
		reader string
		want   bool
	}{{"alice's broker credential", true}, {"bob", true}, {carol, false}})
}

=======
>>>>>>> origin/legion/i19-e812
// TestTheOtherProjectsLegOffersNoQuestionReservedForItsAuthor: the related-item check's
// cross-project leg reads its questions as the check's other statements read their rows, as a
// credential that proves no author (refs.VisibleKind, relatedSearch), so an answered question of
// another project that its author keeps to herself is offered to nobody, her included, beside one
// every reader of its project reads, which is offered.
func TestTheOtherProjectsLegOffersNoQuestionReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	embedder := &fakeEmbedder{vectors: map[string][]float32{projectAccessWord: queryVector()}}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	side := createInteractionIssue(t, handler, "SIDE", "Side notes", "Notes on the side.")
	shared := createSearchAsk(t, handler, side.Key, "Where is the "+projectAccessWord+" kept?", "North shed", "South shed")
	answerSearchAsk(t, handler, shared, map[string]any{"text": "In the north shed."})
	reserved := createSearchAsk(t, handler, side.Key, "When was the "+projectAccessWord+" moved?", "Spring", "Autumn")
	answerSearchAsk(t, handler, reserved, map[string]any{"text": "In the spring."})
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+shared, angledVector(0.9, 2))
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+reserved, angledVector(0.9, 3))
	processAllPending(t, database, embedder)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reserved question's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: graphstore.KindAsk, ID: reserved, Supertag: graphstore.KindAsk, State: graphstore.StateLive,
		MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("keep alice's question to herself: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reserved question's write: %v", err)
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/HOME/related", map[string]any{"title": projectAccessWord}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("alice's check of HOME: status=%d body=%s", response.Code, response.Body.String())
	}
	offered := decodeBody[displaymodel.Suggestions](t, response)
	var asks []string
	for _, item := range offered.OtherProjects {
		asks = append(asks, item.ID)
	}
	if !slices.Contains(asks, shared) {
		t.Fatalf("the check offers the other projects' %v by %s, want SIDE's shared question %s among them", asks, offered.Search, shared)
	}
	if slices.Contains(asks, reserved) {
		t.Errorf("the check offers %s, a question its author keeps to herself, among %v", reserved, asks)
	}
}

// TestAWritesCheckReadsItsCallersAccessWithinItsAllowance: a write's related-item check reads its
// writer's access as its own first read, under the check's allowance and inside its time
// (relatedInput.viewer), so a read of that access that waits on a lock past the allowance
// answers the check not made, for time, and records it so, rather than holding the write's answer
// for as long as the lock is held.
func TestAWritesCheckReadsItsCallersAccessWithinItsAllowance(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "SLOWACC")
	source := createSearchIssue(t, handler, "SLOWACC", "Zymurgy ledger totals drift", "")
	awaitTermStatsRefresh(t, served, "SLOWACC")
	srv := directServer(deps)
	srv.suggestionTimeout = 500 * time.Millisecond
	clk := clocktest.New(fakeClockEpoch)
	srv.deps.Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table people in access exclusive mode"); err != nil {
		t.Fatalf("lock people: %v", err)
	}
	writer := context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.BrowserActor("alice"), human: true})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil).WithContext(writer)
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- srv.relatedCheckOf(request, relatedInput{
			project: "SLOWACC", text: "Zymurgy ledger totals drift",
			source: suggestionSource{kind: "issue", issueKey: source, actor: model.Actor{Kind: "user", ID: "alice"}},
			record: true,
		})
	}()
	waitForDatabaseLocks(t, lockTx, 1)
	moveToRelatedAllowance(t, clk, srv.suggestionTimeout)
	suggestions := testwait.Receive(t, "the check's answer once its allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if want := relatedAccessTimedOut + "500ms"; suggestions.Outcome != relatedNotMade || suggestions.Missing != want {
		t.Fatalf("suggestions = %+v, want not made, missing %q", suggestions, want)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'timeout'", source)
	if len(rows) != 1 || rows[0].TotalMS < 500 {
		t.Fatalf("related_checks timeout rows for %s = %+v, want one that took the 500ms allowance", source, rows)
	}
}

// TestAnUnlabelledVectorOfAProjectTheCallerMayNotReadTakesNoCandidatePlace: the issue arm's walk
// takes labelled vectors of the projects its caller may read, and the vectors the label fill has
// not reached are read through their issue before a limit of their own (meaning_issue_unlabelled),
// so 101 issues of VAULT whose vectors are nearer the query than OPEN's issue and carry no label
// push nothing out of bob's answer: bob reads the same items and the same total with them
// unlabelled as with them labelled, OPEN-1 among them, in a generic plan and in a custom one.
func TestAnUnlabelledVectorOfAProjectTheCallerMayNotReadTakesNoCandidatePlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := seedProjectAccess(t, true)
	seedExec(t, held.database, "VAULT's crowd as real issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'VAULT-' || (9000 + n), 'VAULT', 9000 + n, 'A private routine issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $1) n`, projectAccessCrowd)
	viewer, err := access.Resolve(ctx, held.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve what bob may read: %v", err)
	}
	parameters := searchParameters{text: "nonmatchingprojectword", limit: searchMaxLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	arguments := presentMeaningArguments(t, ctx, held.database, parameters, queryVector(), held.served.deps.Embedder.Identity())
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		settings := []string{"set local plan_cache_mode = " + mode}
		seedExec(t, held.database, "label VAULT's crowd", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id like 'VAULT-9%'`)
		labelled := readStatementAnswer(t, ctx, held.database, searchKinds(0).statements().meaningEvery, arguments, settings)
		unlabelEmbeddings(t, held.database, `kind = 'issue' and id like 'VAULT-9%'`)
		unlabelled := readStatementAnswer(t, ctx, held.database, searchKinds(0).statements().meaningEvery, arguments, settings)
		if !slices.Contains(labelled.items, "issue/OPEN-1") {
			t.Fatalf("%s: bob reads %v with VAULT's crowd labelled, want issue/OPEN-1 among them, which the comparison needs", mode, labelled.items)
		}
		if !slices.Equal(unlabelled.items, labelled.items) || unlabelled.total != labelled.total {
			t.Errorf("%s: bob reads %v, total %d, with VAULT's crowd unlabelled; %v, total %d, with it labelled",
				mode, unlabelled.items, unlabelled.total, labelled.items, labelled.total)
		}
	}
}
