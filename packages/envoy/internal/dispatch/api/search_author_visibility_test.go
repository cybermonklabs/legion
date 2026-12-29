package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSearchAuthorUsesTheReadersAttribution(t *testing.T) {
	t.Parallel()
	const word = "marigoldscope"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector(), "wibbleflorp": queryVector()}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	database.TextVersionsReachMargin = asOfReachMargin
	createInteractionIssue(t, handler, "SIDE", "Shared work", "Shared notes.")
	createInteractionIssue(t, handler, "VAULT", "Private work", "Private notes.")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HOME", "name": "Home"}, "alice")
	seedMember(t, database, deps, "bob", "full", "")
	accessWrite(t, database, "VAULT's owner and visibility", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	authors := []struct {
		name, id, stored string
		hidden           bool
	}{
		{"project", "session-project", `{"kind":"session","id":"session-project","project":"VAULT"}`, true},
		{"daemon", "legion-daemon:VAULT", `{"kind":"session","id":"legion-daemon:VAULT"}`, true},
		{"acting session", "session-acting", `{"kind":"session","id":"session-acting","act":{"session":"legion-daemon:VAULT"}}`, true},
		{"own project", "session-home", `{"kind":"session","id":"session-home","project":"HOME"}`, false},
		{"seen project", "session-seen", `{"kind":"session","id":"session-seen","project":"SIDE"}`, false},
		{"empty project", "session-empty", `{"kind":"session","id":"session-empty","project":"","act":{"session":"legion-daemon:"}}`, false},
		{"no project", "session-unscoped", `{"kind":"session","id":"session-unscoped"}`, false},
		{"person", "reader-author", `{"kind":"user","id":"reader-author","project":"VAULT","act":{"session":"legion-daemon:VAULT"}}`, false},
	}
	type authoredItems struct {
		issue, primary, document, comment, ask, message string
	}
	items := make([]authoredItems, len(authors))
	for index, author := range authors {
		issue := asOfIssue(t, handler, map[string]any{"project": "HOME", "title": word + " " + author.name, "spec": "The " + word + " field notes."})
		document := createProjectDocument(t, handler, "HOME", word+" handbook "+author.name, "The "+word+" handbook.")
		comment := searchComment(t, handler, issue.Key, "alice", "The "+word+" remark.")
		ask := createSearchAsk(t, handler, issue.Key, "Where is the "+word+"?", "Here", "There")
		message := searchIssueMessage(t, handler, issue.Key, "alice", "The "+word+" message.")
		items[index] = authoredItems{issue.Key, issue.PrimaryArtifactID, document.ID, comment, ask, message}
		seedExec(t, database, "the stored authors", `
			with changed_issue as (update issues set created_by = $1::jsonb where key = $2 returning key),
			changed_documents as (update artifacts set created_by = $1::jsonb where id::text = any($3::text[]) returning id),
			changed_comment as (update comments set author = $1::jsonb where id = $4::uuid returning id),
			changed_ask as (update asks set author = $1::jsonb where id = $5::uuid returning id)
			update messages set author = $1::jsonb where id = $6::uuid`,
			author.stored, issue.Key, []string{issue.PrimaryArtifactID, document.ID}, comment, ask, message)
		embedder.vectors[issueEmbeddingText(word+" "+author.name, "The "+word+" field notes.")] = angledVector(0.9, index+2)
	}
	windowOwedOwners(t, deps)
	for index, item := range items {
		for _, window := range []struct{ kind, owner string }{
			{"document_block", item.primary}, {"document_block", item.document},
			{"comment_block", "comment/" + item.comment}, {"ask_part", "ask/" + item.ask},
			{"message_block", "message/" + item.message},
		} {
			embedWindowsAs(t, database, embedder, window.kind, window.owner, angledVector(0.9, index+2))
		}
	}
	processAllPending(t, database, embedder)
	drainThenAnalyze(t, context.Background(), database, "analyze search_items")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	asOfUpload(t, handler, "/api/v1/projects/HOME", word+" handbook "+authors[0].name, "The "+word+" handbook revised.")
	read := func(t *testing.T, target, login string) displaymodel.SearchResponse {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
		}
		return decodeBody[displaymodel.SearchResponse](t, response)
	}
	wrong := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?q="+word+"&author=two+people", nil, "bob")
	if wrong.Code != http.StatusBadRequest {
		t.Fatalf("invalid author: status=%d body=%s", wrong.Code, wrong.Body.String())
	}
	for _, scope := range []string{"", "HOME"} {
		for _, past := range []bool{false, true} {
			for _, keywords := range []bool{true, false} {
				for _, login := range []string{"bob", "alice"} {
					name := fmt.Sprintf("project=%s/past=%t/keywords=%t/%s", scope, past, keywords, login)
					t.Run(name, func(t *testing.T) {
						query := url.Values{"q": {word}, "limit": {"50"}, "keywords_only": {fmt.Sprint(keywords)}}
						if scope != "" {
							query.Set("project", scope)
						}
						target := func() string {
							path := "/api/v1/search/results?" + query.Encode()
							if past {
								path = withAsOf(t, path, cut)
							}
							return path
						}
						all := read(t, target(), login)
						if all.Total != 6*len(authors) || len(all.Results) != 6*len(authors) {
							t.Fatalf("without author: total=%d results=%d, want %d each", all.Total, len(all.Results), 6*len(authors))
						}
						for index, author := range authors {
							query.Set("author", author.id)
							got := read(t, target(), login)
							want := 6
							if login == "bob" && author.hidden {
								want = 0
							}
							if got.Total != want || got.Reachable != want || len(got.Results) != want || got.TotalCapped {
								t.Errorf("%s: total=%d reachable=%d results=%d capped=%t, want %d each and uncapped", author.name, got.Total, got.Reachable, len(got.Results), got.TotalCapped, want)
							}
							if got.Degraded != "" {
								t.Errorf("%s: degraded=%q", author.name, got.Degraded)
							}
							if want > 0 {
								item := items[index]
								for _, hit := range []struct{ kind, id string }{{"issue", item.issue}, {"document", item.primary}, {"document", item.document}, {"comment", item.comment}, {"ask", item.ask}, {"message", item.message}} {
									if searchResultOf(got, hit.kind, hit.id) == nil {
										t.Errorf("%s: missing %s %s", author.name, hit.kind, hit.id)
									}
								}
							}
							if author.name == "project" {
								for _, kind := range searchIndexedKinds {
									query.Set("kind", kind)
									counted := read(t, target(), login)
									kindWant := 1
									if kind == "document" {
										kindWant = 2
									}
									if want == 0 {
										kindWant = 0
									}
									if counted.Total != kindWant || counted.Reachable != kindWant || len(counted.Results) != kindWant {
										t.Errorf("%s: total=%d reachable=%d results=%d, want %d", kind, counted.Total, counted.Reachable, len(counted.Results), kindWant)
									}
								}
								query.Del("kind")
								query.Set("limit", "1")
								query.Set("offset", "1")
								paged := read(t, target(), login)
								pageWant := min(want, 1)
								if paged.Total != want || paged.Reachable != want || len(paged.Results) != pageWant {
									t.Errorf("second page: total=%d reachable=%d results=%d, want %d %d %d", paged.Total, paged.Reachable, len(paged.Results), want, want, pageWant)
								}
								query.Set("limit", "50")
								query.Del("offset")
							}
							if author.name == "project" {
								query.Set("q", items[index].issue)
								named := read(t, target(), login)
								if got := searchResultOf(named, "issue", items[index].issue); (got != nil) != (want > 0) {
									t.Errorf("named issue found=%t, want %t", got != nil, want > 0)
								}
								query.Set("q", word)
							}
						}
					})
				}
			}
		}
	}
	for _, login := range []string{"bob", "alice"} {
		viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range []meaningProjectScope{meaningEveryProject, meaningOneProject, meaningOneProjectJoined} {
			t.Run(fmt.Sprintf("all meaning arms/%s/scope=%d", login, scope), func(t *testing.T) {
				parameters := searchParameters{text: "wibbleflorp", author: authors[0].id, limit: 50, viewer: viewer, who: model.BrowserActor(login)}
				if scope != meaningEveryProject {
					parameters.project = "HOME"
				}
				got := readStatementAnswer(t, t.Context(), database, fullMeaningArmStatement(scope, 0),
					searchMeaningQueryArguments(t.Context(), parameters, queryVector(), embedder.Identity()), searchMeaningScan)
				want := int64(6)
				if login == "bob" {
					want = 0
				}
				if got.total != want || got.reachable != want || int64(len(got.items)) != want {
					t.Errorf("total=%d reachable=%d results=%d, want %d", got.total, got.reachable, len(got.items), want)
				}
			})
		}
	}
}
