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

// TestNoSearchFindsADirectPost writes four posts of no issue and no document, each holding a word
// no other post holds: a direct post written on this build; a direct message the base wrote, which
// the mirror carries as S's direct post; a message to a role that no attempt has brought to a
// session, carried as a post no session owns; and one whose attempt a base relay later sent to S,
// which then takes S as its owner. Each is given what a comment of an issue holds for search, its
// search vector and the keyword table's version of it, which the comment side's conditions keep
// from such a post: so the search arms' own leaving out of a comment of no issue and no document is
// what the test holds, at the present and at a cut. Then each caller searches each word, of REL and
// of every project: alice, whose conversation two of them are; bob, an open person in none; bob's
// agent token; T, a session outside them; and carol, a restricted member named on REL. No answer
// names any of the four posts.
//
// Then the meaning rows: each post's windows hold the embedder's vectors, none of them is copied
// into moved_comment_vectors, which holds no window of a post of no project, and the comment kind
// has no meaning arm but the moved posts' (searchMovedCommentArm), which reads comments of an issue
// alone. So a search by meaning of each post's word, whose vector is the post's own, of REL and of
// every project, at the present and at a cut taken once the windows hold their vectors, names none
// of the posts to bob, bob's agent token, T or carol. A copy of the direct post's window written by
// SQL under REL, the readers' project, gives that arm no row of it among the rows kinds holds, read
// through the statement observer before the comment kind's meaning list, which drops a post of no
// issue and no document whatever arm offers it, could hide one.
//
// Negative controls: with the comment arms' filter (searchCommentOwned) answering true, and the
// page reading a hit's missing issue key as empty (scanSearchPage fails on a hit of no owner, which
// no arm offers while the filter stands), the search at a cut names each post to every caller,
// alice among them. With the moved posts' arm keeping a copy of a post of no issue (its join of the
// issue a left join, and the reader's sight judged on the copy's project), the direct post's copy
// is among the arm's rows kinds holds.
func TestNoSearchFindsADirectPost(t *testing.T) {
	t.Parallel()
	embedder := &relatedWordsEmbedder{}
	observed := &meaningListObserver{}
	rig := newDirectPostRigOn(t, testServerOptions{embedder: embedder, statementObserved: observed.observe})
	ctx := context.Background()
	rig.database.TextVersionsReachMargin = asOfReachMargin
	words := map[string]string{
		"a direct post written on this build":           "zephyrine",
		"a direct message the base wrote":               "xanthoria",
		"a carried role post no session owns":           "quillwort",
		"a carried role post whose owner was set later": "velutinous",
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
	windowOwedOwners(t, rig.served.deps)
	processAllPending(t, rig.database, embedder)
	for what, id := range posts {
		var windows, embedded, copies int
		if err := rig.database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where e.embedding is not null),
			       (select count(*) from moved_comment_vectors v where v.comment_id = $1::uuid)
			  from embeddings e where e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1`, id).
			Scan(&windows, &embedded, &copies); err != nil {
			t.Fatalf("read the windows of %s: %v", what, err)
		}
		if windows == 0 || embedded != windows || copies != 0 {
			t.Fatalf("%s holds %d windows, %d of them embedded, and %d copies, want each window embedded and none copied", what, windows, embedded, copies)
		}
	}
	safeHorizon(t, rig.served)
	embeddedCut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, embeddedCut)
	observed.clear()
	meaningSearch := func(t *testing.T, caller, word, project string, at *asof.Cut) string {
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
		return what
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
	// The readers searched at once, so their meaning statements are counted together: one each.
	observed.mu.Lock()
	readings := observed.readings
	observed.readings = nil
	observed.mu.Unlock()
	if want := len(readers) * len(words) * 2 * 2; len(readings) != want {
		t.Fatalf("the %d searches by meaning sent %d meaning statements, want one each", want, len(readings))
	}
	for _, reading := range readings {
		if reading.err != nil {
			t.Fatalf("read a search's meaning statement's CTEs: %v", reading.err)
		}
	}

	direct, word := posts["a direct post written on this build"], words["a direct post written on this build"]
	seedExec(t, rig.database, "a copy of the direct post's window under REL", `
		insert into moved_comment_vectors (project_key, id, comment_id, covers, model, embedded_at, embedded_hash, content_hash, embedding)
		select 'REL', e.id, $1::uuid, e.covers, e.model, e.embedded_at, e.embedded_hash, e.content_hash, e.embedding
		  from embeddings e where e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1`, direct)
	for _, caller := range readers {
		for _, project := range []string{"REL", ""} {
			if reading := observed.take(t, meaningSearch(t, caller, word, project, nil)); reading.kinds[direct] != 0 {
				t.Errorf("%s's search by meaning of %q (project %q): kinds holds %d rows of the direct post %s, whose window's copy stands under REL, want none: the moved posts' arm reads comments of an issue alone",
					caller, word, project, reading.kinds[direct], direct)
			}
		}
	}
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
