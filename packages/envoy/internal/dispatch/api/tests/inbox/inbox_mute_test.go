//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInboxMuteHeldRefusesCreationAndLeavesExistingMuteRestorable(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	if got := testserver.DismissRows(t, handler, database, "alice", "reply:"+seed.Other); got != 1 {
		t.Fatalf("ordinary Dismiss changed %d rows, want 1", got)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update user_threads set muted = true where login = 'alice' and thread_id = $1
	`, seed.Other); err != nil {
		t.Fatalf("seed a mute written by an enabled process: %v", err)
	}
	if done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, seed.Other); !done.Muted {
		t.Fatalf("Done must still show the existing mute: %+v", done)
	}

	if inbox := readUnifiedInboxAs(t, handler, "alice", ""); inbox.MuteHeld == nil || !*inbox.MuteHeld {
		t.Fatalf("the unified Inbox answers mute_held %v while creation is held, want true", inbox.MuteHeld)
	}

	before := muteMarkSnapshot(t, database, "alice", seed.First)
	events := apitest.CountEvents(t, database, "user_thread_state.updated")
	body := testserver.DismissBody(t, database, "alice", []string{"reply:" + seed.First})
	assertHeld := func(response *httptest.ResponseRecorder) {
		t.Helper()
		failure := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if response.Code != http.StatusServiceUnavailable || failure.Code != "INBOX_MUTE_HELD" {
			t.Errorf("mute while creation is held: %d %s, want 503 INBOX_MUTE_HELD", response.Code, response.Body.String())
		}
	}
	assertHeld(apitest.DispatchRequest(t, handler, http.MethodPost, apitest.MuteRoute, body, "alice"))
	if got := muteMarkSnapshot(t, database, "alice", seed.First); got != before {
		t.Errorf("the held request changed the mark from %+v to %+v", before, got)
	}

	held := apitest.HoldGateRow(t, database, "the request-key table", `lock table request_keys in share mode`)
	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.MuteRoute, body, "alice")
	request.Header.Set("Idempotency-Key", "held-inbox-mute")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	response := testwait.Until(t, "held Mute to answer without claiming its request key", func() (*httptest.ResponseRecorder, bool) {
		select {
		case response := <-answered:
			return response, true
		default:
		}
		waiters, err := storetest.LockWaiters(t.Context(), held.Tx)
		if err != nil {
			t.Fatal(err)
		}
		if waiters > 0 {
			held.Release()
			t.Errorf("the held request waited to write a request key")
			return apitest.AwaitResponse(t, answered), true
		}
		return nil, false
	})
	held.Release()
	assertHeld(response)
	if got := muteMarkSnapshot(t, database, "alice", seed.First); got != before {
		t.Errorf("the held keyed request changed the mark from %+v to %+v", before, got)
	}
	if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != events {
		t.Errorf("held requests appended %d thread-state events", got-events)
	}

	reply := apitest.CreateThreadComment(t, handler, seed.OtherIssue, map[string]any{
		"body": "A reply while new mutes are held.", "reply_to": seed.Other,
	}, "bob")
	if done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, seed.Other); !done.Muted ||
		done.Unread || done.UnreadCount != 0 || done.Reply.ID != reply.ID {
		t.Errorf("the existing mute must keep the later reply read and in Done: %+v", done)
	}

	if got := apitest.RestoreRows(t, handler, "alice", "reply:"+seed.Other); got != 1 {
		t.Fatalf("restore of the existing mute changed %d rows, want 1", got)
	}
	restored := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, seed.Other)
	if restored.Muted || restored.DismissedAt != nil {
		t.Fatalf("Move to Inbox did not clear the existing mute: %+v", restored)
	}
}

func TestInboxMuteHeldReplaysAnEnabledWriteWithoutClaimingANewKey(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	enabled, database := seed.Handler, seed.Database
	held, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	const savedKey = "enabled-mute-before-hold"
	const freshKey = "first-mute-during-hold"

	send := func(handler http.Handler, login, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, handler, http.MethodPost, apitest.MuteRoute, body, login, key)
	}
	savedBody := testserver.DismissBody(t, database, "alice", []string{"reply:" + seed.First})
	committed := send(enabled, "alice", savedKey, savedBody)
	if committed.Code != http.StatusOK || apitest.DismissedBy(t, committed) != 1 || apitest.Replayed(committed) {
		t.Fatalf("enabled Mute did not commit a new success: %d %s", committed.Code, committed.Body.String())
	}
	original := muteMarkSnapshot(t, database, "alice", seed.First)
	if !original.muted || original.dismissed == "" {
		t.Fatalf("enabled Mute did not write the mark: %+v", original)
	}
	before := muteMarkSnapshot(t, database, "alice", seed.Second)
	events := apitest.CountEvents(t, database, "user_thread_state.updated")
	keys := apitest.CountRequestKeys(t, database)
	secondBody := testserver.DismissBody(t, database, "alice", []string{"reply:" + seed.Second})

	kept := send(held, "alice", savedKey, savedBody)
	if kept.Code != http.StatusOK || !apitest.Replayed(kept) || apitest.DismissedBy(t, kept) != 1 {
		t.Errorf("held server did not replay the enabled success: %d %s", kept.Code, kept.Body.String())
	}
	reused := send(held, "alice", savedKey, secondBody)
	if code, _ := testserver.RefusalOf(t, reused); reused.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Errorf("held server did not refuse the changed body on the committed key: %d %s", reused.Code, reused.Body.String())
	}
	for _, request := range []struct {
		login, key string
		body       any
	}{{"bob", savedKey, savedBody}, {"alice", freshKey, secondBody}} {
		response := send(held, request.login, request.key, request.body)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "INBOX_MUTE_HELD" || apitest.Replayed(response) {
			t.Errorf("held server must refuse %s's fresh key %q: %d %s", request.login, request.key, response.Code, response.Body.String())
		}
	}
	if got := apitest.CountRequestKeys(t, database); got != keys {
		t.Errorf("requests served during the hold changed the stored key count from %d to %d", keys, got)
	}
	if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != events {
		t.Errorf("requests served during the hold appended %d thread-state events", got-events)
	}
	if got := muteMarkSnapshot(t, database, "alice", seed.First); got != original {
		t.Errorf("the replay changed the committed mark from %+v to %+v", original, got)
	}
	if got := muteMarkSnapshot(t, database, "alice", seed.Second); got != before {
		t.Errorf("a refused request changed the second mark from %+v to %+v", before, got)
	}
	after := send(enabled, "alice", freshKey, secondBody)
	if after.Code != http.StatusOK || apitest.DismissedBy(t, after) != 1 || apitest.Replayed(after) {
		t.Fatalf("the enabled server could not run the key first sent during the hold: %d %s", after.Code, after.Body.String())
	}
	if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != events+1 {
		t.Fatalf("the enabled retry appended %d thread-state events, want 1", got-events)
	}
}

func TestMuteKeepsEachKindOfThreadOutWhileSomebodyElseWrites(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	handler, database := seed.Handler, seed.Database
	issue := seed.FirstIssue
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Which region?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "The first region."}, "bob")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", answered.Code, answered.Body.String())
	}
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Is the deploy window open?"}, "alice").ID
	apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Until six.", "in_reply_to": message}, "bob")
	apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "I can help.", "reply_to": seed.First}, "bob")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Thanks.", "reply_to": seed.First})
	if !slices.Contains(apitest.UnreadThreads(t, handler, "bob"), seed.First) {
		t.Fatal("the other participant must start with the same comment thread unread")
	}
	if got := testserver.DismissRows(t, handler, database, "bob", "reply:"+seed.First); got != 1 {
		t.Fatalf("Bob's ordinary Dismiss changed %d threads, want 1", got)
	}

	threads := []string{seed.First, ask, message, seed.Agent}
	rows := []string{"reply:" + seed.First, "reply:" + ask, "reply:" + message, "agent:" + seed.Agent}
	unread := apitest.UnreadThreads(t, handler, "alice")
	for _, id := range threads {
		if !slices.Contains(unread, id) {
			t.Fatalf("unread threads = %v before mute, want %s", unread, id)
		}
	}
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread
	agentBefore := testserver.UnreadReplies(t, handler, "alice", "s1")
	if before < len(threads) || agentBefore.UnreadReplies != 1 || testserver.UnreadRepliesShownInWindow(t, handler, "s1", agentBefore) != 1 {
		t.Fatalf("seeded Inbox has %d unread and must include the direct Agent reply", before)
	}
	body := testserver.DismissBody(t, database, "alice", rows)
	apitest.RequireMuteCount(t, handler, "alice", body, 4)
	apitest.RequireMuteCount(t, handler, "alice", body, 0)

	for round := 1; round <= 3; round++ {
		text := fmt.Sprintf("Update %d.", round)
		reply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text, "reply_to": seed.First})
		if !slices.Contains(apitest.UnreadThreads(t, handler, "bob"), seed.First) {
			t.Fatalf("round %d: the same reply did not bring Bob's ordinarily dismissed thread back unread", round)
		}
		askReply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text, "ask_id": ask})
		issueReply := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": text, "in_reply_to": message}, "bob")
		answer := apitest.ReplyTo(t, handler, seed.Agent, text)
		if answer.Code != http.StatusCreated {
			t.Fatalf("agent reply: %d %s", answer.Code, answer.Body.String())
		}
		want := map[string]string{
			seed.First: reply.ID, ask: askReply.ID, message: issueReply.ID, seed.Agent: apitest.DecodeBody[model.Message](t, answer).ID,
		}
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			dismissed := apitest.ThreadRowsOf(t, handler, route, api.MyRepliesStateDismissedForTest)
			for _, id := range threads {
				index := slices.IndexFunc(dismissed, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == id })
				if index < 0 {
					t.Fatalf("%s round %d: no Dismissed row for %s", route, round, id)
				}
				row := dismissed[index]
				if !row.Muted || row.DismissedAt == nil || row.Unread || row.UnreadCount != 0 || row.Reply.ID != want[id] {
					t.Fatalf("%s round %d: %+v, want muted and read at reply %s", route, round, row, want[id])
				}
			}
			for _, state := range []string{api.MyRepliesStateInboxForTest, api.MyRepliesStateUnreadForTest} {
				for _, row := range apitest.ThreadRowsOf(t, handler, route, state) {
					if slices.Contains(threads, row.ThreadID) {
						t.Fatalf("%s round %d: %s contains muted thread %s", route, round, state, row.ThreadID)
					}
				}
			}
		}
		inbox := readUnifiedInboxAs(t, handler, "alice", "")
		if inbox.MuteHeld == nil || *inbox.MuteHeld {
			t.Fatalf("the unified Inbox answers mute_held %v while mutes are allowed, want false", inbox.MuteHeld)
		}
		for _, row := range inbox.Items {
			if row.Thread != nil && slices.Contains(threads, row.Thread.ThreadID) {
				t.Fatalf("the unified Inbox shows muted thread %s", row.Thread.ThreadID)
			}
		}
		for _, count := range []int{inbox.Counts.ThreadsUnread, readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread} {
			if count != before-4 {
				t.Fatalf("round %d: unified Inbox counts %d unread, want %d", round, count, before-4)
			}
		}
		if state := testserver.UnreadReplies(t, handler, "alice", "s1"); state.UnreadReplies != 0 || testserver.UnreadRepliesShownInWindow(t, handler, "s1", state) != 0 {
			t.Fatalf("round %d: the Agents badge or conversation counts a muted reply: %+v", round, state)
		}
	}
}

func TestMoveToInboxEndsMuteThroughEitherMarksAPI(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	handler, database := seed.Handler, seed.Database
	reply, agent := "reply:"+seed.First, "agent:"+seed.Agent
	if got := testserver.DismissRows(t, handler, database, "alice", reply, agent); got != 2 {
		t.Fatalf("ordinary Dismiss changed %d rows, want 2", got)
	}
	replyMark := apitest.ThreadDismissal(t, database, "alice", seed.First)
	agentMark := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent)
	apitest.RequireMuteCount(t, handler, "alice", testserver.DismissBody(t, database, "alice", []string{reply, agent}), 2)
	apitest.RequireMuteCount(t, handler, "bob", testserver.DismissBody(t, database, "alice", []string{reply, agent}), 0)
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "My own Reply.", "reply_to": seed.First}, "alice")
	apitest.OwnDismissAgentReplyAt(t, handler, "/api/v1/agents/s1/messages", seed.Agent, "My own follow-up.", "")
	for _, target := range []struct {
		path string
		at   *time.Time
	}{
		{"thread/" + seed.First, replyMark}, {"message/" + seed.Agent, agentMark},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/"+target.path, nil, "alice")
		mark := apitest.DecodeBody[core.MarkV2](t, response)
		if response.Code != http.StatusOK || !mark.Muted || mark.DismissedAt == nil || target.at == nil || *mark.DismissedAt != apiform.Timestamp(*target.at) {
			t.Fatalf("mark %s: %d %s, want mute at original dismissal %v", target.path, response.Code, response.Body.String(), target.at)
		}
	}

	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/thread/"+seed.First,
		map[string]any{"dismissed": false}, "alice")
	if response.Code != http.StatusOK || apitest.DecodeBody[core.MarkV2](t, response).Muted {
		t.Fatalf("v2 restore: %d %s", response.Code, response.Body.String())
	}
	if got := apitest.RestoreRows(t, handler, "alice", agent); got != 1 {
		t.Fatalf("legacy restore changed %d rows, want 1", got)
	}
	if got := testserver.DismissRows(t, handler, database, "alice", reply, agent); got != 2 {
		t.Fatalf("ordinary Dismiss after restore changed %d rows, want 2", got)
	}
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "A new Reply.", "reply_to": seed.First}, "bob")
	if answer := apitest.ReplyTo(t, handler, seed.Agent, "A new direct reply."); answer.Code != http.StatusCreated {
		t.Fatalf("agent reply: %d %s", answer.Code, answer.Body.String())
	}
	unread := apitest.UnreadThreads(t, handler, "alice")
	if !slices.Contains(unread, seed.First) || !slices.Contains(unread, seed.Agent) {
		t.Fatalf("unread after restore, Dismiss and new replies = %v, want %s and %s", unread, seed.First, seed.Agent)
	}
}

func TestMuteRefusesFiltersRestoreMissingOrStaleDrawAndSessionScope(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	handler, database := seed.Handler, seed.Database
	row := "reply:" + seed.First
	readBefore, unreadBefore := apitest.ThreadMark(t, database, "alice", seed.First)
	eventsBefore := apitest.CountEvents(t, database, "user_thread_state.updated")
	for _, field := range []string{"restore", "dismiss_through", "project", "type", "filter", "set", "items"} {
		body := testserver.DismissBody(t, database, "alice", []string{row})
		switch field {
		case "filter":
			body[field] = map[string]any{"project": []string{"OTHER"}}
		case "set":
			body[field] = map[string]any{"dismissed": false}
		case "items":
			body[field] = []map[string]any{{"kind": "thread", "id": seed.First, "dismissed": false}}
		default:
			body[field] = true
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.MuteRoute, body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_QUERY") {
			t.Errorf("mute with %s: %d %s, want 400 INVALID_QUERY", field, response.Code, response.Body.String())
		}
		if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
			t.Fatalf("mute with %s wrote a dismissal at %s", field, at)
		}
		if read, unread := apitest.ThreadMark(t, database, "alice", seed.First); !read.Equal(readBefore) || unread != unreadBefore {
			t.Fatalf("mute with %s changed the read mark to %s (unread=%t)", field, read, unread)
		}
		if events := apitest.CountEvents(t, database, "user_thread_state.updated"); events != eventsBefore {
			t.Fatalf("mute with %s appended %d thread state events", field, events-eventsBefore)
		}
	}
	for _, body := range []map[string]any{{}, {"threads": []string{row}}, {"threads": []string{row}, "seen_replies": map[string]any{}}} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.MuteRoute, body, "alice"); response.Code != http.StatusBadRequest {
			t.Errorf("muting with %v: %d %s, want 400", body, response.Code, response.Body.String())
		}
	}
	body := testserver.DismissBody(t, database, "alice", []string{row, "agent:" + seed.Agent})
	if response := apitest.SessionRequest(t, handler, http.MethodPost, apitest.MuteRoute, body); response.Code != http.StatusForbidden {
		t.Fatalf("muting as a session: %d %s, want 403", response.Code, response.Body.String())
	}
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "A reply the page missed.", "reply_to": seed.First}, "bob")
	if answer := apitest.ReplyTo(t, handler, seed.Agent, "A direct reply the page missed."); answer.Code != http.StatusCreated {
		t.Fatalf("agent reply: %d %s", answer.Code, answer.Body.String())
	}
	apitest.RequireMuteCount(t, handler, "alice", body, 0)
	if got := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); len(got) != 0 {
		t.Fatalf("refused and stale requests changed dismissed threads: %v", got)
	}
}

func TestNamedMuteOmitsAThreadAfterItsProjectMembershipIsRevoked(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	makeInboxFixtureProjectPrivate(t, database, deps)
	const formerMember = "bob@example.com"
	testserver.SeedMember(t, database, deps, formerMember, "full", countsPrivateProject)
	makeThread := func(project string) string {
		issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "A release checklist"}, formerMember))
		root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Is it ready?"}, formerMember)
		apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Yes.", "reply_to": root.ID}, "alice")
		return root.ID
	}
	visible, hidden := makeThread(countsPublicProject), makeThread(countsPrivateProject)
	if ids := apitest.UnreadThreads(t, handler, formerMember); !slices.Contains(ids, visible) || !slices.Contains(ids, hidden) {
		t.Fatalf("the member's Inbox before revocation has %v, want both seeded threads", ids)
	}
	body := testserver.DismissBody(t, database, formerMember, []string{"reply:" + visible, "reply:" + hidden})
	apitest.AccessWrite(t, database, "remove Bob from the private project's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson,
			formerMember, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	apitest.RequireMuteCount(t, handler, formerMember, body, 1)
	if dismiss := apitest.ThreadDismissal(t, database, formerMember, hidden); dismiss != nil {
		t.Fatalf("mute changed the inaccessible thread's dismissal to %s", dismiss)
	}
	if dismiss := apitest.ThreadDismissal(t, database, formerMember, visible); dismiss == nil {
		t.Fatal("mute did not change the visible control thread")
	}
}

func TestNamedMuteRefusesProjectQueryWithoutWriting(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	before := muteMarkSnapshot(t, seed.Database, "alice", seed.First)
	events := apitest.CountEvents(t, seed.Database, "user_thread_state.updated")
	body := testserver.DismissBody(t, seed.Database, "alice", []string{"reply:" + seed.First})
	refused := apitest.DispatchRequest(t, seed.Handler, http.MethodPost, apitest.MuteRoute+"?project=OTHER", body, "alice")
	failure := apitest.DecodeBody[struct {
		Code string `json:"code"`
		Key  string `json:"key"`
	}](t, refused)
	if refused.Code != http.StatusBadRequest || failure.Code != "QUERY_KEY_UNKNOWN" || failure.Key != "project" {
		t.Errorf("named mute with project query: %d %s, want refusal of project", refused.Code, refused.Body.String())
	}
	if got := muteMarkSnapshot(t, seed.Database, "alice", seed.First); got != before {
		t.Errorf("the refused query changed the mark from %+v to %+v", before, got)
	}
	if got := apitest.CountEvents(t, seed.Database, "user_thread_state.updated"); got != events {
		t.Errorf("the refused query appended %d thread-state events", got-events)
	}
	body["future_display_hint"] = true
	apitest.RequireMuteCount(t, seed.Handler, "alice", body, 1)
}

func TestNamedMuteRechecksProjectGrantAfterWaitingForItsLock(t *testing.T) {
	t.Parallel()
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoke=%t", revoke), func(t *testing.T) {
			t.Parallel()
			const member = "mute-member@example.com"
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{InboxStatementBound: apitest.PastTheRun, InboxMuteEnabled: true})
			database := rig.Database
			rig.MakePrivate(t)
			testserver.SeedMember(t, database, rig.Deps, member, "full", apitest.PrivateTestProject)
			issue := rig.Issue(t, apitest.PrivateTestProject, "A release checklist", nil)
			thread := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "Is it ready?"}, member)
			apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "Yes.", "reply_to": thread.ID}, apitest.BrokerTestPerson)

			const token = "person credential listing the project"
			credential := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
			credential.Person, credential.Projects = member, []string{apitest.PrivateTestProject}
			rig.Broker.Says(token, credential)
			page := rig.Send(t, token, http.MethodGet, "/api/v2/me/threads?kind=reply&state=unread", nil)
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), thread.ID) {
				t.Fatalf("the person's credential must draw the private Reply row: %d %s", page.Code, page.Body.String())
			}
			body := testserver.DismissBody(t, database, member, []string{"reply:" + thread.ID})
			before := muteMarkSnapshot(t, database, member, thread.ID)
			if !before.unread || before.dismissed != "" || before.muted {
				t.Fatalf("seeded Reply mark must be unread and in the Inbox: %+v", before)
			}
			events := apitest.CountEvents(t, database, "user_thread_state.updated")
			held := apitest.BeginGateHold(t, database, "the private project's access lock")
			if err := store.LockOwner(t.Context(), held.Tx, store.ProjectOwner(apitest.PrivateTestProject)); err != nil {
				t.Fatal(err)
			}
			request := rig.Caller.Presenting(t, http.MethodPost, apitest.MuteRoute, token, body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Serve(request) }()
			storetest.WaitForStatementBehind(t, database, held.Tx, store.OwnerLockStatement)
			want := 1
			if revoke {
				_, _, err := access.RemovePrincipal(t.Context(), held.Tx, rig.Deps.Events, apitest.PrivateTestProject,
					access.PrincipalPerson, member, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
				if err != nil {
					t.Fatalf("revoke project access while Mute is waiting: %v", err)
				}
				want = 0
			}
			held.Commit(t)
			response := apitest.AwaitResponse(t, answered)
			if response.Code != http.StatusOK || apitest.DismissedBy(t, response) != want {
				t.Errorf("mute after the project locker committed: %d %s, want %d changes", response.Code, response.Body.String(), want)
			}
			after := muteMarkSnapshot(t, database, member, thread.ID)
			switch {
			case revoke && after != before:
				t.Errorf("the revoked request changed the mark from %+v to %+v", before, after)
			case !revoke && (after.unread || after.dismissed == "" || !after.muted):
				t.Errorf("the grant-preserved control did not mute and read the row: %+v", after)
			}
			if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != events+want {
				t.Errorf("mute appended %d thread-state events, want %d", got-events, want)
			}
		})
	}
}

func TestRestoreChecksAccessAfterTheProjectLockAndBeforeReplayingAMark(t *testing.T) {
	t.Parallel()
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("revokeWhileWaiting=%t", revoke), func(t *testing.T) {
			t.Parallel()
			const member = "reader@example.com"
			enabled, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
			apitest.CreateTestProject(t, enabled, countsPublicProject, countsPrivateProject)
			makeInboxFixtureProjectPrivate(t, database, deps)
			testserver.SeedMember(t, database, deps, member, "full", countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, enabled, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist"}, member))
			root := apitest.CreateThreadComment(t, enabled, issue.Key, map[string]any{"body": "Ready?"}, member)
			apitest.CreateThreadComment(t, enabled, issue.Key, map[string]any{"body": "Yes.", "reply_to": root.ID}, "alice")
			row := []string{"reply:" + root.ID}
			apitest.RequireMuteCount(t, enabled, member, testserver.DismissBody(t, database, member, row), 1)
			before := muteMarkSnapshot(t, database, member, root.ID)
			if !before.muted || before.dismissed == "" {
				t.Fatalf("expected a muted thread before restore: %+v", before)
			}
			held, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, InboxStatementBound: apitest.PastTheRun})
			path := "/api/v2/me/marks/thread/" + root.ID
			unjoined := apitest.CreateThreadComment(t, enabled, issue.Key, map[string]any{"body": "Separate question."}, "alice")
			empty := apitest.DispatchRequest(t, held, http.MethodGet, "/api/v2/me/marks/thread/"+unjoined.ID, nil, member)
			if mark := apitest.DecodeBody[core.MarkV2](t, empty); empty.Code != http.StatusOK || mark.ID != unjoined.ID ||
				mark.Dismissed == nil || *mark.Dismissed || mark.Version != nil || mark.ReadThrough != nil {
				t.Fatalf("a visible thread without a stored mark must return its default: %d %s", empty.Code, empty.Body.String())
			}
			restore := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, held, http.MethodPatch, path, map[string]any{"dismissed": false}, member, "restore-private-thread")
			}
			by := model.Actor{Kind: "user", ID: "alice"}
			remove := func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson, member, by)
				return err
			}
			events := apitest.CountEvents(t, database, "user_thread_state.updated")
			lock := apitest.BeginGateHold(t, database, "the private project's access lock")
			if err := store.LockOwner(t.Context(), lock.Tx, store.ProjectOwner(countsPrivateProject)); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- restore() }()
			storetest.WaitForStatementBehind(t, database, lock.Tx, store.OwnerLockStatement)
			if revoke {
				if err := remove(lock.Tx); err != nil {
					t.Fatal(err)
				}
			}
			lock.Commit(t)
			first := apitest.AwaitResponse(t, answered)
			after := muteMarkSnapshot(t, database, member, root.ID)
			if revoke {
				if after != before || apitest.CountEvents(t, database, "user_thread_state.updated") != events {
					t.Fatalf("revoked restore wrote a mark or event: %+v -> %+v", before, after)
				}
				if first.Code != http.StatusNotFound || apitest.DecodeBody[map[string]any](t, first)["code"] != "THREAD_NOT_FOUND" {
					t.Fatalf("restore reported success after revocation while locked: %d %s", first.Code, first.Body.String())
				}
				return
			}
			if first.Code != http.StatusOK || apitest.Replayed(first) || after.muted || after.dismissed != "" ||
				apitest.CountEvents(t, database, "user_thread_state.updated") != events+1 {
				t.Fatalf("authorized restore failed: %d %s, stored %+v", first.Code, first.Body.String(), after)
			}
			apitest.RequireMuteCount(t, enabled, member, testserver.DismissBody(t, database, member, row), 1)
			remuted := muteMarkSnapshot(t, database, member, root.ID)
			events = apitest.CountEvents(t, database, "user_thread_state.updated")
			keys := apitest.CountRequestKeys(t, database)
			apitest.AccessWrite(t, database, "revoke access after an accepted restore", remove)
			denied := restore()
			if denied.Code != http.StatusNotFound || apitest.Replayed(denied) || apitest.DecodeBody[map[string]any](t, denied)["code"] != "THREAD_NOT_FOUND" {
				t.Errorf("keyed restore disclosed its saved mark after revocation: %d %s", denied.Code, denied.Body.String())
			}
			apitest.AccessWrite(t, database, "restore project access", func(tx pgx.Tx) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson, member, by)
				return err
			})
			repeat := restore()
			if repeat.Code != http.StatusOK || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
				t.Errorf("the restored reader did not receive the original response: %d %s", repeat.Code, repeat.Body.String())
			}
			if got := muteMarkSnapshot(t, database, member, root.ID); !remuted.muted || got != remuted ||
				apitest.CountEvents(t, database, "user_thread_state.updated") != events || apitest.CountRequestKeys(t, database) != keys {
				t.Fatalf("the repeat changed the accepted key, mark or events: %+v -> %+v", remuted, got)
			}
		})
	}
}

func TestNamedMarksRefuseTheWholeBatchWhenAThreadsAccessEndsWhileTheyWait(t *testing.T) {
	t.Parallel()
	const member = "reader@example.com"
	for _, wait := range []struct {
		name, statement string
		hold            func(t *testing.T, tx pgx.Tx)
		revokeInHold    bool
	}{
		{"for the project lock", store.OwnerLockStatement, func(t *testing.T, tx pgx.Tx) {
			if err := store.LockOwner(t.Context(), tx, store.ProjectOwner(countsPrivateProject)); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"for the person's marks lock", `select pg_advisory_xact_lock($1, hashtext($2::text))`, func(t *testing.T, tx pgx.Tx) {
			if err := core.LockPersonMarksForTest(t.Context(), tx, member, core.MarksAloneForTest); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		for _, revoke := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/revoke=%t", wait.name, revoke), func(t *testing.T) {
				t.Parallel()
				handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true, InboxStatementBound: apitest.PastTheRun})
				apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
				makeInboxFixtureProjectPrivate(t, database, deps)
				testserver.SeedMember(t, database, deps, member, "full", countsPrivateProject)
				thread := func(project string) string {
					issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": project, "title": "Release checklist"}, member))
					root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ready?"}, member)
					apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Yes.", "reply_to": root.ID}, "alice")
					return root.ID
				}
				private, public := thread(countsPrivateProject), thread(countsPublicProject)
				rows := []string{"reply:" + private, "reply:" + public}
				apitest.RequireMuteCount(t, handler, member, testserver.DismissBody(t, database, member, rows), 2)
				before := map[string]inboxMuteMarkSnapshot{}
				for _, id := range []string{private, public} {
					before[id] = muteMarkSnapshot(t, database, member, id)
				}
				events := apitest.CountEvents(t, database, "user_thread_state.updated")
				remove := func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson,
						member, model.Actor{Kind: "user", ID: "alice"})
					return err
				}
				held := apitest.BeginGateHold(t, database, "the lock the batch waits for")
				wait.hold(t, held.Tx)
				body := map[string]any{"items": []map[string]any{
					{"kind": "thread", "id": public, "dismissed": false},
					{"kind": "thread", "id": private, "dismissed": false},
				}}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answered <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", body, member)
				}()
				storetest.WaitForStatementBehind(t, database, held.Tx, wait.statement)
				switch {
				case revoke && wait.revokeInHold:
					if err := remove(held.Tx); err != nil {
						t.Fatal(err)
					}
				case revoke:
					apitest.AccessWrite(t, database, "revoke the reader while the batch waits", remove)
				}
				held.Commit(t)
				response := apitest.AwaitResponse(t, answered)
				if !revoke {
					if response.Code != http.StatusOK || apitest.DecodeBody[map[string]any](t, response)["updated"] != float64(2) {
						t.Fatalf("the batch with access kept: %d %s, want 200 with 2 updated", response.Code, response.Body.String())
					}
					for _, id := range []string{private, public} {
						if after := muteMarkSnapshot(t, database, member, id); after.muted || after.dismissed != "" {
							t.Errorf("the batch with access kept did not restore %s: %+v", id, after)
						}
					}
					return
				}
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "THREAD_NOT_FOUND" {
					t.Errorf("the batch after access to one thread ended: %d %s, want 404 THREAD_NOT_FOUND", response.Code, response.Body.String())
				}
				for _, id := range []string{private, public} {
					if after := muteMarkSnapshot(t, database, member, id); after != before[id] {
						t.Errorf("the refused batch changed the mark of %s from %+v to %+v", id, before[id], after)
					}
				}
				if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != events {
					t.Errorf("the refused batch appended %d thread-state events", got-events)
				}
			})
		}
	}
}

func TestRevokedThreadMarkReplayDoesNotRevealADeletedRoot(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	makeInboxFixtureProjectPrivate(t, database, deps)
	for _, login := range []string{apitest.MentionBob, apitest.MentionCarol} {
		testserver.SeedMember(t, database, deps, login, "full", countsPrivateProject)
	}
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Private release"}, "alice"))
	request := func(login, method, path string, input any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, method, path, input, login)
		if response.Code != status {
			t.Fatalf("%s %s as %s: status = %d, want %d; body = %s", method, path, login, response.Code, status, response.Body.String())
		}
		return response
	}
	path := "/api/v2/issues/" + issue.Key
	mentioned := map[string]any{"body": "Release notes for " + apitest.CarolLink}
	comment := apitest.DecodeBody[model.Comment](t, request("alice", http.MethodPost, path+"/comments", mentioned, http.StatusCreated))
	message := apitest.DecodeBody[model.Message](t, request("alice", http.MethodPost, path+"/messages", mentioned, http.StatusCreated))
	ask := apitest.DecodeBody[model.Ask](t, request("alice", http.MethodPost, path+"/asks",
		map[string]any{"question": "Can " + apitest.CarolLink + " check this?", "asked_of": apitest.MentionBob}, http.StatusCreated))
	ids := []string{comment.ID, message.ID, ask.ID}
	rows := []string{"reply:" + comment.ID, "reply:" + message.ID, "reply:" + ask.ID}
	apitest.RequireMuteCount(t, handler, apitest.MentionCarol, testserver.DismissBody(t, database, apitest.MentionCarol, rows), len(rows))
	held, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	restore := func(id string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, held, http.MethodPatch, "/api/v2/me/marks/thread/"+id,
			map[string]any{"dismissed": false}, apitest.MentionCarol, "restore-"+id)
	}
	var savedAsk string
	for _, id := range ids {
		before := muteMarkSnapshot(t, database, apitest.MentionCarol, id)
		first := restore(id)
		mark := apitest.DecodeBody[core.MarkV2](t, first)
		if !before.muted || first.Code != http.StatusOK || apitest.Replayed(first) || mark.ID != id || mark.Muted ||
			mark.Dismissed == nil || *mark.Dismissed || mark.ReadThrough == nil {
			t.Fatalf("expected a new restore for a mentioned reader: %d %s", first.Code, first.Body.String())
		}
		if id == ask.ID {
			savedAsk = first.Body.String()
		}
	}
	snapshot := func() string {
		t.Helper()
		var value string
		err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
			jsonb_agg(k order by k.idempotency_key),
			(select jsonb_agg(t order by t.thread_id) from user_threads t where t.login = $1),
			(select count(*) from events where type = 'user_thread_state.updated')
		)::text from request_keys k where k.login = $1 having count(*) = $2`, apitest.MentionCarol, len(ids)).Scan(&value)
		if err != nil {
			t.Fatalf("read all three keys, thread marks and event count: %v", err)
		}
		return value
	}
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "revoke the mentioned reader", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson, apitest.MentionCarol, by)
		return err
	})
	list := request(apitest.MentionCarol, http.MethodGet, "/api/v2/me/marks?kind=thread", nil, http.StatusOK)
	if marks := apitest.DecodeBody[core.Page[core.MarkV2]](t, list); marks.Total != 0 || len(marks.Items) != 0 {
		t.Fatalf("revoked reader still sees private marks: %+v", marks)
	}
	refused := make(map[string]string, len(ids))
	state := snapshot()
	for _, id := range ids {
		before := restore(id)
		if before.Code != http.StatusNotFound || before.Header().Get(contracts.IdempotencyReplayedHeader) != "" ||
			apitest.DecodeBody[map[string]any](t, before)["code"] != "THREAD_NOT_FOUND" {
			t.Fatalf("replay before delete: %d %s", before.Code, before.Body.String())
		}
		refused[id] = before.Body.String()
	}
	if snapshot() != state {
		t.Fatal("revoked replay changed a key, mark or event before deletion")
	}
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
	apitest.DeleteIssueMessage(t, handler, message.ID, "alice")
	state = snapshot()
	for _, id := range ids {
		after := restore(id)
		if after.Code != http.StatusNotFound || after.Header().Get(contracts.IdempotencyReplayedHeader) != "" ||
			after.Body.String() != refused[id] {
			t.Errorf("a revoked repeat revealed deletion of %s: %d replayed=%t %s", id, after.Code, apitest.Replayed(after), after.Body.String())
		}
	}
	if snapshot() != state {
		t.Fatal("revoked replay changed a key, mark or event after deletion")
	}
	apitest.AccessWrite(t, database, "restore access to the project", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson, apitest.MentionCarol, by)
		return err
	})
	state = snapshot()
	for _, id := range []string{comment.ID, message.ID} {
		again := restore(id)
		if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusOK || !apitest.Replayed(again) || code != contracts.IdempotencyAnswerNotKept {
			t.Errorf("authorized repeat must withhold the deleted root: %d %s", again.Code, again.Body.String())
		}
	}
	if again := restore(ask.ID); again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != savedAsk {
		t.Errorf("the visible ask must replay its original mark: %d %s", again.Code, again.Body.String())
	}
	if snapshot() != state {
		t.Fatal("authorized replay changed a key, mark or event")
	}
}

type inboxMuteMarkSnapshot struct {
	readThrough, dismissed string
	version                int64
	unread, muted          bool
}

func muteMarkSnapshot(t *testing.T, database *store.Store, login, thread string) inboxMuteMarkSnapshot {
	t.Helper()
	var mark inboxMuteMarkSnapshot
	if err := database.Pool.QueryRow(t.Context(), `
		select read_through::text, coalesce(dismissed_at::text, ''), version, unread, muted
		from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&mark.readThrough, &mark.dismissed, &mark.version, &mark.unread, &mark.muted); err != nil {
		t.Fatalf("read the %s mark for %s: %v", thread, login, err)
	}
	return mark
}

func TestMuteNeedsAVisibleReplyOrPriorDismissal(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Prepare a release", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "No replies yet."}, "alice")
	row := "reply:" + root.ID
	for _, state := range []string{api.MyRepliesStateInboxForTest, api.MyRepliesStateDismissedForTest} {
		if ids := apitest.ThreadsInState(t, handler, "alice", state); slices.Contains(ids, root.ID) {
			t.Fatalf("unreplied and undismissed %s is already in %s: %v", root.ID, state, ids)
		}
	}
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": 0}},
	}, 0)
	markURL := "/api/v2/me/marks/thread/" + root.ID
	current := apitest.DispatchRequest(t, handler, http.MethodGet, markURL, nil, "alice")
	if mark := apitest.DecodeBody[core.MarkV2](t, current); current.Code != http.StatusOK || mark.DismissedAt != nil || mark.Muted {
		t.Fatalf("mark after refused mute: %d %s", current.Code, current.Body.String())
	}
	dismissed := apitest.DispatchRequest(t, handler, http.MethodPatch, markURL, map[string]any{"version": 0, "dismissed": true}, "alice")
	if mark := apitest.DecodeBody[core.MarkV2](t, dismissed); dismissed.Code != http.StatusOK || mark.DismissedAt == nil || mark.Muted {
		t.Fatalf("ordinary Dismiss of an unreplied thread: %d %s", dismissed.Code, dismissed.Body.String())
	}
	done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root.ID)
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": done.Version}},
	}, 1)
	muted := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root.ID)
	if !muted.Muted || muted.DismissedAt == nil || done.DismissedAt == nil || !muted.DismissedAt.Equal(*done.DismissedAt) {
		t.Fatalf("muting the Done row changed its dismissal: before=%+v after=%+v", done, muted)
	}
}

func TestNamedAgentMarksCheckUnreadRepliesPerRoot(t *testing.T) {
	t.Parallel()
	for _, route := range []struct{ name, method, path, result string }{
		{"mute", http.MethodPost, apitest.MuteRoute, "dismissed"},
		{"legacy dismiss", http.MethodPost, "/api/v1/me/inbox/dismiss", "dismissed"},
		{"v2 batch dismiss", http.MethodPatch, "/api/v2/me/marks", "updated"},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			handler, _, first, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{InboxMuteEnabled: true})
			firstReplyResponse := apitest.ReplyTo(t, handler, first.ID, "The dashboard is ready.")
			if firstReplyResponse.Code != http.StatusCreated {
				t.Fatalf("agent reply: %d %s", firstReplyResponse.Code, firstReplyResponse.Body.String())
			}
			firstReply := apitest.DecodeBody[model.Message](t, firstReplyResponse)
			other, otherReply := apitest.AgentThread(t, handler, "btw", "When is the review?", "This afternoon.")
			roots, newest := []string{first.ID, other.ID}, []string{firstReply.ID, otherReply.ID}
			for i, root := range roots {
				row := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root)
				if row.Reply.ID != newest[i] || !slices.Equal(row.UnreadReplyIDs, []string{newest[i]}) {
					t.Fatalf("the Agent row must show its own unread reply: %+v", row)
				}
			}
			mark := func(unread []string, want int) {
				t.Helper()
				keys := []string{"agent:" + roots[0], "agent:" + roots[1]}
				seen, items := map[string]any{}, []map[string]any{}
				for i, root := range roots {
					seen[keys[i]] = map[string]any{"newest_reply": newest[i], "unread_replies": []string{unread[i]}}
					items = append(items, map[string]any{
						"kind": "message", "id": root, "dismissed": true,
						"newest_reply": newest[i], "unread_replies": []string{unread[i]},
					})
				}
				body := map[string]any{"threads": keys, "seen_replies": seen}
				if route.method == http.MethodPatch {
					body = map[string]any{"items": items}
				}
				response := apitest.DispatchRequest(t, handler, route.method, route.path, body, "alice")
				if response.Code != http.StatusOK || apitest.DecodeBody[map[string]any](t, response)[route.result] != float64(want) {
					t.Fatalf("Agent marks with unread lists %v: %d %s, want %d changes", unread, response.Code, response.Body.String(), want)
				}
			}
			mark([]string{otherReply.ID, firstReply.ID}, 0)
			for _, root := range roots {
				row := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root)
				if row.Muted || row.DismissedAt != nil || row.UnreadCount != 1 {
					t.Fatalf("swapped draw changed the Inbox row: %+v", row)
				}
			}
			mark(newest, 2)
			for _, root := range roots {
				row := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root)
				if row.Muted != (route.name == "mute") || row.DismissedAt == nil || row.UnreadCount != 0 {
					t.Fatalf("mark with each row's own draw did not dismiss and mark it read: %+v", row)
				}
			}
		})
	}
}

func TestMutedAgentThreadStaysReadWhenItsClearMovesBack(t *testing.T) {
	t.Parallel()
	handler, _, root, reply, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{InboxMuteEnabled: true})
	clearBefore := func(at time.Time) {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{"cleared_before": at}, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("Clear before %s: %d %s", at, answer.Code, answer.Body.String())
		}
	}
	first := apitest.DecodeBody[model.Message](t, reply("The dashboard is ready."))
	clearBefore(first.CreatedAt)
	newest := apitest.DecodeBody[model.Message](t, reply("The graphs load too."))
	drawn := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if drawn.Reply.ID != newest.ID || !slices.Equal(drawn.UnreadReplyIDs, []string{newest.ID}) {
		t.Fatalf("the Clear must leave only the newest reply unread before the mute: %+v", drawn)
	}
	row := "agent:" + root.ID
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{
			row: map[string]any{"newest_reply": newest.ID, "unread_replies": []string{newest.ID}},
		},
	}, 1)
	clearBefore(root.CreatedAt)
	done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root.ID)
	state := testserver.UnreadReplies(t, handler, "alice", "s1")
	if !done.Muted || done.Unread || done.UnreadCount != 0 || len(done.UnreadReplyIDs) != 0 ||
		state.UnreadReplies != 0 || testserver.UnreadRepliesShownInWindow(t, handler, "s1", state) != 0 {
		t.Errorf("a reply the earlier Clear covered is unread again in the muted thread: row=%+v state=%+v", done, state)
	}
}

func requireInboxMuteRow(t *testing.T, handler http.Handler, state, id string) displaymodel.MyReplyRow {
	t.Helper()
	rows := apitest.ThreadRowsOf(t, handler, "/api/v2/me/threads", state)
	for _, row := range rows {
		if row.ThreadID == id {
			return row
		}
	}
	t.Fatalf("thread %s is missing from state=%s", id, state)
	return displaymodel.MyReplyRow{}
}

func TestMuteAndDismissFollowDeepAgentReplies(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{InboxMuteEnabled: true})
	parent := root
	for depth := 1; depth <= 64; depth++ {
		child := apitest.OwnDismissAgentReplyAt(t, handler, "/api/v1/agents/s1/messages", parent.ID,
			fmt.Sprintf("Agent message at depth %d.", depth), "")
		if child.InReplyTo == nil || *child.InReplyTo != parent.ID {
			t.Fatalf("depth %d: the saved parent is %v, want %s", depth, child.InReplyTo, parent.ID)
		}
		parent = child
	}
	testserver.AwaitIntentsSettled(t, database, parent.ID)
	reply := func(text string) model.Message {
		t.Helper()
		response := apitest.ReplyTo(t, handler, parent.ID, text)
		if response.Code != http.StatusCreated {
			t.Fatalf("deep session reply: %d %s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, response)
	}
	shallowResponse := apitest.ReplyTo(t, handler, root.ID, "The first result.")
	if shallowResponse.Code != http.StatusCreated {
		t.Fatalf("root reply: %d %s", shallowResponse.Code, shallowResponse.Body.String())
	}
	shallow := apitest.DecodeBody[model.Message](t, shallowResponse)
	drawn := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if drawn.Reply.ID != shallow.ID || drawn.UnreadCount != 1 || testserver.UnreadReplies(t, handler, "alice", "s1").UnreadReplies != 1 {
		t.Fatalf("the root should show the session's first reply unread: %+v", drawn)
	}
	row := "agent:" + root.ID
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{
			row: map[string]any{"newest_reply": shallow.ID, "unread_replies": []string{shallow.ID}},
		},
	}, 1)
	deep := reply("A result at depth 65.")
	if deep.InReplyTo == nil || *deep.InReplyTo != parent.ID {
		t.Fatalf("the reply at depth 65 did not attach to the depth 64 message %s: %+v", parent.ID, deep)
	}
	done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root.ID)
	if state := testserver.UnreadReplies(t, handler, "alice", "s1"); done.Reply.ID != deep.ID || !done.Muted || done.UnreadCount != 0 ||
		state.UnreadReplies != 0 || testserver.UnreadRepliesShownInWindow(t, handler, "s1", state) != 0 {
		t.Errorf("the deep session reply must stay read at the real root: row=%+v state=%+v", done, state)
	}
	if got := apitest.RestoreRows(t, handler, "alice", row); got != 1 {
		t.Fatalf("restore of the deep Agent thread changed %d rows, want 1", got)
	}
	restored := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if restored.Muted || restored.DismissedAt != nil {
		t.Fatalf("restored Agent row: %+v", restored)
	}
	if got := testserver.DismissRows(t, handler, database, "alice", row); got != 1 {
		t.Fatalf("ordinary Dismiss of the restored Agent thread changed %d rows, want 1", got)
	}
	later := reply("A follow-up at depth 66.")
	if later.InReplyTo == nil || *later.InReplyTo != deep.ID {
		t.Fatalf("the follow-up should be a child of the depth 65 reply: %+v", later)
	}
	inbox := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if state := testserver.UnreadReplies(t, handler, "alice", "s1"); inbox.Reply.ID != later.ID ||
		!slices.Equal(inbox.UnreadReplyIDs, []string{later.ID}) || state.UnreadReplies != 1 {
		t.Fatalf("ordinary Dismiss should clear after a deep reply: row=%+v state=%+v", inbox, state)
	}
}

func TestSessionIssueReplyDoesNotLockTheRootAsAnAgentThread(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Prepare a release", "A spec")
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "When can we release?"}, "alice")
	parent := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "After the checks.", "in_reply_to": root.ID,
	}, "alice")
	held := apitest.HoldGateRow(t, database, "the issue-message root", `select 1 from messages where id = $1 for update`, root.ID)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The checks passed.", "in_reply_to": parent.ID, "actor": apitest.SessionActor(),
		})
	}()
	response := testwait.Until(t, "the issue reply to answer while the message root is locked", func() (*httptest.ResponseRecorder, bool) {
		select {
		case response := <-answered:
			return response, true
		default:
		}
		waiters, err := storetest.LockWaiters(t.Context(), held.Tx)
		if err != nil {
			t.Fatal(err)
		}
		if waiters != 0 {
			held.Release()
			late := apitest.AwaitResponse(t, answered)
			t.Fatalf("the nested issue reply waited for the unrelated Agent dismissal lock on the root, then answered %d %s", late.Code, late.Body.String())
		}
		return nil, false
	})
	held.Release()
	if response.Code != http.StatusCreated {
		t.Fatalf("nested issue message: %d %s", response.Code, response.Body.String())
	}
	reply := apitest.DecodeBody[model.Message](t, response)
	if reply.InReplyTo == nil || *reply.InReplyTo != parent.ID {
		t.Fatalf("the issue reply should be a child of %s and not the held root: %+v", parent.ID, reply)
	}
	thread := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if thread.Reply.ID != reply.ID || !thread.Unread || thread.UnreadCount != 1 {
		t.Fatalf("the Reply trigger should record the session message on the root: %+v", thread)
	}
}

func TestMuteAndDismissFollowDeepIssueMessages(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Prepare a release", "A spec")
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "When can we release?"}, "alice")
	parent := root
	for depth := 1; depth <= 64; depth++ {
		child := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": fmt.Sprintf("Issue message at depth %d.", depth), "in_reply_to": parent.ID,
		}, "bob")
		if child.InReplyTo == nil || *child.InReplyTo != parent.ID {
			t.Fatalf("depth %d: the saved parent is %v, want %s", depth, child.InReplyTo, parent.ID)
		}
		parent = child
	}
	drawn := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if drawn.Reply.ID != parent.ID || drawn.UnreadCount != 64 {
		t.Fatalf("the root should show 64 unread replies through %s: %+v", parent.ID, drawn)
	}
	row := "reply:" + root.ID
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": drawn.Version}},
	}, 1)
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread
	apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "My follow-up.", "in_reply_to": parent.ID}, "alice")
	deep := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "A result at depth 65.", "in_reply_to": parent.ID,
	}, "bob")
	if deep.InReplyTo == nil || *deep.InReplyTo != parent.ID {
		t.Fatalf("the reply at depth 65 did not attach to the depth 64 message %s: %+v", parent.ID, deep)
	}
	done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, root.ID)
	if !done.Muted || done.Reply.ID != deep.ID || done.Unread || done.UnreadCount != 0 {
		t.Errorf("the deep issue message must stay read at the real root: %+v", done)
	}
	if got := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread; got != before {
		t.Errorf("deep writes changed the unread thread count from %d to %d", before, got)
	}
	if got := apitest.RestoreRows(t, handler, "alice", row); got != 1 {
		t.Fatalf("restore of the deep issue thread changed %d rows, want 1", got)
	}
	if got := testserver.DismissRows(t, handler, database, "alice", row); got != 1 {
		t.Fatalf("ordinary Dismiss of the restored issue thread changed %d rows, want 1", got)
	}
	later := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "A follow-up at depth 66.", "in_reply_to": deep.ID,
	}, "bob")
	inbox := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, root.ID)
	if inbox.Reply.ID != later.ID || !inbox.Unread || inbox.UnreadCount != 1 {
		t.Fatalf("ordinary Dismiss should clear after a deep reply: %+v", inbox)
	}
}

func TestMutedAskThreadStaysRestorableWhenTheAskIsHandedToTheMuter(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	served.Deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Prepare a release", "A spec")
	apitest.AssignIssue(t, handler, issue.Key, "bob")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which region should we release to?", "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open ask: %d %s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "I can help.", "ask_id": ask.ID}, "alice")
	apitest.SessionComment(t, handler, comments, map[string]any{"body": "I propose the first region.", "ask_id": ask.ID})
	drawn := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, ask.ID)
	row := "reply:" + ask.ID
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": drawn.Version}},
	}, 1)
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts
	handoff := apitest.HandAskTo(t, handler, ask.ID, "alice", "bob")
	if got := apitest.DecodeBody[model.Ask](t, handoff); handoff.Code != http.StatusOK || got.WaitingOnPerson != "alice" || got.WaitingOn != "human" {
		t.Fatalf("hand the open ask from Bob to Alice: %d %s", handoff.Code, handoff.Body.String())
	}
	namesAlice := func(answer core.WriteRecipientFieldsForTest) bool {
		return answer.Recipients != nil && slices.ContainsFunc(answer.Recipients.Items, func(item model.WriteRecipient) bool {
			return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
		})
	}
	if !namesAlice(apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, handoff)) {
		t.Errorf("explicit reassignment omitted the new recipient: %s", handoff.Body.String())
	}
	writeDiscussion := func(body string, wantAlice bool) model.Comment {
		t.Helper()
		write := apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
			"body": body, "ask_id": ask.ID, "actor": apitest.SessionActor(),
		})
		if write.Code != http.StatusCreated {
			t.Fatalf("ordinary ask-thread comment: %d %s", write.Code, write.Body.String())
		}
		if receipt := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, write); receipt.Recipients == nil ||
			len(receipt.Recipients.EventIDs) == 0 || namesAlice(receipt) != wantAlice {
			t.Errorf("ordinary comment receipt: %s, want Alice as an Inbox recipient: %t", write.Body.String(), wantAlice)
		}
		return apitest.DecodeBody[model.Comment](t, write)
	}
	write := writeDiscussion("The first region is ready.", false)
	inbox := readUnifiedInboxAs(t, handler, "alice", "?issue="+issue.Key)
	if !slices.ContainsFunc(inbox.Items, func(item api.MeInboxEntryForTest) bool {
		return item.Ask != nil && item.Ask.ID == ask.ID && item.Ask.WaitingOn == "human"
	}) || slices.ContainsFunc(inbox.Items, func(item api.MeInboxEntryForTest) bool {
		return item.Thread != nil && item.Thread.ThreadID == ask.ID
	}) {
		t.Errorf("Alice's Inbox must show the ask awaiting her answer and no Reply row: %+v", inbox.Items)
	}
	for _, counts := range []api.MeInboxCountsForTest{inbox.Counts, readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts} {
		if counts.AsksWaiting != before.AsksWaiting+1 || counts.ThreadsUnread != before.ThreadsUnread || counts.NeedsYou != before.NeedsYou+1 {
			t.Errorf("Alice's counts should gain just the assigned ask: before=%+v got=%+v", before, counts)
		}
	}
	done := requireInboxMuteRow(t, handler, api.MyRepliesStateDismissedForTest, ask.ID)
	if !done.Muted || done.UnreadCount != 0 || done.Reply.ID != write.ID {
		t.Errorf("the muted Thread in Done should show the newest comment as read: %+v", done)
	}
	legacyDone := apitest.ThreadRowsOf(t, handler, "/api/v1/me/replies", api.MyRepliesStateDismissedForTest)
	if !slices.ContainsFunc(legacyDone, func(candidate displaymodel.MyReplyRow) bool {
		return candidate.ThreadID == ask.ID && candidate.Muted && candidate.UnreadCount == 0
	}) {
		t.Errorf("the legacy Dismissed list omitted the reassigned ask's read, muted Thread: %+v", legacyDone)
	}
	if got := apitest.RestoreRows(t, handler, "alice", row); got != 1 {
		t.Fatalf("restore on the reassigned ask thread changed %d rows, want 1", got)
	}
	if ids := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); slices.Contains(ids, ask.ID) {
		t.Fatalf("restored Thread still appears in Done: %v", ids)
	}
	markResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/thread/"+ask.ID, nil, "alice")
	mark := apitest.DecodeBody[core.MarkV2](t, markResponse)
	if markResponse.Code != http.StatusOK || mark.Version == nil || mark.DismissedAt != nil || mark.Muted {
		t.Fatalf("the restore did not clear the mark: %d %s", markResponse.Code, markResponse.Body.String())
	}
	apitest.RequireMuteCount(t, handler, "alice", map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": mark.Version}},
	}, 0)
	writeDiscussion("The first region has capacity.", true)
	apitest.HandAskOn(t, handler, ask.ID, "bob", "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The schedule moved.", "ask_id": ask.ID}, "bob")
	restored := requireInboxMuteRow(t, handler, api.MyRepliesStateInboxForTest, ask.ID)
	if restored.Muted || !restored.Unread || restored.DismissedAt != nil {
		t.Fatalf("ordinary traffic after restore and hand-back should make the Thread unread: %+v", restored)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", ask.ID); at != nil {
		t.Fatalf("restored thread is still dismissed at %s", at)
	}
}
