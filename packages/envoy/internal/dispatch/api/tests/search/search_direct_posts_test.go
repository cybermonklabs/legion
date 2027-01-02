//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestNoSearchFindsADirectPost writes three posts of no issue and no document, each holding a word
// no other post holds: a direct post written on this build; a direct message the base wrote, which
// the bridge carries as S's direct post; and a broadcast's copy to S. Each is given what a comment of
// an issue holds for search, its search vector and the keyword table's version of it, which the
// comment side's conditions keep from such a post: so the search arms' own leaving out of a comment
// of no issue and no document is what the test holds, at the present and at a cut. Then each caller
// searches each word, of REL and of every project: alice, whose conversation they are; bob, an open
// person in none; bob's agent token; T, a session outside them; and carol, a restricted member named
// on REL. No answer names any of the three posts.
//
// Then the meaning half: after a pass of the block index and one of the queue, which window and
// embed a comment of REL's issue, none of the posts holds a window or a vector. So a search of each
// post's word that runs its meaning statement, whose query has the vector every window has, of REL
// and of every project, at the present and at a cut taken after the passes, names none of the posts
// to bob, bob's agent token, T or carol. Last, with the meaning vectors filled, the same searches of
// the present read those vectors (searchkit.MeaningVectorArmsHeader): each finds the comment of REL's
// issue, whose text holds no word of the query, and none of the posts.
//
// Negative controls: with the comment arms' filter (SearchCommentOwned) answering true, and the
// page reading a hit's missing issue key as empty (scanSearchRows fails on a hit of no owner, which
// no arm offers while the filter stands), the search at a cut names each post to every caller,
// alice among them. With comment_block_state_owner (20261230200031) dropped, each post holds a
// window after the passes.
func TestNoSearchFindsADirectPost(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{Embedder: embedder})
	ctx := context.Background()
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	words := map[string]string{
		"a direct post written on this build": "zephyrine",
		"a direct message the base wrote":     "xanthoria",
		"a broadcast's copy":                  "yellowhammer",
	}
	posts := map[string]string{
		"a direct post written on this build": rig.Post(t, apitest.DirectSession, apitest.DirectText(words["a direct post written on this build"])),
		"a direct message the base wrote":     rig.BaseDirectMessage(t, apitest.DirectSession, apitest.DirectText(words["a direct message the base wrote"])),
	}
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, rig.Handler, map[string]any{
		"body": apitest.DirectText(words["a broadcast's copy"]), "delivery": "steer", "session_ids": []string{apitest.DirectSession},
	}, "alice"))
	posts["a broadcast's copy"] = testserver.AwaitBroadcastDeliveries(t, rig.Handler, broadcast.ID).Recipients[0].Message.ID
	testserver.AwaitIntentsSettled(t, rig.Database, posts["a broadcast's copy"])
	for what, id := range posts {
		var issue, artifact *string
		if err := rig.Database.Pool.QueryRow(ctx, `select issue_key, artifact_id::text from comments where id = $1::uuid`, id).
			Scan(&issue, &artifact); err != nil {
			t.Fatalf("read the comment of %s: %v", what, err)
		}
		if issue != nil || artifact != nil {
			t.Fatalf("%s is a comment of issue %v and document %v, want neither", what, issue, artifact)
		}
	}
	rig.GiveSearchableText(t, posts)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	const carol = "carol@example.com"
	apitest.SeedExec(t, rig.Database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := access.AddPrincipal(ctx, tx, api.ServerDepsForTest(rig.Served).Events, "REL", access.PrincipalPerson, carol, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("name carol on REL's access list: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	token := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent", nil)
	sessionToken := rig.SessionToken(apitest.StrangerSession, true)
	callers := map[string]func(t *testing.T, target string) *httptest.ResponseRecorder{
		"alice": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		},
		"bob": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "bob")
		},
		"bob's agent token": func(_ *testing.T, target string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer "+token.Token)
			return apitest.ServeSearch(rig.Handler, request)
		},
		"T, a session outside them": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return rig.AsSession(t, sessionToken, http.MethodGet, target, nil)
		},
		"carol, a restricted member": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, carol)
		},
	}
	named := map[string]string{}
	for what, id := range posts {
		named[id] = what
	}
	if !t.Run("by words", func(t *testing.T) {
		for caller, search := range callers {
			t.Run(caller, func(t *testing.T) {
				t.Parallel()
				for what, word := range words {
					t.Run(word, func(t *testing.T) {
						t.Parallel()
						for _, project := range []string{"REL", ""} {
							query := url.Values{"q": {word}, "keywords_only": {"true"}, "limit": {"50"}}
							if project != "" {
								query.Set("project", project)
							}
							target := "/api/v1/search/results?" + query.Encode()
							for _, at := range []*asof.Cut{nil, &cut} {
								read := target
								when := "at the present"
								if at != nil {
									read, when = testserver.WithAsOf(t, target, *at), "at "+at.String()
								}
								response := search(t, read)
								if response.Code != http.StatusOK {
									t.Fatalf("%s's search of %q %s (project %q): status=%d body=%s", caller, word, when, project, response.Code, response.Body.String())
								}
								for _, hit := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
									if found, ok := named[hit.ID]; ok {
										t.Errorf("%s's search of %q (%s) %s (project %q) found %s, a %s hit", caller, word, what, when, project, found, hit.Kind)
									}
								}
							}
						}
					})
				}
			})
		}
	}) {
		return
	}

	testserver.AwaitBackgroundWrites(t, rig.Served)
	issueComment := apitest.SearchComment(t, rig.Handler, rig.Issue, "alice", "A remark on the issue.")
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(rig.Served)))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	if windows := apitest.PostEmbeddingWindows(t, rig.Database, "comment/"+issueComment); windows == 0 {
		t.Fatalf("the passes wrote no window of the comment %s of REL's issue, so they prove nothing of the posts", issueComment)
	}
	for what, id := range posts {
		if windows := apitest.PostEmbeddingWindows(t, rig.Database, "comment/"+id); windows != 0 {
			t.Errorf("%s holds %d windows after the passes, want none", what, windows)
		}
	}
	testserver.SafeHorizon(t, rig.Served)
	embeddedCut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, embeddedCut)
	meaningSearch := func(t *testing.T, caller, word, project string, at *asof.Cut) map[string]bool {
		t.Helper()
		query := url.Values{"q": {word}, "limit": {"50"}}
		if project != "" {
			query.Set("project", project)
		}
		target, when := "/api/v1/search/results?"+query.Encode(), "at the present"
		if at != nil {
			target, when = testserver.WithAsOf(t, target, *at), "at "+at.String()
		}
		what := fmt.Sprintf("%s's search by meaning of %q %s (project %q)", caller, word, when, project)
		response := callers[caller](t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" {
			t.Errorf("%s answered degraded %q, want its meaning statement's answer", what, answer.Degraded)
		}
		hits := map[string]bool{}
		for _, hit := range answer.Results {
			hits[hit.Kind+" "+hit.ID] = true
			if found, ok := named[hit.ID]; ok {
				t.Errorf("%s found %s, a %s hit", what, found, hit.Kind)
			}
		}
		return hits
	}
	readers := slices.DeleteFunc(slices.Sorted(maps.Keys(callers)), func(caller string) bool { return caller == "alice" })
	if !t.Run("by meaning", func(t *testing.T) {
		for _, caller := range readers {
			t.Run(caller, func(t *testing.T) {
				t.Parallel()
				for _, word := range words {
					t.Run(word, func(t *testing.T) {
						t.Parallel()
						for _, project := range []string{"REL", ""} {
							for _, at := range []*asof.Cut{nil, &embeddedCut} {
								meaningSearch(t, caller, word, project, at)
							}
						}
					})
				}
			})
		}
	}) {
		return
	}

	apitest.FillMeaningVectors(t, ctx, rig.Database)
	graphs(t, rig.Database)
	served := rig.Handler
	rig.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(searchkit.MeaningVectorArmsHeader, "all")
		served.ServeHTTP(w, r)
	})
	t.Run("by the meaning vector arms", func(t *testing.T) {
		for _, caller := range readers {
			t.Run(caller, func(t *testing.T) {
				t.Parallel()
				for _, word := range words {
					t.Run(word, func(t *testing.T) {
						t.Parallel()
						for _, project := range []string{"REL", ""} {
							if !meaningSearch(t, caller, word, project, nil)["comment "+issueComment] {
								t.Errorf("%s's search of %q (project %q) by the arms found no comment of REL's issue, which its vector alone answers", caller, word, project)
							}
						}
					})
				}
			})
		}
	})
}
