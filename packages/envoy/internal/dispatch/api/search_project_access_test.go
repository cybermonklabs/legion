package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// everyProject is the viewer of a test that runs a statement of search, the related-item check
// or the near-copy gate directly and is about no project access: the server's own
// (model.ServerViewer), which reads every project and every conversation, so the statement
// answers what it answered before it bound the reader's projects (searchSees).
var everyProject = *model.ServerViewer

// everyProjectArgument is everyProject as a statement binds it (access.VisibilityArgument).
var everyProjectArgument = access.VisibilityArgument(everyProject)

// mainSearchArguments is what main's frozen text of a search statement takes, given what this
// build's binds (searchQueryArguments, searchMeaningQueryArguments): every argument but the last,
// the reader's projects (searchSees), which main's statements do not bind.
func mainSearchArguments(arguments []any) []any {
	return arguments[:len(arguments)-1]
}

// makeProjectPrivate gives project to alice and makes it private, its access list naming listed
// alone, through the access package's own writes in one transaction.
func makeProjectPrivate(t *testing.T, database *store.Store, deps Deps, project string, listed ...string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes of %s: %v", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", project, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	for _, person := range listed {
		if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, project, access.PrincipalPerson, person, by); err != nil {
			t.Fatalf("name %s on %s's access list: %v", person, project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes of %s: %v", project, err)
	}
}

// TestASearchAcrossProjectsNamesNoRowOfAPrivateProjectTheReaderDoesNotSee: a search that names no
// project, and one that names several, answers no row of a private project its reader is not on,
// on every route that runs present search - GET /api/v1/search, GET /api/v1/search/results and GET
// /api/v2/search-results, each by meaning and keywords and by keywords alone, the broadened query,
// and the answerer's own search of a question asked through POST /api/v1/going/requests - and on
// a search at a past time, while a member of that project finds each of its rows on each of them.
//
// The private project PRIV holds one item of each kind holding the query's word, each text also
// holding the marker hiddenRowsEmbedder embeds next to every query, so a meaning leg that let one
// through would rank it first. bob reads every public project and is not on PRIV's list; carol is
// on it. Each read is also held to answer the public issue, so an answer that names nothing
// proves nothing.
func TestASearchAcrossProjectsNamesNoRowOfAPrivateProjectTheReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	const (
		reader   = "bob"
		member   = "carol@example.com"
		word     = "quillwort"
		question = "Where does the quillwort grow?"
	)
	answerer := &scriptedAnswerer{searches: map[string][]string{question: {word}}}
	embedder := hiddenRowsEmbedder{hiddenMarker: hiddenStepsMarker}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, answerer: answerer})
	database.TextVersionsReachMargin = asOfReachMargin
	seedPeople(t, database, member)
	seedExec(t, database, "alice, bob and carol, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob', 'carol@example.com')`)

	open := createInteractionIssue(t, handler, "OPEN", "Quillwort survey of the open moor", "")
	createInteractionIssue(t, handler, "SIDE", "Quillwort notes of the side valley", "")
	host := createInteractionIssue(t, handler, "PRIV", "Private host", "")
	private := seedFiveKinds(t, handler, database, "PRIV", host.Key, "Concealed quillwort entry", false)
	privateItems := []string{"issue " + private.issueKey, "document " + private.documentID, "comment " + private.commentID,
		"ask " + private.askID, "message " + private.messageID}
	makeProjectPrivate(t, database, deps, "PRIV", member)
	awaitBackgroundWrites(t, served)
	settleHiddenRowsRig(t, database, deps, embedder)

	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)

	type read struct {
		name string
		hits func(t *testing.T, login string) []string
	}
	labels := func(results []model.SearchResult) []string {
		named := make([]string, len(results))
		for index, result := range results {
			named[index] = result.Kind + " " + result.ID
		}
		return named
	}
	v1 := func(target string) func(t *testing.T, login string) []string {
		return func(t *testing.T, login string) []string {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
			}
			return labels(decodeBody[model.SearchResponse](t, response).Results)
		}
	}
	v2 := func(target string) func(t *testing.T, login string) []string {
		return func(t *testing.T, login string) []string {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
			}
			return labels(decodeBody[searchResultsV2](t, response).Items)
		}
	}
	query := url.Values{"q": {word}}.Encode()
	keywords := url.Values{"q": {word}, "keywords_only": {"true"}}.Encode()
	several := url.Values{"q": {word}, "project": {"OPEN", "PRIV"}}.Encode()
	severalKeywords := url.Values{"q": {word}, "project": {"OPEN", "PRIV"}, "keywords_only": {"true"}}.Encode()
	broadened := url.Values{"q": {word + " zzzabsentword"}, "keywords_only": {"true"}}.Encode()
	reads := []read{
		{"GET /api/v1/search, no project", v1("/api/v1/search?" + query)},
		{"GET /api/v1/search, no project, keywords only", v1("/api/v1/search?" + keywords)},
		{"GET /api/v1/search/results, no project", v1("/api/v1/search/results?" + query)},
		{"GET /api/v1/search/results, no project, keywords only", v1("/api/v1/search/results?" + keywords)},
		{"GET /api/v2/search-results, no project", v2("/api/v2/search-results?" + query)},
		{"GET /api/v2/search-results, no project, keywords only", v2("/api/v2/search-results?" + keywords)},
		{"GET /api/v2/search-results, several projects", v2("/api/v2/search-results?" + several)},
		{"GET /api/v2/search-results, several projects, keywords only", v2("/api/v2/search-results?" + severalKeywords)},
		{"the broadened query on GET /api/v1/search/results", v1("/api/v1/search/results?" + broadened)},
		{"GET /api/v1/search/results at a past time", v1(withAsOf(t, "/api/v1/search/results?"+query, cut))},
		{"GET /api/v1/search/results at a past time, keywords only", v1(withAsOf(t, "/api/v1/search/results?"+keywords, cut))},
		{"the answerer's search of a question asked through POST /api/v1/going/requests", func(t *testing.T, login string) []string {
			askAs(t, handler, "/api/v1/going/requests", login, "", map[string]any{"words": question})
			served.detached.wait()
			answerer.mu.Lock()
			defer answerer.mu.Unlock()
			hits, searched := answerer.found[word]
			if !searched || hits == nil {
				t.Fatalf("the answerer's search of %q as %s answered nothing or failed", word, login)
			}
			named := make([]string, len(hits))
			for index, hit := range hits {
				named[index] = hit.Kind + " " + hit.ID
			}
			return named
		}},
	}
	for _, each := range reads {
		t.Run(each.name, func(t *testing.T) {
			hits := each.hits(t, reader)
			if !slices.Contains(hits, "issue "+open.Key) {
				t.Errorf("%s answered %s %v, want the public issue %s among them", each.name, reader, hits, open.Key)
			}
			for _, item := range privateItems {
				if slices.Contains(hits, item) {
					t.Errorf("%s answered %s the %s of PRIV, a private project %s is not on: %v", each.name, reader, item, reader, hits)
				}
			}
			seen := each.hits(t, member)
			for _, item := range privateItems {
				if !slices.Contains(seen, item) {
					t.Errorf("control: %s answered %s, who is on PRIV's list, %v, want the %s of PRIV among them", each.name, member, seen, item)
				}
			}
		})
	}
}

// TestASearchFindsAReadableIssuePastMorePrivateIssuesThanTheMeaningArmTakes holds R2's rule that
// hidden rows change none of a reader's results at the issue arm's candidate limit. PRIV holds
// SearchKindDepth+1 real issues, each nearer to the query than OPEN's issue; searchQueryBase binds
// SearchKindDepth at $7. The query occurs in no issue text, so only meaning can find OPEN's issue.
// bob cannot read PRIV, while carol can: the same search as carol must lose OPEN's issue, proving
// that the private crowd fills the limit when it is readable.
//
// With no project, status, author or date filter, meaningStatementFor chooses meaningEveryProject,
// whose joined() is false regardless of the project-key fill's progress. The search therefore
// runs searchMeaningIssueArm's unjoined, unfiltered branch, where project access must be checked
// on e.project_key inside the candidate limit, not just on the issue joined above it.
//
// Negative control: removing searchMeaningIssueArm's in-limit e.project_key access.ProjectClause
// check leaves bob's search without OPEN's issue; seen failing so.
func TestASearchFindsAReadableIssuePastMorePrivateIssuesThanTheMeaningArmTakes(t *testing.T) {
	t.Parallel()
	const reader, member, word = "bob", "carol@example.com", "wibbleflorp"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	seedPeople(t, database, member)
	seedExec(t, database, "alice, bob and carol, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob', 'carol@example.com')`)
	createSuggestionProject(t, handler, "OPEN")
	createSuggestionProject(t, handler, "PRIV")
	makeProjectPrivate(t, database, deps, "PRIV", member)

	own := seedRelatedTitles(t, database, "OPEN", []string{"A readable issue behind the private crowd"})[0]
	seedRelatedVectors(t, database, embedder, []string{own}, [][]float32{angledVector(0.5, 2)})
	titles := make([]string, contracts.SearchKindDepth+1)
	vectors := make([][]float32, len(titles))
	nearer := angledVector(0.9, 1)
	for index := range titles {
		titles[index] = fmt.Sprintf("A nearer private issue %d", index)
		vectors[index] = nearer
	}
	crowd := seedRelatedTitles(t, database, "PRIV", titles)
	seedRelatedVectors(t, database, embedder, crowd, vectors)

	query := url.Values{"q": {word}}.Encode()
	requireNoKeywordHit(t, handler, query)
	searchAs := func(login string) model.SearchResponse {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", login, response.Code, response.Body.String())
		}
		page := decodeBody[model.SearchResponse](t, response)
		if page.Degraded != "" {
			t.Fatalf("search as %s degraded: %s", login, page.Degraded)
		}
		return page
	}
	control := searchAs(member)
	if len(control.Results) == 0 {
		t.Fatal("the member's search found no private issue, so this test proves nothing")
	}
	for _, result := range control.Results {
		if result.Kind == "issue" && result.ID == own {
			t.Fatalf("the member's search returned %s, so the crowd of %d private issues does not fill the arm's %d candidates and this test proves nothing",
				own, len(crowd), contracts.SearchKindDepth)
		}
	}
	searchHit(t, searchAs(reader), "issue", own)
}
