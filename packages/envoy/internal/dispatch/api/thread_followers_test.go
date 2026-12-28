package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox/threadreach"
)

func (f *answersFixture) followThread(t *testing.T, method, commentID, session string) {
	t.Helper()
	response := sessionRequest(t, f.handler, method, "/api/v1/comments/"+commentID+"/followers/"+session, map[string]any{
		"actor": answersActor(session),
	})
	if response.Code != http.StatusNoContent {
		t.Fatalf("%s %s as a follower of the thread of comment %s: status=%d body=%s", method, session, commentID, response.Code, response.Body.String())
	}
}

func (f *answersFixture) reaches(t *testing.T, commentID, session string) bool {
	t.Helper()
	return slices.Contains(f.destinations(t, "comment.created", commentID), contracts.LegacyAgentSubject(session))
}

func TestASessionThatLeftACommentThreadIsNotSentItsLaterReplies(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	f.comment(t, map[string]any{"body": "Friday works for me too.", "reply_to": root}, answersOther)
	f.followThread(t, http.MethodDelete, root, answersSession)

	reply := f.comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
	f.publishOutbox(t)

	if f.reaches(t, reply, answersSession) {
		t.Fatalf("the reply reached %s, which left the thread", answersSession)
	}
	if !f.reaches(t, reply, answersOther) {
		t.Fatalf("the reply did not reach %s, which wrote in the thread and stayed", answersOther)
	}
	f.empty(t, answersSession)
	if item := f.only(t, answersOther); item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedInCommentThread {
		t.Fatalf("%s's item = %+v, want alice's reply %s in the thread", answersOther, item, reply)
	}
}

func TestLeavingAThreadByAReplysIDLeavesTheWholeThread(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	own := f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	f.followThread(t, http.MethodDelete, own, answersSession)

	reply := f.comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": own}, "alice")
	f.publishOutbox(t)
	if f.reaches(t, reply, answersSession) {
		t.Fatalf("the reply reached %s, which left the thread through its own reply's id", answersSession)
	}
}

func TestLeavingAThreadByItsDeepestCommentTheOutboxCountsRecordsTheLeaveOnItsRoot(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	ctx := context.Background()
	deepest := root
	for range threadreach.MaxDepth {
		if err := f.database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, reply_to)
			values ($1, '{"kind":"user","id":"alice"}', 'A legacy nested reply.', $2)
			returning id::text
		`, f.issue, deepest).Scan(&deepest); err != nil {
			t.Fatalf("seed a nested reply: %v", err)
		}
	}
	f.followThread(t, http.MethodDelete, deepest, answersSession)
	var recorded string
	if err := f.database.Pool.QueryRow(ctx, `
		select comment_id::text from comment_thread_follows where session_id = $1 and not follows
	`, answersSession).Scan(&recorded); err != nil {
		t.Fatalf("read the recorded leave: %v", err)
	}
	if recorded != root {
		t.Fatalf("the leave is recorded on %s, want the thread's root %s", recorded, root)
	}
}

func TestAReplyThatMentionsASessionThatLeftTheThreadStillReachesIt(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	f.followThread(t, http.MethodDelete, root, answersSession)

	mention := f.comment(t, map[string]any{
		"body": "@answers, can you confirm Friday?", "reply_to": root,
		"mentions": []map[string]any{{"target": "session:" + answersSession}},
	}, "alice")
	f.publishOutbox(t)
	if !f.sentCommentDelivery(t, mention, answersSession) {
		t.Fatalf("the mention of %s in the thread it left was not delivered", answersSession)
	}
	if item := f.only(t, answersSession); item.ID != mention || item.Relation != model.SessionAnswerRelationMentionedYou {
		t.Fatalf("%s's item = %+v, want alice's mention %s", answersSession, item, mention)
	}
}

func TestASessionRejoinsAThreadItLeftByFollowingOrByWritingInIt(t *testing.T) {
	t.Parallel()
	t.Run("follow", func(t *testing.T) {
		t.Parallel()
		f := newAnswersFixture(t)
		root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
		f.followThread(t, http.MethodDelete, root, answersSession)
		f.followThread(t, http.MethodPut, root, answersSession)

		reply := f.comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
		f.publishOutbox(t)
		if !f.reaches(t, reply, answersSession) {
			t.Fatalf("the reply did not reach %s, which followed the thread again", answersSession)
		}
	})
	t.Run("write", func(t *testing.T) {
		t.Parallel()
		f := newAnswersFixture(t)
		root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
		f.followThread(t, http.MethodDelete, root, answersSession)
		f.comment(t, map[string]any{"body": "On second thought, Thursday.", "reply_to": root}, answersSession)

		reply := f.comment(t, map[string]any{"body": "Thursday it is.", "reply_to": root}, "alice")
		f.publishOutbox(t)
		if !f.reaches(t, reply, answersSession) {
			t.Fatalf("the reply did not reach %s, which wrote in the thread after it left", answersSession)
		}
	})
	t.Run("a thread never written in", func(t *testing.T) {
		t.Parallel()
		f := newAnswersFixture(t)
		root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.followThread(t, http.MethodPut, root, answersSession)

		reply := f.comment(t, map[string]any{"body": "Friday, then.", "reply_to": root}, "bob")
		f.publishOutbox(t)
		if !f.reaches(t, reply, answersSession) {
			t.Fatalf("the reply did not reach %s, which followed a thread it never wrote in", answersSession)
		}
	})
}

func TestACommentsAnswerNamesTheThreadItMadeTheSessionFollow(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	comments := "/api/v1/issues/" + f.issue + "/comments"
	post := func(actor string, body map[string]any) (id, joined string) {
		t.Helper()
		written := decodeBody[struct {
			ID     string `json:"id"`
			Joined string `json:"joined_thread"`
		}](t, f.request(t, http.MethodPost, comments, body, actor))
		return written.ID, written.Joined
	}
	reply := func(actor, root string) string {
		t.Helper()
		_, joined := post(actor, map[string]any{"body": "Friday.", "reply_to": root})
		return joined
	}

	root, joined := post("alice", map[string]any{"body": "Which day do we cut the release?"})
	if joined != "" {
		t.Fatalf("a person's comment names thread %s, want none", joined)
	}
	if joined := reply(answersSession, root); joined != root {
		t.Fatalf("the first reply of %s names thread %q, want %s", answersSession, joined, root)
	}
	latest := f.comment(t, map[string]any{"body": "Which hour?", "reply_to": root}, "alice")
	f.publishOutbox(t)
	if !f.reaches(t, latest, answersSession) {
		t.Fatalf("the reply did not reach %s, which wrote in the thread", answersSession)
	}
	if f.reaches(t, latest, answersOther) {
		t.Fatalf("the reply reached %s, which has nothing to do with the thread", answersOther)
	}
	if joined := reply(answersSession, latest); joined != "" {
		t.Fatalf("the second reply of %s names thread %s, which it already follows", answersSession, joined)
	}
	f.followThread(t, http.MethodDelete, root, answersSession)
	if joined := reply(answersSession, latest); joined != root {
		t.Fatalf("the reply that rejoins %s to the thread names %q, want %s", answersSession, joined, root)
	}
	f.followThread(t, http.MethodPut, root, answersOther)
	if joined := reply(answersOther, root); joined != "" {
		t.Fatalf("the first reply of %s names thread %s, which it followed before", answersOther, joined)
	}
	own, joined := post(answersSession, map[string]any{"body": "Shall we tag it too?"})
	if joined != own {
		t.Fatalf("a comment that starts a thread names thread %q, want itself, %s", joined, own)
	}
	if joined := reply(answersSession, own); joined != "" {
		t.Fatalf("a reply of %s in the thread it started names thread %s", answersSession, joined)
	}
	ask := f.ask(t, answersOther, "Which database?")
	if _, joined := post(answersSession, map[string]any{"body": "Which version?", "ask_id": ask}); joined != "" {
		t.Fatalf("a reply to an ask names thread %s, want none", joined)
	}
}

func TestThreadFollowChangesAppendOneEventEach(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	own := f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	f.followThread(t, http.MethodPut, own, answersSession)
	f.followThread(t, http.MethodDelete, own, answersSession)
	f.followThread(t, http.MethodDelete, root, answersSession)
	f.followThread(t, http.MethodPut, root, answersSession)
	f.followThread(t, http.MethodPut, root, answersSession)

	rows, err := f.database.Pool.Query(context.Background(), `
		select type, payload->>'comment_id', payload->>'session_id', payload->'by'->>'id', actor->>'id'
		from events where type like 'thread.%' order by id
	`)
	if err != nil {
		t.Fatalf("read thread follow events: %v", err)
	}
	defer rows.Close()
	var seen []string
	for rows.Next() {
		var kind, comment, session, by, actor string
		if err := rows.Scan(&kind, &comment, &session, &by, &actor); err != nil {
			t.Fatalf("scan thread follow event: %v", err)
		}
		if comment != root || session != answersSession || by != answersSession || actor != answersSession {
			t.Fatalf("%s names comment %s session %s by %s actor %s, want the root %s and %s throughout", kind, comment, session, by, actor, root, answersSession)
		}
		seen = append(seen, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read thread follow events: %v", err)
	}
	if want := []string{"thread.follower_removed", "thread.follower_added"}; !slices.Equal(seen, want) {
		t.Fatalf("thread follow events = %v, want %v: a session that wrote in the thread already follows it, and each repeat changes nothing", seen, want)
	}
}

func TestOnlyACopySentForFollowingTheThreadSaysSo(t *testing.T) {
	t.Parallel()
	published := &recordingOutboxPublisher{}
	f := newAnswersFixtureThrough(t, published)
	const specOnly = "session-spec-only"
	f.credit(t, answersActor(specSession))
	f.credit(t, answersActor(specOnly))
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	for _, session := range []string{answersSession, specSession, answersOther} {
		f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, session)
	}

	// sent answers a person's reply with whether each session in want got a copy that says it
	// follows the thread, and fails on a copy that says so to anyone want does not mark.
	sent := func(body string, want map[string]bool) {
		t.Helper()
		reply := f.comment(t, map[string]any{"body": body, "reply_to": root}, "alice")
		f.publishOutbox(t)
		says := map[string]bool{}
		for topic, copied := range published.copiesOf(t, "comment.created", reply) {
			var frame struct {
				FollowsThread bool `json:"follows_thread"`
			}
			if err := json.Unmarshal([]byte(copied.Payload), &frame); err != nil {
				t.Fatalf("decode the copy handed on %s: %v", topic, err)
			}
			says[topic] = frame.FollowsThread
		}
		marked := map[string]bool{}
		for session, follows := range want {
			topic := contracts.LegacyAgentSubject(session)
			got, delivered := says[topic]
			if !delivered || got != follows {
				t.Fatalf("%q: the copy to %s: sent=%t follows_thread=%t, want sent with %t", body, session, delivered, got, follows)
			}
			marked[topic] = follows
		}
		for topic, follows := range says {
			if follows && !marked[topic] {
				t.Fatalf("%q: the copy on %s says it follows the thread, want none there", body, topic)
			}
		}
	}

	// Nobody claims or routes the issue, so the spec's credit reaches its authors first.
	sent("Which hour?", map[string]bool{answersSession: true, specSession: true, answersOther: true, specOnly: false})
	claimed := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/claim", map[string]any{
		"actor": claimActorBody(answersOther, "The claimant"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", f.issue, claimed.Code, claimed.Body.String())
	}
	sent("And the tag?", map[string]bool{answersSession: true, specSession: true, answersOther: false})
}

// If this test fails because it is brittle, delete it.
func TestTheThreadFollowRouteActsOnTheCallersOwnSessionAndRefusesAnAsksThread(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)

	other := sessionRequest(t, f.handler, http.MethodDelete, "/api/v1/comments/"+root+"/followers/"+answersSession, map[string]any{
		"actor": answersActor(answersOther),
	})
	if other.Code != http.StatusForbidden || responseCode(t, other) != "FOLLOWER_FORBIDDEN" {
		t.Fatalf("another session's unfollow: status=%d body=%s, want 403 FOLLOWER_FORBIDDEN", other.Code, other.Body.String())
	}

	person := dispatchRequest(t, f.handler, http.MethodDelete, "/api/v1/comments/"+root+"/followers/"+answersSession, nil, "alice")
	if person.Code != http.StatusNoContent {
		t.Fatalf("a person's unfollow of %s: status=%d body=%s", answersSession, person.Code, person.Body.String())
	}
	var actor, by string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select actor->>'id', payload->'by'->>'id' from events where type = 'thread.follower_removed'
	`).Scan(&actor, &by); err != nil {
		t.Fatalf("read the person's thread.follower_removed: %v", err)
	}
	if actor != "alice" || by != "alice" {
		t.Fatalf("thread.follower_removed actor=%s by=%s, want alice's own act", actor, by)
	}

	askID := f.ask(t, answersSession, "Which database backs the queue?")
	askReply := f.comment(t, map[string]any{"body": "Which pool size?", "ask_id": askID}, "alice")
	refused := sessionRequest(t, f.handler, http.MethodDelete, "/api/v1/comments/"+askReply+"/followers/"+answersSession, map[string]any{
		"actor": answersActor(answersSession),
	})
	if refused.Code != http.StatusConflict || responseCode(t, refused) != "ASK_THREAD" {
		t.Fatalf("unfollow of an ask thread's comment: status=%d body=%s, want 409 ASK_THREAD", refused.Code, refused.Body.String())
	}

	missing := sessionRequest(t, f.handler, http.MethodDelete, "/api/v1/comments/00000000-0000-4000-8000-000000000001/followers/"+answersSession, map[string]any{
		"actor": answersActor(answersSession),
	})
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unfollow of a comment that does not exist: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}
}

func TestFollowerWritesRequireALiteralSubjectToken(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	ask := f.ask(t, answersSession, "Which database backs the queue?")
	comment := f.comment(t, map[string]any{"body": "Which pool size?"}, "alice")
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/v1/asks/" + ask + "/followers/", http.StatusNoContent},
		{"/api/v2/asks/" + ask + "/followers/", http.StatusOK},
		{"/api/v1/comments/" + comment + "/followers/", http.StatusNoContent},
	} {
		ok := keyedRequest(t, f.handler, http.MethodPut, tc.path+"run-holds%2Fexample", nil, "alice", "valid-follow")
		if ok.Code != tc.want {
			t.Errorf("PUT %srun-holds%%2Fexample: %d %s, want %d", tc.path, ok.Code, ok.Body.String(), tc.want)
		}
		refused := keyedRequest(t, f.handler, http.MethodPut, tc.path+"TT.victim", nil, "alice", "invalid-follow")
		if refused.Code != http.StatusBadRequest || responseCode(t, refused) != "FOLLOWER_INPUT" {
			t.Errorf("PUT %sTT.victim: %d %s, want 400 FOLLOWER_INPUT", tc.path, refused.Code, refused.Body.String())
		}
	}
	if _, err := f.database.Pool.Exec(t.Context(),
		`insert into ask_followers (ask_id, session_id) values ($1, 'TT.victim')`, ask); err != nil {
		t.Fatal(err)
	}
	removed := keyedRequest(t, f.handler, http.MethodDelete, "/api/v2/asks/"+ask+"/followers/TT.victim", nil, "alice", "remove-legacy-follow")
	if removed.Code != http.StatusNoContent {
		t.Errorf("DELETE of the stored follower: %d %s, want 204", removed.Code, removed.Body.String())
	}
	if n := countRows(t, f.database, `select count(*) from ask_followers where ask_id = $1 and session_id = 'TT.victim'`, ask); n != 0 {
		t.Errorf("DELETE left %d invalid followers, want none", n)
	}
	f.answer(t, ask, nil, "PostgreSQL.", nil)
	f.publishOutbox(t)
	if got := f.destinations(t, "ask.answered", ask); !slices.Contains(got, "notifications.agent.run-holds/example") {
		t.Errorf("answer destinations %v lack the slash-ID follower's subject", got)
	}
}

func (f *answersFixture) threadFollowersOf(t *testing.T, version, commentID string) []commentThreadFollower {
	t.Helper()
	response := dispatchRequestBearer(t, f.handler, version+"/comments/"+commentID+"/followers")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"followers":[`) {
		t.Fatalf("GET %s/comments/%s/followers under the shared token: status=%d body=%s, want 200 and a list of followers",
			version, commentID, response.Code, response.Body.String())
	}
	return decodeBody[commentThreadFollowers](t, response).Followers
}

func TestTheThreadFollowersReadListsEachSessionTheThreadReachesToTheSharedToken(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	const editor = "session-editor"
	f.credit(t, claimActorBody(editor, "The editor"))
	root := f.comment(t, map[string]any{
		"body": "Is this the spec we ship?", "anchor": map[string]any{"artifact": "spec", "quote": "The issue's spec."},
	}, "alice")
	replied := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "It is.", "reply_to": root, "actor": claimActorBody(answersSession, "The writer"),
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("%s replies in the thread: status=%d body=%s", answersSession, replied.Code, replied.Body.String())
	}
	reply := decodeBody[struct {
		ID string `json:"id"`
	}](t, replied).ID
	followed := sessionRequest(t, f.handler, http.MethodPut, "/api/v1/comments/"+root+"/followers/"+answersOther, map[string]any{
		"actor": claimActorBody(answersOther, "The follower"),
	})
	if followed.Code != http.StatusNoContent {
		t.Fatalf("%s follows the thread: status=%d body=%s", answersOther, followed.Code, followed.Body.String())
	}

	want := []commentThreadFollower{
		{SessionID: answersSession, Title: "The writer", How: threadreach.HowWriter},
		{SessionID: editor, Title: "The editor", How: threadreach.HowDocument},
		{SessionID: answersOther, Title: "The follower", How: threadreach.HowExplicit},
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		for _, comment := range []string{root, reply} {
			if got := f.threadFollowersOf(t, version, comment); !slices.Equal(got, want) {
				t.Fatalf("%s/comments/%s/followers lists %+v, want %+v", version, comment, got, want)
			}
		}
	}
	for index, leaving := range want {
		f.followThread(t, http.MethodDelete, root, leaving.SessionID)
		for _, version := range versions {
			if got, rest := f.threadFollowersOf(t, version, reply), want[index+1:]; !slices.Equal(got, rest) {
				t.Fatalf("after %s left, %s/comments/%s/followers lists %+v, want %+v", leaving.SessionID, version, reply, got, rest)
			}
		}
	}
}

func TestTheThreadFollowersReadRefusesAnAsksThreadAMissingCommentAndAProjectTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.comment(t, map[string]any{"body": "Friday.", "reply_to": root}, answersSession)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	askReply := f.comment(t, map[string]any{"body": "Which pool size?", "ask_id": askID}, "alice")
	const missing = "00000000-0000-4000-8000-000000000001"
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		inAsk := dispatchRequestBearer(t, f.handler, version+"/comments/"+askReply+"/followers")
		if inAsk.Code != http.StatusConflict || responseCode(t, inAsk) != "ASK_THREAD" ||
			!strings.Contains(inAsk.Body.String(), "/api/v1/asks/"+askID+"/followers") {
			t.Fatalf("%s: the followers of an ask thread's comment: status=%d body=%s, want 409 ASK_THREAD naming the ask's followers route",
				version, inAsk.Code, inAsk.Body.String())
		}
		absent := dispatchRequestBearer(t, f.handler, version+"/comments/"+missing+"/followers")
		if absent.Code != http.StatusNotFound || responseCode(t, absent) != "COMMENT_NOT_FOUND" {
			t.Fatalf("%s: the followers of a comment that does not exist: status=%d body=%s, want 404 COMMENT_NOT_FOUND",
				version, absent.Code, absent.Body.String())
		}
	}

	if _, err := f.database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)
	`, f.issue); err != nil {
		t.Fatalf("make the issue's project private: %v", err)
	}
	for _, version := range versions {
		absent := dispatchRequestBearer(t, f.handler, version+"/comments/"+missing+"/followers")
		for _, comment := range []string{root, askReply} {
			hidden := dispatchRequestBearer(t, f.handler, version+"/comments/"+comment+"/followers")
			if want := strings.ReplaceAll(absent.Body.String(), missing, comment); hidden.Code != http.StatusNotFound ||
				hidden.Code != absent.Code || hidden.Body.String() != want {
				t.Fatalf("%s: the followers of comment %s, of a project the shared token cannot read: status=%d body=%s, want what a comment that does not exist answers: status=%d body=%s",
					version, comment, hidden.Code, hidden.Body.String(), absent.Code, want)
			}
		}
		owner := dispatchRequest(t, f.handler, http.MethodGet, version+"/comments/"+root+"/followers", nil, "alice")
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), `"session_id":"`+answersSession+`"`) {
			t.Fatalf("%s: the project's owner reads the followers: status=%d body=%s, want 200 listing %s",
				version, owner.Code, owner.Body.String(), answersSession)
		}
	}
}

const specSession = "session-spec"

func (f *answersFixture) requireThreadFollowers(t *testing.T, commentID, when string, want []commentThreadFollower) {
	t.Helper()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		if got := f.threadFollowersOf(t, version, commentID); !slices.Equal(got, want) {
			t.Fatalf("%s, %s/comments/%s/followers lists %+v, want %+v", when, version, commentID, got, want)
		}
	}
}

func TestTheThreadFollowersReadListsASessionOnlyTheIssuesSpecCreditsUntilItLeaves(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.credit(t, claimActorBody(specSession, "The spec writer"))
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	reply := f.comment(t, map[string]any{"body": "Friday?", "reply_to": root}, "bob")

	listed := []commentThreadFollower{{SessionID: specSession, Title: "The spec writer", How: threadreach.HowSpec}}
	for _, comment := range []string{root, reply} {
		f.requireThreadFollowers(t, comment, "on an issue nobody routes or claims", listed)
	}
	f.followThread(t, http.MethodDelete, root, specSession)
	f.requireThreadFollowers(t, reply, "after "+specSession+" left the thread", []commentThreadFollower{})
}

func TestTheThreadFollowersReadListsNoSpecSessionOnceASessionClaimsTheIssue(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.credit(t, claimActorBody(specSession, "The spec writer"))
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.requireThreadFollowers(t, root, "before the claim", []commentThreadFollower{
		{SessionID: specSession, Title: "The spec writer", How: threadreach.HowSpec},
	})

	claimed := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/claim", map[string]any{
		"actor": claimActorBody(answersOther, "The claimant"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim %s as %s: status=%d body=%s", f.issue, answersOther, claimed.Code, claimed.Body.String())
	}
	var routed bool
	if err := f.database.Pool.QueryRow(context.Background(), `
		select coalesce(route, '') <> '' from issues where key = $1
	`, f.issue).Scan(&routed); err != nil || routed {
		t.Fatalf("after the claim, %s has a route (%v, %v): want none, so the claim alone decides", f.issue, routed, err)
	}
	f.requireThreadFollowers(t, root, "once "+answersOther+" claims the issue", []commentThreadFollower{})
}

func TestTheThreadFollowersReadListsNoSpecSessionOnARoutedIssue(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.credit(t, claimActorBody(specSession, "The spec writer"))
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.requireThreadFollowers(t, root, "before the route", []commentThreadFollower{
		{SessionID: specSession, Title: "The spec writer", How: threadreach.HowSpec},
	})

	f.route(t, "role:reviewer")
	f.requireThreadFollowers(t, root, "once the issue is routed to role:reviewer", []commentThreadFollower{})
}

func TestTheThreadFollowersReadListsAWriterTheSpecAlsoCreditsOnceAsAWriter(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.credit(t, claimActorBody(answersSession, "The writer"))
	f.credit(t, claimActorBody(specSession, "The spec writer"))
	root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	replied := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "Friday.", "reply_to": root, "actor": claimActorBody(answersSession, "The writer"),
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("%s replies in the thread: status=%d body=%s", answersSession, replied.Code, replied.Body.String())
	}

	f.requireThreadFollowers(t, root, "with a writer the spec credits too", []commentThreadFollower{
		{SessionID: answersSession, Title: "The writer", How: threadreach.HowWriter},
		{SessionID: specSession, Title: "The spec writer", How: threadreach.HowSpec},
	})
}
