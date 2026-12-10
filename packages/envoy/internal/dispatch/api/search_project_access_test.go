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

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// everyProjectViewer is the viewer a test that calls a search or a related-item check below its
// route binds: the server's own, which sees every project (model.ServerViewer), so such a test
// answers what it answered before every search held its rows to its caller's projects, the rule
// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead holds the routes to.
var everyProjectViewer = *model.ServerViewer

// withoutViewer is a search statement's arguments (searchQueryArguments,
// searchMeaningQueryArguments) less the caller's viewer, which they bind last: the arguments of a
// statement of main's, frozen before every search held its rows to its caller's projects, that a
// test compares a statement with.
func withoutViewer(arguments []any) []any {
	return slices.Clone(arguments[:len(arguments)-1])
}

// projectAccessWord is the word every item of the project access fixture holds in its text, rare
// enough that a search for it names those items and nothing else, and the text whose embedding
// is the query's own (queryVector), which every item's windows are embedded near.
const projectAccessWord = "quillwortage"

// projectAccessQuestion is the question each caller asks the answerer, which searches
// projectAccessWord (scriptedAnswerer).
const projectAccessQuestion = "where is the quillwortage kept?"

// projectAccessFixture is a server holding OPEN, a public project, and, where it was seeded with
// it, VAULT, a private project alice owns. Each holds the same items, each holding
// projectAccessWord and embedded near the query: an issue with its spec, an answered ask, a
// message and a comment on the issue, and a project document with a comment and an ask on it.
// bob is a full member, so an open reader who sees OPEN and not VAULT; alice sees both at her
// browser, and her personal token, whose list names no project, sees no private project.
//
// VAULT also holds what a meaning walk that read no project access would spend its limit on:
// projectAccessCrowd issue vectors labelled VAULT, nearer the query than any issue, more than the
// issue walk takes ($7, contracts.SearchKindDepth), and VAULT-1's own issue vector with no label,
// as a row the label fill has not reached, which only the arm's test above the walk can hold.
type projectAccessFixture struct {
	handler  http.Handler
	database *store.Store
	served   *server
	answerer *scriptedAnswerer
	cut      asof.Cut
	// items is each project's items as a search hit names them, "<kind> <id>".
	items map[string][]string
	// token is alice's personal token.
	token string
}

// seedProjectAccess builds the fixture, with VAULT or without it ever having been written: the
// two differ in VAULT and its items and in nothing else, so what bob reads of the one has to be
// what he reads of the other.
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
	seedExec(t, database, "bob, a full member", `insert into people (email, member_kind) values ('bob', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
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
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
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

// projectAccessCrowd is how many VAULT-labelled issue vectors the fixture seeds: one more than the
// issue walk takes, so a walk that does not test their label fills its limit with them.
const projectAccessCrowd = 101

// seedVaultWalkCrowd seeds the issue walk's crowd and unlabels VAULT-1's issue vector
// (projectAccessFixture). The crowd's rows are settled vectors of the configured identity under
// keys no issue holds, nearer the query than any issue's: what the walk reads of a row is the row
// itself, so they take its places as a crowd of VAULT's issues would, and above the walk they
// answer nothing, since no issue joins them.
func seedVaultWalkCrowd(t *testing.T, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'issue', 'VAULT-' || (9000 + n), 'an issue vector of VAULT', md5(n::text), md5(n::text), $1, $2::vector, now(), array['b1'], 'VAULT'
		from generate_series(1, $3) n
	`, embedder.Identity(), embed.Literal(angledVector(0.95, 2)), projectAccessCrowd); err != nil {
		t.Fatalf("seed VAULT's crowd of issue vectors: %v", err)
	}
	seedExec(t, database, "VAULT-1's issue vector, unlabelled", `update embeddings set project_key = null where kind = 'issue' and id = 'VAULT-1'`)
}

// requireVaultWalkCrowd fails t unless the fixture still holds the crowd and VAULT-1's unlabelled
// vector, so a clean read below is one the two could have spoiled.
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

// projectAccessAnswer is a search's answer as this test compares it: each hit as "<kind> <id>",
// every project, issue key and link a hit names, each hit's kind and rank, sorted, and the counts.
// Two worlds give their items ids of their own, so the ranks are what tells whether a hit of one
// is ranked as its counterpart of the other is.
type projectAccessAnswer struct {
	hits      []string
	named     []string
	ranks     []string
	total     int
	reachable int
	degraded  string
}

// search reads target as login (a person's login, or "token:" and alice's personal token).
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

// asked is what the answerer's search found for the question login asked of every project.
func (f projectAccessFixture) asked(t *testing.T, login string) []going.Hit {
	t.Helper()
	body := map[string]any{"words": projectAccessQuestion}
	var response *httptest.ResponseRecorder
	if login == "token" {
		response = agentRequest(t, f.handler, http.MethodPost, "/api/v1/going/requests", body, f.token)
	} else {
		response = dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/going/requests", body, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("%s asks the answerer: status=%d body=%s", login, response.Code, response.Body.String())
	}
	f.served.detached.wait()
	f.answerer.mu.Lock()
	defer f.answerer.mu.Unlock()
	hits, found := f.answerer.found[projectAccessWord]
	if !found || hits == nil {
		t.Fatalf("the answerer's search for %s found nothing or failed", login)
	}
	delete(f.answerer.found, projectAccessWord)
	return hits
}

// related runs the related-item check of project over projectAccessWord as login, through
// route: "GET v1", "POST v1" or "POST v2" (which asks for the answered questions of other
// projects).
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

// suggestionItems is each item a check offered, related and other projects alike, as "<kind> <id>
// <project>".
func suggestionItems(suggestions model.Suggestions) []string {
	var items []string
	for _, item := range append(slices.Clone(suggestions.Related), suggestions.OtherProjects...) {
		items = append(items, item.Kind+" "+item.ID+" "+item.Owner.Project)
	}
	return items
}

// namesVault reports whether any of names holds the key of the private project.
func namesVault(names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(name, "VAULT") })
}

// setVaultVisibility changes VAULT's current visibility without changing its stored search text.
func setVaultVisibility(t *testing.T, f projectAccessFixture, visibility string) {
	t.Helper()
	accessWrite(t, f.database, "change VAULT's visibility", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, f.served.deps.Events, "VAULT", visibility, model.Actor{Kind: "user", ID: "alice"})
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

// accessTransitionAnswerer makes two searches in one run, waiting between them for the test.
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
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/going/requests", map[string]any{"words": projectAccessQuestion}, "bob")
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
	f.served.detached.wait()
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
	// A server without dependencies makes any database access fail; these entry points
	// must reject the missing viewer before reaching one.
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
			_, err := empty.runMeaningSearch(ctx, parameters, queryVector())
			return err
		}},
		{"related", func() error {
			_, err := empty.relatedSearch(ctx, nil, relatedKeywordStatement, "OPEN",
				model.Viewer{}, relatedTerms{TSQuery: "'quillwortage'"}, nil)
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
	check, _ := f.served.runRelatedCheck(ctx, relatedInput{project: "OPEN", text: projectAccessWord}, time.Now())
	if check.Outcome != relatedNotMade || check.Missing != relatedSearchFailedMissing {
		t.Errorf("related check with no viewer: got %+v, want not made because search failed", check)
	}
	seedExec(t, f.database, "a restricted member with no project", `insert into people (email, member_kind) values ('nobody@example.com', 'restricted')`)
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("nobody@example.com"))
	if err != nil || len(viewer.Sees) != 0 || !viewer.Restricted {
		t.Fatalf("resolve the restricted reader with no projects: viewer=%+v error=%v", viewer, err)
	}
	parameters.viewer = viewer
	found, err := f.served.runKeywordSearch(ctx, parameters, searchStatementBound)
	if err != nil || found.Total != 0 {
		t.Errorf("resolved reader of no projects: answer=%+v error=%v", found, err)
	}
}

// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead: search, past-time search, the
// related-item check and the answerer hold every item to the projects their caller may read now
// (access.Resolve over the request's credential), before any candidate limit, count or rank.
// VAULT is private and alice's, and each of its items matches every search below. bob, a full
// member, reads no VAULT item in any route form or statement shape, no hit names VAULT, and every
// count he reads is the count he reads where VAULT was never written; alice reads VAULT's items,
// which is what shows each read can see them. alice's personal token, whose list names no
// project, reads as bob does.
func TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	held := seedProjectAccess(t, true)
	absent := seedProjectAccess(t, false)
	vault := held.items["VAULT"]
	requireVaultWalkCrowd(t, held.database)
	word := url.QueryEscape(projectAccessWord)

	// Each form of the route a search is read through, and each statement shape: every project's
	// meaning statement, one project's (scoped, joined once filtered), several projects', the
	// keyword statement alone, a kind set, the Until form, and the issue key arm.
	present := []string{
		"/api/v1/search?q=" + word,
		"/api/v1/search?q=" + word + "&keywords_only=true",
		"/api/v1/search?q=" + word + "&project=VAULT",
		"/api/v1/search?q=" + word + "&project=VAULT&keywords_only=true",
		"/api/v1/search?q=" + word + "&project=OPEN",
		"/api/v1/search?q=" + word + "&status=triage",
		"/api/v1/search?q=" + word + "&kind=ask&kind=message",
		"/api/v1/search?q=VAULT-1",
		"/api/v1/search?q=1",
		"/api/v1/search/results?q=" + word,
		"/api/v1/search/results?q=" + word + "&keywords_only=true",
		"/api/v2/search-results?q=" + word,
		"/api/v2/search-results?q=" + word + "&keywords_only=true",
		"/api/v2/search-results?q=" + word + "&project=VAULT",
		"/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT",
		"/api/v2/search-results?q=" + word + "&project=OPEN&project=VAULT&keywords_only=true",
		"/api/v2/search-results?q=" + word + "&from=2000-01-01T00:00:00Z&to=2100-01-01T00:00:00Z",
	}
	// The same at a past time: the cut's keyword and meaning statements, ranking each post kind
	// first (no filter) and reading them whole (a status filter), over every project and VAULT.
	past := []string{
		"/api/v1/search/results?q=" + word,
		"/api/v1/search/results?q=" + word + "&keywords_only=true",
		"/api/v1/search/results?q=" + word + "&project=VAULT",
		"/api/v1/search/results?q=" + word + "&status=triage",
		"/api/v1/search/results?q=VAULT-1",
	}
	type read struct {
		target, absentTarget string
		// everyVaultItem is whether alice's answer holds each of VAULT's items.
		everyVaultItem bool
	}
	var reads []read
	for _, target := range present {
		reads = append(reads, read{target, target, target == present[0] || target == present[11]})
	}
	for index, target := range past {
		reads = append(reads, read{withAsOf(t, target, held.cut), withAsOf(t, target, absent.cut), index == 0})
	}
	for _, read := range reads {
		t.Run(read.target, func(t *testing.T) {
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
			if read.target == present[4] {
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

	// The unscoped and scoped meaning statements hold a branch for a search a filter narrows
	// (meaning_issue_filtered_candidates), which no route sends - a filtered search takes the joined
	// statement (meaningStatementFor) - and which the statements still answer when bound with one.
	// Bound for bob with a status filter, neither answers or counts an issue of VAULT: the one of
	// every project answers what it answers where VAULT was never written, and the one of VAULT
	// answers nothing.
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
			arguments := searchMeaningQueryArguments(parameters, queryVector(), fixture.served.deps.Embedder.Identity())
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

	// The rarest-words fallback weighs a query's words by the statistics of the projects the
	// caller may read: VAULT's counts make grelk common, so bob's five rarest words are the ones a
	// world without VAULT gives him, and alice's are the ones VAULT's counts give.
	t.Run("the rarest words", func(t *testing.T) {
		ctx := context.Background()
		seedExec(t, held.database, "the term statistics of OPEN and VAULT", `
			insert into search_term_stats (project_key, lexeme, ndoc)
			select project_key, (select l.lexeme from unnest(to_tsvector('english', word)) l limit 1), ndoc
			from (values ('OPEN', 'zarvex', 5), ('OPEN', 'quolmar', 1), ('OPEN', 'fendrik', 1), ('OPEN', 'plosk', 1),
			             ('OPEN', 'trumvo', 1), ('OPEN', 'grelk', 1), ('VAULT', 'grelk', 100)) as counts(project_key, word, ndoc)`)
		for _, row := range []struct {
			login string
			want  []string
		}{
			{"bob", []string{"quolmar", "fendrik", "plosk", "trumvo", "grelk"}},
			{"alice", []string{"quolmar", "fendrik", "plosk", "trumvo", "zarvex"}},
		} {
			viewer, err := access.Resolve(ctx, held.database.Pool, model.BrowserActor(row.login))
			if err != nil {
				t.Fatalf("resolve %s: %v", row.login, err)
			}
			words, err := held.served.searchRarestWords(ctx, searchParameters{text: "zarvex quolmar fendrik plosk trumvo grelk", viewer: viewer})
			if err != nil {
				t.Fatalf("the rarest words for %s: %v", row.login, err)
			}
			if !slices.Equal(words, row.want) {
				t.Errorf("the rarest words for %s are %v, want %v", row.login, words, row.want)
			}
		}
	})

	// The coverage report counts every project's items, so it answers alice, who may read every
	// project, and refuses bob as a read nobody holds; where no project is private it answers bob.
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

	// The related-item check of VAULT is refused to bob as a check of a project nobody holds is,
	// and answered to alice. Of OPEN it offers bob no answered question of VAULT, and offers alice
	// VAULT's.
	for _, route := range []string{"GET v1", "POST v1", "POST v2"} {
		t.Run("related "+route, func(t *testing.T) {
			refused, nobody := held.related(t, route, "VAULT", "bob"), held.related(t, route, "NOSUCH", "bob")
			if refused.Code != http.StatusNotFound || refused.Code != nobody.Code || refused.Body.String() != nobody.Body.String() {
				t.Errorf("bob's check of VAULT answers %d %s; of a project nobody holds %d %s",
					refused.Code, refused.Body.String(), nobody.Code, nobody.Body.String())
			}
			if own := held.related(t, route, "VAULT", "alice"); own.Code != http.StatusOK {
				t.Errorf("alice's check of VAULT: status=%d body=%s", own.Code, own.Body.String())
			} else if items := suggestionItems(decodeBody[model.Suggestions](t, own)); !namesVault(items) {
				t.Errorf("alice's check of VAULT offers %v, want VAULT's items", items)
			}
			bob := held.related(t, route, "OPEN", "bob")
			if bob.Code != http.StatusOK {
				t.Fatalf("bob's check of OPEN: status=%d body=%s", bob.Code, bob.Body.String())
			}
			offered := decodeBody[model.Suggestions](t, bob)
			if items := suggestionItems(offered); namesVault(items) {
				t.Errorf("bob's check of OPEN offers %v, which names VAULT", items)
			}
			if never := decodeBody[model.Suggestions](t, absent.related(t, route, "OPEN", "bob")); len(offered.Related) != len(never.Related) ||
				len(offered.OtherProjects) != len(never.OtherProjects) || offered.Search != never.Search {
				t.Errorf("bob's check of OPEN offers %v by %s; where VAULT was never written %v by %s",
					suggestionItems(offered), offered.Search, suggestionItems(never), never.Search)
			}
			if route == "GET v1" {
				return
			}
			alice := decodeBody[model.Suggestions](t, held.related(t, route, "OPEN", "alice"))
			if !slices.ContainsFunc(alice.OtherProjects, func(item model.WriteSuggestion) bool { return item.Owner.Project == "VAULT" }) {
				t.Errorf("alice's check of OPEN offers the other projects' %v by %s, want VAULT's answered question",
					suggestionItems(alice), alice.Search)
			}
		})
	}

	// The answerer searches as the caller who asked, and its run keeps that credential's
	// narrowing for the searches it makes after the request has answered.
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

	// A write's own checks, last, since they write: bob's question on OPEN, an ask's and an ask
	// block's an edit of OPEN-1's spec adds, is offered no answered question of VAULT, and alice's
	// is offered VAULT's.
	t.Run("an ask's check", func(t *testing.T) {
		for _, writer := range []string{"bob", "alice"} {
			response := dispatchRequest(t, held.handler, http.MethodPost, "/api/v1/issues/OPEN-1/asks",
				map[string]any{"question": projectAccessWord}, writer)
			if response.Code != http.StatusCreated {
				t.Fatalf("%s asks on OPEN-1: status=%d body=%s", writer, response.Code, response.Body.String())
			}
			offered := decodeBody[struct {
				Advice struct {
					Suggestions model.Suggestions `json:"suggestions"`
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

// TestASearchReadsARowOfNoProjectByItsOwnersRule: a comment and an ask on an agent conversation's
// file belong to no project, and a search answers each by its owner's rule (searchOwnedReadable,
// access.OwnedRowClause; for the present's meaning ask arm, searchMeaningAskOwnerRule above the
// arm's limit): to the conversation's own session whatever project is private, to an open reader
// while no project is private (nothing then ties the session to a project), and never to a
// restricted member whom no party of the conversation names. The comment is found by its words,
// the ask by its meaning alone (its window is the query's own vector, and no word of the query is
// in its text). The session reads them through a token the broker proved for that session, before
// HOME is made private and after.
func TestASearchReadsARowOfNoProjectByItsOwnersRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const meaningQuery = "lodestarmeaning"
	embedder := &fakeEmbedder{vectors: map[string][]float32{meaningQuery: queryVector()}}
	rig := newBrokerTokenRigOn(t, testServerOptions{embedder: embedder})
	handler, database, deps := rig.handler, rig.database, rig.deps
	createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	const carol = "carol@example.com"
	seedExec(t, database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	seedExec(t, database, "bob, a full member", `insert into people (email, member_kind) values ('bob', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "name carol on HOME's access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(ctx, tx, deps.Events, "HOME", access.PrincipalPerson, carol, by)
		return err
	})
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
		if reader == "the session" {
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
	}{{"the session", true}, {"bob", true}, {carol, false}})
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, by)
		return err
	})
	check("once HOME is private", []struct {
		reader string
		want   bool
	}{{"the session", true}, {"bob", false}, {carol, false}})
}

// accessWrite commits write, one of the access package's writes, in a transaction of its own.
func accessWrite(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

// seedConversationFileComment stores a file of the conversation of conversationSession and a
// comment on it holding "zebraquill", and answers the comment's id. No route writes a comment on a
// conversation's file (ARTIFACT_AGENT_OWNED); a row an older binary left is what a search reads, as
// TestArtifactReadsServeARowWithNoProject seeds it.
func seedConversationFileComment(t *testing.T, database *store.Store) string {
	t.Helper()
	var file string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	const fileComment = "00000000-0000-4000-8000-000000000542"
	seedExec(t, database, "a comment on the conversation's file", `
		insert into comments (id, artifact_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')
	`, fileComment, file)
	return fileComment
}

// TestASearchArmsOwnerRuleIsItemOwnerClause: the test each comment and ask arm binds over the owner
// it joins - searchOwnedReadable at the present, searchAsOfOwnedReadable at a cut - answers every
// row as access.ItemOwnerClause does over the same row, for each reader and before and after a
// project is made private. The rows are a comment and an ask on an issue, on a project's document
// and on a conversation's file; the readers the server, the conversation's own session, the
// project's owner, a full member, a restricted member the project names and the shared token.
func TestASearchArmsOwnerRuleIsItemOwnerClause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
	document := createProjectDocument(t, handler, "HOME", "Handbook", "# Handbook\n\nThe home handbook.\n")
	const carol = "carol@example.com"
	seedExec(t, database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	seedExec(t, database, "bob, a full member", `insert into people (email, member_kind) values ('bob', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "name carol on HOME's access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(ctx, tx, deps.Events, "HOME", access.PrincipalPerson, carol, by)
		return err
	})
	seedConversationFileComment(t, database)
	for _, row := range []struct {
		sql   string
		owner string
	}{
		{`insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'On the issue.')`, issue.Key},
		{`insert into comments (artifact_id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}', 'On the handbook.')`, document.ID},
		{`insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'On the issue?')`, issue.Key},
		{`insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"user","id":"alice"}', 'On the handbook?')`, document.ID},
		{`insert into asks (artifact_id, author, question) select a.id, '{"kind":"user","id":"alice"}', 'On the file?' from artifacts a where a.session_id = $1`, conversationSession},
	} {
		seedExec(t, database, "a comment or an ask on the issue, the document or the file", row.sql, row.owner)
	}
	readers := map[string]model.Actor{
		"the server":       {Kind: "server", Credential: &model.Credential{}},
		"the session":      {Kind: "session", ID: conversationSession, Credential: &model.Credential{Session: conversationSession}},
		"alice":            model.BrowserActor("alice"),
		"bob":              model.BrowserActor("bob"),
		"carol":            model.BrowserActor(carol),
		"the shared token": {Credential: &model.Credential{}},
	}
	// Each row's three answers: ItemOwnerClause's, the present arm's and the arm's at a cut.
	statement := func(table, artifact string) string {
		return `with q as (select $1::jsonb as viewer)
			select r.id::text, ` + access.ItemOwnerClause("r.issue_key", artifact, "$1") + `,
			       ` + searchOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") + `,
			       ` + searchAsOfOwnedReadable("(r.issue_key is not null or p.key is not null)", "coalesce(i.project_key, p.key)", "a.session_id") + `
			  from ` + table + ` r
			  left join issues i on i.key = r.issue_key
			  left join artifacts a on a.id = ` + artifact + `
			  left join projects p on p.key = a.project_key, q
			 order by r.id`
	}
	answered := map[bool]int{}
	check := func(state string) {
		t.Helper()
		for name, reader := range readers {
			viewer := *model.ServerViewer
			if name != "the server" {
				var err error
				if viewer, err = access.Resolve(ctx, database.Pool, reader); err != nil {
					t.Fatalf("resolve what %s may read: %v", name, err)
				}
			}
			for _, table := range []struct{ name, artifact string }{
				{"comments", "r.artifact_id"}, {"asks", "coalesce(r.artifact_id, r.block_artifact_id)"},
			} {
				rows, err := database.Pool.Query(ctx, statement(table.name, table.artifact), access.VisibilityArgument(viewer))
				if err != nil {
					t.Fatalf("read the %s' rules for %s: %v", table.name, name, err)
				}
				for rows.Next() {
					var id string
					var owner, present, atCut bool
					if err := rows.Scan(&id, &owner, &present, &atCut); err != nil {
						t.Fatalf("scan: %v", err)
					}
					answered[owner]++
					if present != owner || atCut != owner {
						t.Errorf("%s, %s reads %s %s: ItemOwnerClause answers %t, the present arm %t, the arm at a cut %t",
							state, name, table.name, id, owner, present, atCut)
					}
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read the %s' rules for %s: %v", table.name, name, err)
				}
			}
		}
	}
	check("while no project is private")
	accessWrite(t, database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HOME", model.ProjectPrivate, by)
		return err
	})
	check("once HOME is private")
	if answered[true] == 0 || answered[false] == 0 {
		t.Fatalf("the rules answered %d rows true and %d false, so the comparison decides nothing", answered[true], answered[false])
	}
}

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
	offered := decodeBody[model.Suggestions](t, response)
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
// (relatedInput.resolveViewer), so a read of that access that waits on a lock past the allowance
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

	// The access read is the one statement of the check that reads people.
	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	t.Cleanup(func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table people in access exclusive mode"); err != nil {
		t.Fatalf("lock people: %v", err)
	}
	writer := context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.BrowserActor("alice"), human: true})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", nil).WithContext(writer)
	answered := make(chan *model.Suggestions, 1)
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
	// Words that match nothing leave the answer to the meaning arms.
	parameters := searchParameters{text: "nonmatchingprojectword", limit: searchMaxLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	arguments := searchMeaningQueryArguments(parameters, queryVector(), held.served.deps.Embedder.Identity())
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		settings := []string{"set local plan_cache_mode = " + mode}
		seedExec(t, held.database, "label VAULT's crowd", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id like 'VAULT-9%'`)
		labelled := readStatementAnswer(t, ctx, held.database, searchQueryMeaning, arguments, settings)
		seedExec(t, held.database, "unlabel VAULT's crowd", `update embeddings set project_key = null where kind = 'issue' and id like 'VAULT-9%'`)
		unlabelled := readStatementAnswer(t, ctx, held.database, searchQueryMeaning, arguments, settings)
		if !slices.Contains(labelled.items, "issue/OPEN-1") {
			t.Fatalf("%s: bob reads %v with VAULT's crowd labelled, want issue/OPEN-1 among them, which the comparison needs", mode, labelled.items)
		}
		if !slices.Equal(unlabelled.items, labelled.items) || unlabelled.total != labelled.total {
			t.Errorf("%s: bob reads %v, total %d, with VAULT's crowd unlabelled; %v, total %d, with it labelled",
				mode, unlabelled.items, unlabelled.total, labelled.items, labelled.total)
		}
	}
}
