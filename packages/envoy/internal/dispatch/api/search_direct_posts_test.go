package api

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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestNoSearchFindsADirectPost writes five posts of no issue and no document, each holding a word
// no other post holds: a direct post written on this build; a direct message the base wrote, which
// the mirror carries as S's direct post; a message to a role that no attempt has brought to a
// session, carried as a post no session owns; one whose attempt a base relay later sent to S,
// which then takes S as its owner; and a broadcast's copy to S. Each is given what a comment of an issue holds for search, its
// search vector and the keyword table's version of it, which the comment side's conditions keep
// from such a post: so the search arms' own leaving out of a comment of no issue and no document is
// what the test holds, at the present and at a cut. Then each caller searches each word, of REL and
// of every project: alice, whose conversation they are; bob, an open person in none; bob's
// agent token; T, a session outside them; and carol, a restricted member named on REL. No answer
// names any of the five posts.
//
// Then the meaning half: after a pass of the block index and one of the queue, which window and
// embed a comment of REL's issue, none of the posts holds a window or a vector. So a search of each
// post's word that runs its meaning statement, whose query has the vector every window has, of REL
// and of every project, at the present and at a cut taken after the passes, names none of the posts
// to bob, bob's agent token, T or carol.
//
// Negative controls: with the comment arms' filter (searchCommentOwned) answering true, and the
// page reading a hit's missing issue key as empty (scanSearchPage fails on a hit of no owner, which
// no arm offers while the filter stands), the search at a cut names each post to every caller,
// alice among them. With comment_block_state_owner (20261227170031) dropped, each post holds a
// window after the passes.
func TestNoSearchFindsADirectPost(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	rig := newDirectPostRigOn(t, testServerOptions{embedder: embedder})
	ctx := context.Background()
	rig.database.TextVersionsReachMargin = asOfReachMargin
	words := map[string]string{
		"a direct post written on this build":           "zephyrine",
		"a direct message the base wrote":               "xanthoria",
		"a carried role post no session owns":           "quillwort",
		"a carried role post whose owner was set later": "velutinous",
		"a broadcast's copy":                            "yellowhammer",
	}
	posts := map[string]string{
		"a direct post written on this build": rig.post(t, "v1", directSession, directText(words["a direct post written on this build"])),
		"a direct message the base wrote":     rig.baseDirectMessage(t, directSession, directText(words["a direct message the base wrote"])),
		"a carried role post no session owns": rig.ownerlessRolePost(t, directText(words["a carried role post no session owns"])),
	}
	later := rig.ownerlessRolePost(t, directText(words["a carried role post whose owner was set later"]))
	if _, err := rig.database.Pool.Exec(ctx, `update message_deliveries set session_id = $2, state = 'sent' where message_id = $1::uuid`, later, directSession); err != nil {
		t.Fatalf("send the role post's attempt to %s, as a base relay does: %v", directSession, err)
	}
	posts["a carried role post whose owner was set later"] = later
	broadcast := decodeBody[broadcastResponse](t, postBroadcast(t, rig.handler, map[string]any{
		"body": directText(words["a broadcast's copy"]), "delivery": "steer", "session_ids": []string{directSession},
	}, "alice"))
	posts["a broadcast's copy"] = awaitBroadcastDeliveries(t, rig.handler, broadcast.ID).Recipients[0].Message.ID
	awaitIntentsSettled(t, rig.database, posts["a broadcast's copy"])
	for what, id := range posts {
		var issue, artifact, owner *string
		if err := rig.database.Pool.QueryRow(ctx, `select issue_key, artifact_id::text, direct_session_id from comments where id = $1::uuid`, id).
			Scan(&issue, &artifact, &owner); err != nil {
			t.Fatalf("read the comment of %s: %v", what, err)
		}
		if issue != nil || artifact != nil {
			t.Fatalf("%s is a comment of issue %v and document %v, want neither", what, issue, artifact)
		}
		if (what == "a carried role post no session owns") != (owner == nil) {
			t.Fatalf("%s is owned by %v", what, owner)
		}
	}
	rig.giveSearchableText(t, posts)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)

	const carol = "carol@example.com"
	seedExec(t, rig.database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := access.AddPrincipal(ctx, tx, rig.served.deps.Events, "REL", access.PrincipalPerson, carol, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("name carol on REL's access list: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	token := mintPersonalToken(t, rig.handler, "bob", "bob's agent", nil)
	sessionToken := rig.sessionToken(outsideSession, true)
	callers := map[string]func(t *testing.T, target string) *httptest.ResponseRecorder{
		"alice": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		},
		"bob": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "bob")
		},
		"bob's agent token": func(_ *testing.T, target string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer "+token.Token)
			return serveSearch(rig.handler, request)
		},
		"T, a session outside them": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return rig.asSession(t, sessionToken, http.MethodGet, target, nil)
		},
		"carol, a restricted member": func(t *testing.T, target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, carol)
		},
	}
	named := map[string]string{}
	for what, id := range posts {
		named[id] = what
	}
	// Each search sends its statements one after another for 100 to 300 ms, and no search reads
	// what another wrote, so each caller searches each word at once with the others.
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
									read, when = withAsOf(t, target, *at), "at "+at.String()
								}
								response := search(t, read)
								if response.Code != http.StatusOK {
									t.Fatalf("%s's search of %q %s (project %q): status=%d body=%s", caller, word, when, project, response.Code, response.Body.String())
								}
								for _, hit := range decodeBody[displaymodel.SearchResponse](t, response).Results {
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

	awaitBackgroundWrites(t, rig.served)
	issueComment := searchComment(t, rig.handler, rig.issue, "alice", "A remark on the issue.")
	windowOwedOwners(t, rig.served.deps)
	processAllPending(t, rig.database, embedder)
	if windows := postEmbeddingWindows(t, rig.database, "comment/"+issueComment); windows == 0 {
		t.Fatalf("the passes wrote no window of the comment %s of REL's issue, so they prove nothing of the posts", issueComment)
	}
	for what, id := range posts {
		if windows := postEmbeddingWindows(t, rig.database, "comment/"+id); windows != 0 {
			t.Errorf("%s holds %d windows after the passes, want none", what, windows)
		}
	}
	safeHorizon(t, rig.served)
	embeddedCut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, embeddedCut)
	meaningSearch := func(t *testing.T, caller, word, project string, at *asof.Cut) {
		t.Helper()
		query := url.Values{"q": {word}, "limit": {"50"}}
		if project != "" {
			query.Set("project", project)
		}
		target, when := "/api/v1/search/results?"+query.Encode(), "at the present"
		if at != nil {
			target, when = withAsOf(t, target, *at), "at "+at.String()
		}
		what := fmt.Sprintf("%s's search by meaning of %q %s (project %q)", caller, word, when, project)
		response := callers[caller](t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" {
			t.Errorf("%s answered degraded %q, want its meaning statement's answer", what, answer.Degraded)
		}
		for _, hit := range answer.Results {
			if found, ok := named[hit.ID]; ok {
				t.Errorf("%s found %s, a %s hit", what, found, hit.Kind)
			}
		}
	}
	readers := slices.DeleteFunc(slices.Sorted(maps.Keys(callers)), func(caller string) bool { return caller == "alice" })
	t.Run("by meaning", func(t *testing.T) {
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
	})
}

// baseDirectMessage writes, as a base process writes it, alice's direct message of body to
// session with its attempt sent there, and answers its id: the mirror carries it as session's
// direct post.
func (rig *directPostRig) baseDirectMessage(t *testing.T, session, body string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ($1::jsonb, $2, $3) returning id::text`,
		`{"kind":"user","id":"alice"}`, body, "session:"+session).Scan(&id); err != nil {
		t.Fatalf("write a base direct message to %s: %v", session, err)
	}
	if _, err := storetest.ExecAttempts(ctx, rig.database.Pool, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', $2, 'sent')`, id, session); err != nil {
		t.Fatalf("write the sent attempt of the base message %s: %v", id, err)
	}
	return id
}

// giveSearchableText gives each comment of posts what a comment of the rig's issue holds for
// search: its search vector, as comments_search makes it, and a version in the keyword table at
// its creation, as the fill writes a comment's, under the project REL.
func (rig *directPostRig) giveSearchableText(t *testing.T, posts map[string]string) {
	t.Helper()
	for what, id := range posts {
		if _, err := rig.database.Pool.Exec(context.Background(), `
			update comments set search = search_vector('', search_text(body)) where id = $1::uuid`, id); err != nil {
			t.Fatalf("give %s a search vector: %v", what, err)
		}
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'comment', c.id::text, null, 'REL', 0, 0, c.created_at, c.body, 'event', search_vector('', search_text(c.body))
			  from comments c where c.id = $1::uuid`, id); err != nil {
			t.Fatalf("write the keyword table's version of %s: %v", what, err)
		}
	}
}

// searchPhraseTarget is a keyword search of REL at the present for body as one phrase, deep
// enough that a post holding it is on the page.
func searchPhraseTarget(body string) string {
	return "/api/v1/search/results?" + url.Values{
		"q": {`"` + body + `"`}, "project": {"REL"}, "keywords_only": {"true"}, "limit": {"50"},
	}.Encode()
}

// searchHitsAsComment is answer, a search's, where every hit that names the post id is a comment
// hit, and the kinds of the hits that name it where one is not: a moved post is found once, as
// its comment, and never as a message.
func searchHitsAsComment(answer any, id string) any {
	var kinds []any
	walkJSON(answer, func(value any) {
		if object, ok := value.(map[string]any); ok && object["id"] == id {
			kinds = append(kinds, object["kind"])
		}
	})
	for _, kind := range kinds {
		if kind != "comment" {
			return map[string]any{"kinds of the hits that name the post": kinds}
		}
	}
	if len(kinds) > 1 {
		return map[string]any{"hits that name the post": len(kinds)}
	}
	return answer
}

// drainSearchItems drains the search items queue to its end, as the worker beside a server does.
func (rig *releaseOneRig) drainSearchItems(t *testing.T) {
	t.Helper()
	for {
		taken, err := rig.database.DrainSearchItemsQueue(context.Background(), versions.HeadForm)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken < store.SearchItemsQueueBatch {
			return
		}
	}
}

// baseEditOfAMovedPost writes body as the new body of the moved post id, as a base process edits
// a message, which the mirror carries to its comment; a post of this build, which has no message
// side, it leaves as it is. The related-item check lists one item of each issue, so a reader of
// it singles a post out by words no other post of the rig's issue holds.
func (rig *releaseOneRig) baseEditOfAMovedPost(t *testing.T, id, body string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update `+baseWriteMarker+` messages set body = $2, edited_at = now() where id = $1::uuid`, id, body); err != nil {
		t.Fatalf("edit the moved post %s as a base process does: %v", id, err)
	}
}
