package api

// thread_followers_v2_test.go holds PUT and DELETE /api/v2/comments/{id}/followers/{session_id} to
// the /api/v1 routes they succeed:
// the follower state one core leaves for both versions, each /api/v1 refusal answered at its
// status with a code the /api/v2 document declares on the operation, the PUT's 200 {session_id,
// since} and the DELETE's 204, and no write for a follow or a leave that changes nothing or that is
// sent again under its Idempotency-Key.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// threadFollowersPattern is the pattern of the comment thread follower routes under /api/v2, and
// under /api/v1 that of the routes they succeed.
const threadFollowersPattern = "/comments/{id}/followers/{session_id}"

// wireThreadFollower is the answer of PUT /api/v2/comments/{id}/followers/{session_id} as a client
// reads it.
type wireThreadFollower struct {
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since"`
}

// followThreadV2 is followThread through /api/v2: session itself follows (PUT, 200) or leaves
// (DELETE, 204) the thread of commentID.
func (f *answersFixture) followThreadV2(t *testing.T, method, commentID, session string) {
	t.Helper()
	response := sessionRequest(t, f.handler, method, "/api/v2/comments/"+commentID+"/followers/"+session, map[string]any{
		"actor": answersActor(session),
	})
	want := http.StatusNoContent
	if method == http.MethodPut {
		want = http.StatusOK
	}
	if response.Code != want {
		t.Fatalf("%s %s as a follower of the thread of comment %s through /api/v2: status=%d body=%s, want %d",
			method, session, commentID, response.Code, response.Body.String(), want)
	}
}

// A session that leaves a thread through the /api/v2 DELETE is not sent a person's later reply
// there, and after the /api/v2 PUT it is, as the session beside it that does the same through the
// /api/v1 routes: both wrote in the thread, and each reply reaches both or neither.
func TestAV2ThreadFollowLeavesTheSameStateAsAV1Follow(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	f.comment(t, map[string]any{"body": "Friday works for me too.", "reply_to": root}, answersOther)
	reached := func(t *testing.T, reply string) (v2, v1 bool) {
		t.Helper()
		return f.reaches(t, reply, answersSession), f.reaches(t, reply, answersOther)
	}

	f.followThreadV2(t, http.MethodDelete, root, answersSession)
	f.followThread(t, http.MethodDelete, root, answersOther)
	afterLeaving := f.comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
	f.publishOutbox(t)
	if v2, v1 := reached(t, afterLeaving); v2 || v1 {
		t.Fatalf("a reply after both sessions left reached %s (left through /api/v2) %v and %s (left through /api/v1) %v, want neither",
			answersSession, v2, answersOther, v1)
	}

	f.followThreadV2(t, http.MethodPut, root, answersSession)
	f.followThread(t, http.MethodPut, root, answersOther)
	afterFollowing := f.comment(t, map[string]any{"body": "Friday, at noon.", "reply_to": root}, "alice")
	f.publishOutbox(t)
	if v2, v1 := reached(t, afterFollowing); !v2 || !v1 {
		t.Fatalf("a reply after both sessions followed again reached %s (through /api/v2) %v and %s (through /api/v1) %v, want both",
			answersSession, v2, answersOther, v1)
	}
}

// rootlessComment seeds two comments on issue that reply to each other, with SQL as
// TestLeavingAThreadByItsDeepestCommentTheOutboxCountsRecordsTheLeaveOnItsRoot seeds its legacy
// replies, and answers one of them: a chain of replies that reaches no root comment within
// maxThreadFollowDepth replies (comments.reply_to has no acyclicity constraint).
func rootlessComment(t *testing.T, tour *routeTour, issue tourIssue) string {
	t.Helper()
	var first, second string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'A legacy reply in a loop.')
		returning id::text
	`, issue.Key).Scan(&first); err != nil {
		t.Fatalf("seed the loop's first comment: %v", err)
	}
	if err := tour.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', 'Its reply, which it answers in turn.', $2)
		returning id::text
	`, issue.Key, first).Scan(&second); err != nil {
		t.Fatalf("seed the loop's second comment: %v", err)
	}
	seedExec(t, tour.database, "the loop of replies", `update comments set reply_to = $2 where id = $1`, first, second)
	return first
}

// Each refusal of the /api/v1 routes is answered by its /api/v2 route at the same status with a
// code the operation declares (holdRefusalAnswer): a credential without the person scope naming
// another session (403 FOLLOWER_FORBIDDEN), a reply in an ask's thread (409 ASK_THREAD, naming the
// ask's follower route under the version asked), a blank session (400 FOLLOWER_INPUT), a comment
// that does not exist (404), and a thread that reaches no root (409, INVALID_COMMENT on /api/v1 and
// COMMENT_THREAD_ROOTLESS on /api/v2). Two conditions take the code another /api/v2 route answers
// them with: a path id that names no comment (/api/v1 400 COMMENT_ID_INPUT,
// /api/v2 404 COMMENT_NOT_FOUND) and a credential without the person scope that sends no body
// (/api/v1 415, /api/v2 400 ACTOR_KIND). A PUT answers 200 with {session_id, since} and a DELETE
// 204.
func TestTheV2ThreadFollowRoutesRefuseAsTheV1RoutesRefuse(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	contract := newTourContract(t)
	issue := tour.issue(t)
	root := tour.comment(t, issue)
	inAsk := tour.askThreadComment(t, issue)
	var ask string
	if err := tour.database.Pool.QueryRow(t.Context(), `select ask_id::text from comments where id = $1`, inAsk).Scan(&ask); err != nil {
		t.Fatalf("read the ask of the reply in its thread: %v", err)
	}
	rootless := rootlessComment(t, tour, issue)
	alice, agent := tourPerson("alice"), tourBearer("agent-token")
	asItself := map[string]any{"actor": map[string]any{"kind": "session", "id": tourSession}}
	asAnother := map[string]any{"actor": map[string]any{"kind": "session", "id": "session-thread-another"}}

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		v2 := tour.requireMounted(t, method, threadFollowersPattern)
		v1 := mountedV1Route(t, tour, method, "/api/v1"+threadFollowersPattern)
		for _, test := range []struct {
			name             string
			comment, session string
			body             any
			as               tourCaller
			// bare sends no body and no Content-Type.
			bare   bool
			v1, v2 apicode.Code
			// rootsCode marks a condition /api/v2 answers with the code another /api/v2 route
			// gives it, at that code's status, rather than at /api/v1's.
			rootsCode bool
		}{
			{name: "a credential without the person scope naming another session", comment: root, session: tourSession,
				body: asAnother, as: agent, v1: apicode.FollowerForbidden, v2: apicode.FollowerForbidden},
			{name: "a reply in an ask's thread", comment: inAsk, session: tourSession,
				body: asItself, as: agent, v1: apicode.AskThread, v2: apicode.AskThread},
			{name: "a blank session", comment: root, session: " ", as: alice, v1: apicode.FollowerInput, v2: apicode.FollowerInput},
			{name: "a comment that does not exist", comment: uuid.NewString(), session: tourSession, as: alice,
				v1: apicode.NotFound, v2: apicode.CommentNotFound},
			{name: "a thread that reaches no root", comment: rootless, session: tourSession, as: alice,
				v1: apicode.ThreadRootless, v2: apicode.ThreadRootless},
			{name: "a path id that names no comment", comment: "not-a-uuid", session: tourSession, as: alice,
				v1: apicode.CommentIDInput, v2: apicode.CommentNotFound, rootsCode: true},
			{name: "a credential without the person scope that sends no body", comment: root, session: tourSession, as: agent, bare: true,
				v1: apicode.JSONContentType, v2: apicode.ActorKind, rootsCode: true},
		} {
			t.Run(method+" "+test.name, func(t *testing.T) {
				request := tourRequest{Path: map[string]string{"id": test.comment, "session_id": test.session}, Body: test.body, As: test.as}
				send := func(route apiRoute) *httptest.ResponseRecorder {
					sending := tour.request(t, route, request, "")
					if test.bare {
						sending.Header.Del("Content-Type")
					}
					return tour.serve(sending)
				}
				refused := func(route apiRoute, response *httptest.ResponseRecorder, status int, code string) {
					t.Helper()
					got, message := refusalOf(t, response)
					if response.Code != status || got != code {
						t.Fatalf("%s %s with %s answered %d %s, want %d %s", method, route.Pattern, test.name, response.Code, response.Body.String(), status, code)
					}
					if test.v1 != apicode.AskThread {
						return
					}
					prefix := versionPrefix(route.Version)
					if names := prefix + "/asks/" + ask + "/followers/" + tourSession; !strings.Contains(message, names) {
						t.Errorf("%s %s refused a reply in an ask's thread with %q, which names no %s %s", method, route.Pattern, message, method, names)
					}
				}
				refused(v1, send(v1), test.v1.V1Status(), test.v1.V1Name())
				if !test.rootsCode && test.v2.Status() != test.v1.V1Status() {
					t.Fatalf("the case wants %s on /api/v2 and %s on /api/v1, two statuses", test.v2, test.v1)
				}
				answer := send(v2)
				refused(v2, answer, test.v2.Status(), test.v2.Name())
				contract.holdRefusalAnswer(t, v2, answer, test.v2)
			})
		}
	}

	t.Run("a PUT answers 200 with the follower and a DELETE 204", func(t *testing.T) {
		const session = "session-thread-follower"
		request := tourRequest{Path: map[string]string{"id": root, "session_id": session}, As: alice}
		put := tour.requireMounted(t, http.MethodPut, threadFollowersPattern)
		followed := tour.send(t, put, request, "")
		if followed.Code != http.StatusOK {
			t.Fatalf("PUT %s answered %d %s, want 200", put.Pattern, followed.Code, followed.Body.String())
		}
		contract.hold(t, put, followed)
		var since time.Time
		if err := tour.database.Pool.QueryRow(t.Context(), `
			select since from comment_thread_follows where comment_id = $1 and session_id = $2 and follows
		`, root, session).Scan(&since); err != nil {
			t.Fatalf("read the recorded follow: %v", err)
		}
		if answer := decodeBody[wireThreadFollower](t, followed); answer.SessionID != session || !answer.Since.Equal(since) {
			t.Fatalf("PUT %s answered %+v, want session %s since the follow recorded at %v", put.Pattern, answer, session, since)
		}
		remove := tour.requireMounted(t, http.MethodDelete, threadFollowersPattern)
		if left := tour.send(t, remove, request, ""); left.Code != http.StatusNoContent || left.Body.Len() != 0 {
			t.Fatalf("DELETE %s answered %d %q, want 204 with no body", remove.Pattern, left.Code, left.Body.String())
		}
	})
}

// A PUT of a session the thread reaches already, by its choice to follow it or by a comment it
// wrote there, and a DELETE of a session whose leave stands, each change nothing: each appends no
// event and answers what the same request answered the first time. The PUT answers since when the
// thread reaches the session: the follow it recorded, or the first comment it wrote in the thread.
func TestAV2ThreadFollowThatChangesNothingWritesNoEvent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	put := tour.requireMounted(t, http.MethodPut, threadFollowersPattern)
	remove := tour.requireMounted(t, http.MethodDelete, threadFollowersPattern)
	issue := tour.issue(t)
	root := tour.comment(t, issue)
	// asWritten is an answer less the write's recipients (write_recipients.go), which name the events
	// a write appended: a second request that changes nothing appends none, so only the rest of its
	// answer is the first answer's.
	asWritten := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Body.Len() == 0 {
			return ""
		}
		body := decodeBody[map[string]json.RawMessage](t, response)
		delete(body, "write_recipients")
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the answer %s: %v", response.Body.String(), err)
		}
		return string(encoded)
	}
	// twice sends route the request for session twice, unkeyed, and fails unless the first answers
	// status, appending one event where changes says it changes the thread and none elsewhere, and
	// the second answers what the first did, beside its recipients, and appends no event. It answers
	// the first answer.
	twice := func(t *testing.T, route apiRoute, session string, status int, changes bool) *httptest.ResponseRecorder {
		t.Helper()
		request := tourRequest{Path: map[string]string{"id": root, "session_id": session}, As: tourPerson("alice")}
		before := tour.eventCount(t, "", "")
		first := tour.send(t, route, request, "")
		if first.Code != status {
			t.Fatalf("%s %s for %s answered %d %s, want %d", route.Method, route.Pattern, session, first.Code, first.Body.String(), status)
		}
		between := tour.eventCount(t, "", "")
		if wrote := between - before; changes && wrote != 1 || !changes && wrote != 0 {
			t.Fatalf("%s %s for %s appended %d events, want a change %v", route.Method, route.Pattern, session, wrote, changes)
		}
		again := tour.send(t, route, request, "")
		if again.Code != first.Code || asWritten(t, again) != asWritten(t, first) {
			t.Fatalf("%s %s for %s again answered %d %s, want what it answered first, %d %s",
				route.Method, route.Pattern, session, again.Code, again.Body.String(), first.Code, first.Body.String())
		}
		if after := tour.eventCount(t, "", ""); after != between {
			t.Fatalf("%s %s for %s again appended %d events, want none", route.Method, route.Pattern, session, after-between)
		}
		return first
	}
	since := func(t *testing.T, query, id string, args ...any) time.Time {
		t.Helper()
		var at time.Time
		if err := tour.database.Pool.QueryRow(t.Context(), query, args...).Scan(&at); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return at
	}

	t.Run("a session following by its choice", func(t *testing.T) {
		const chooser = "session-thread-chooser"
		followed := decodeBody[wireThreadFollower](t, twice(t, put, chooser, http.StatusOK, true))
		recorded := since(t, `select since from comment_thread_follows where comment_id = $1 and session_id = $2`, "the recorded follow", root, chooser)
		if followed.SessionID != chooser || !followed.Since.Equal(recorded) {
			t.Fatalf("the follow answered %+v, want %s since its recorded follow at %v", followed, chooser, recorded)
		}
		twice(t, remove, chooser, http.StatusNoContent, true)
	})

	t.Run("a session following by the comments it wrote", func(t *testing.T) {
		var written []string
		for _, body := range []string{"Friday.", "Friday, at noon."} {
			written = append(written, createThreadComment(t, tour.handler, issue.Key, map[string]any{
				"body": body, "reply_to": root, "actor": map[string]any{"kind": "session", "id": tourSession},
			}, "").ID)
		}
		first := since(t, `select created_at from comments where id = $1`, "the session's first reply", written[0])
		followed := decodeBody[wireThreadFollower](t, twice(t, put, tourSession, http.StatusOK, false))
		if followed.SessionID != tourSession || !followed.Since.Equal(first) {
			t.Fatalf("the follow of a session that wrote in the thread answered %+v, want %s since its first reply there at %v", followed, tourSession, first)
		}
	})
}

// A PUT and a DELETE sent again under its Idempotency-Key answer the answer the key keeps, marked a
// replay, and write nothing: a follow replayed after the session left leaves it left, and a leave
// replayed after it followed again leaves it following.
func TestAV2ThreadFollowReplaysUnderItsIdempotencyKey(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	put := tour.requireMounted(t, http.MethodPut, threadFollowersPattern)
	remove := tour.requireMounted(t, http.MethodDelete, threadFollowersPattern)
	root := tour.comment(t, tour.issue(t))
	const session = "session-thread-replayed"
	request := tourRequest{Path: map[string]string{"id": root, "session_id": session}, As: tourPerson("alice")}
	follows := func(t *testing.T) bool {
		t.Helper()
		var follows bool
		if err := tour.database.Pool.QueryRow(t.Context(), `
			select follows from comment_thread_follows where comment_id = $1 and session_id = $2
		`, root, session).Scan(&follows); err != nil {
			t.Fatalf("read the session's place in the thread: %v", err)
		}
		return follows
	}
	followKey, leaveKey := uuid.NewString(), uuid.NewString()
	followed := tour.send(t, put, request, followKey)
	if followed.Code != http.StatusOK {
		t.Fatalf("the follow answered %d %s, want 200", followed.Code, followed.Body.String())
	}
	if left := tour.send(t, remove, request, leaveKey); left.Code != http.StatusNoContent {
		t.Fatalf("the leave answered %d %s, want 204", left.Code, left.Body.String())
	}

	events := tour.eventCount(t, "", "")
	again := tour.send(t, put, request, followKey)
	if again.Code != http.StatusOK || !replayed(again) || again.Body.String() != followed.Body.String() {
		t.Fatalf("the follow again under its key answered %d %s (replayed %v), want its first answer %s replayed",
			again.Code, again.Body.String(), replayed(again), followed.Body.String())
	}
	if after := tour.eventCount(t, "", ""); after != events || follows(t) {
		t.Fatalf("the replayed follow appended %d events and left the session following %v, want nothing written", after-events, follows(t))
	}

	if refollowed := tour.send(t, put, request, uuid.NewString()); refollowed.Code != http.StatusOK {
		t.Fatalf("a follow under a new key answered %d %s, want 200", refollowed.Code, refollowed.Body.String())
	}
	events = tour.eventCount(t, "", "")
	againLeft := tour.send(t, remove, request, leaveKey)
	if againLeft.Code != http.StatusNoContent || !replayed(againLeft) {
		t.Fatalf("the leave again under its key answered %d %s (replayed %v), want its 204 replayed", againLeft.Code, againLeft.Body.String(), replayed(againLeft))
	}
	if after := tour.eventCount(t, "", ""); after != events || !follows(t) {
		t.Fatalf("the replayed leave appended %d events and left the session following %v, want nothing written", after-events, follows(t))
	}
}
