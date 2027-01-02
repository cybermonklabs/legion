//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func TestMuteKeepsEachKindOfThreadOutWhileSomebodyElseWrites(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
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

	threads := []string{seed.First, ask, message}
	unread := apitest.UnreadThreads(t, handler, "alice")
	for _, id := range threads {
		if !slices.Contains(unread, id) {
			t.Fatalf("unread threads = %v before mute, want %s", unread, id)
		}
	}
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread
	if before < len(threads) {
		t.Fatalf("seeded Inbox has %d unread, want at least %d", before, len(threads))
	}
	body := testserver.MuteBodyV2(t, database, "alice", threads...)
	apitest.RequireMuteCount(t, handler, "alice", body, len(threads))
	apitest.RequireMuteCount(t, handler, "alice", body, 0)

	for round := 1; round <= 3; round++ {
		text := fmt.Sprintf("Update %d.", round)
		reply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text, "reply_to": seed.First})
		if !slices.Contains(apitest.UnreadThreads(t, handler, "bob"), seed.First) {
			t.Fatalf("round %d: the same reply did not bring Bob's ordinarily dismissed thread back unread", round)
		}
		askReply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": text, "ask_id": ask})
		issueReply := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": text, "in_reply_to": message}, "bob")
		want := map[string]string{seed.First: reply.ID, ask: askReply.ID, message: issueReply.ID}
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			dismissed := apitest.ThreadRowsOf(t, handler, route, apiinbox.MyRepliesStateDismissedForTest)
			for _, id := range threads {
				index := slices.IndexFunc(dismissed, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == id })
				if index < 0 {
					t.Fatalf("%s round %d: no Dismissed row for %s", route, round, id)
				}
				row := dismissed[index]
				if !apitest.Muted(row.Muted) || row.DismissedAt == nil || row.Unread || row.UnreadCount != 0 || row.Reply.ID != want[id] {
					t.Fatalf("%s round %d: %+v, want muted and read at reply %s", route, round, row, want[id])
				}
			}
			for _, state := range []string{apiinbox.MyRepliesStateInboxForTest, apiinbox.MyRepliesStateUnreadForTest} {
				for _, row := range apitest.ThreadRowsOf(t, handler, route, state) {
					if slices.Contains(threads, row.ThreadID) {
						t.Fatalf("%s round %d: %s contains muted thread %s", route, round, state, row.ThreadID)
					}
				}
			}
		}
		inbox := readUnifiedInboxAs(t, handler, "alice", "")
		for _, row := range inbox.Items {
			if row.Thread != nil && slices.Contains(threads, row.Thread.ThreadID) {
				t.Fatalf("the unified Inbox shows muted thread %s", row.Thread.ThreadID)
			}
		}
		for _, count := range []int{inbox.Counts.ThreadsUnread, readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread} {
			if count != before-len(threads) {
				t.Fatalf("round %d: unified Inbox counts %d unread, want %d", round, count, before-len(threads))
			}
		}
	}
}

func TestMoveToInboxEndsMuteThroughEitherMarksAPI(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	reply := "reply:" + seed.First
	if got := testserver.DismissRows(t, handler, database, "alice", reply); got != 1 {
		t.Fatalf("ordinary Dismiss changed %d rows, want 1", got)
	}
	replyMark := apitest.ThreadDismissal(t, database, "alice", seed.First)
	apitest.RequireMuteCount(t, handler, "alice", testserver.MuteBodyV2(t, database, "alice", seed.First), 1)
	apitest.RequireMuteCount(t, handler, "bob", testserver.MuteBodyV2(t, database, "alice", seed.First), 0)
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "My own Reply.", "reply_to": seed.First}, "alice")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/thread/"+seed.First, nil, "alice")
	mark := apitest.DecodeBody[apiinbox.MarkV2](t, response)
	if response.Code != http.StatusOK || !apitest.Muted(mark.Muted) || mark.DismissedAt == nil || replyMark == nil || *mark.DismissedAt != apiform.Timestamp(*replyMark) {
		t.Fatalf("mark thread/%s: %d %s, want mute at original dismissal %v", seed.First, response.Code, response.Body.String(), replyMark)
	}

	response = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/thread/"+seed.First,
		map[string]any{"muted": false}, "alice")
	if unmuted := apitest.DecodeBody[apiinbox.MarkV2](t, response); response.Code != http.StatusOK || unmuted.Muted == nil || *unmuted.Muted ||
		unmuted.DismissedAt == nil || *unmuted.DismissedAt != apiform.Timestamp(*replyMark) {
		t.Fatalf("unmute: %d %s, want the thread dismissed as before and not muted", response.Code, response.Body.String())
	}
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "After the unmute.", "reply_to": seed.First}, "bob")
	if unread := apitest.UnreadThreads(t, handler, "alice"); !slices.Contains(unread, seed.First) {
		t.Fatalf("unread after the unmute and a new reply = %v, want %s", unread, seed.First)
	}
	apitest.RequireMuteCount(t, handler, "alice", testserver.MuteBodyV2(t, database, "alice", seed.First), 1)
	response = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/thread/"+seed.First,
		map[string]any{"dismissed": false}, "alice")
	if restored := apitest.DecodeBody[apiinbox.MarkV2](t, response); response.Code != http.StatusOK || apitest.Muted(restored.Muted) || restored.DismissedAt != nil {
		t.Fatalf("v2 restore: %d %s", response.Code, response.Body.String())
	}
	if got := testserver.DismissRows(t, handler, database, "alice", reply); got != 1 {
		t.Fatalf("ordinary Dismiss after the v2 restore changed %d rows, want 1", got)
	}
	apitest.RequireMuteCount(t, handler, "alice", testserver.MuteBodyV2(t, database, "alice", seed.First), 1)
	if got := apitest.RestoreRows(t, handler, "alice", reply); got != 1 {
		t.Fatalf("legacy restore changed %d rows, want 1", got)
	}
	if got := testserver.DismissRows(t, handler, database, "alice", reply); got != 1 {
		t.Fatalf("ordinary Dismiss after the legacy restore changed %d rows, want 1", got)
	}
	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "A new Reply.", "reply_to": seed.First}, "bob")
	if unread := apitest.UnreadThreads(t, handler, "alice"); !slices.Contains(unread, seed.First) {
		t.Fatalf("unread after restore, Dismiss and a new reply = %v, want %s", unread, seed.First)
	}
}

func TestMuteNeedsAVisibleReplyOrPriorDismissal(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Prepare a release", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "No replies yet."}, "alice")
	for _, state := range []string{apiinbox.MyRepliesStateInboxForTest, apiinbox.MyRepliesStateDismissedForTest} {
		if ids := apitest.ThreadsInState(t, handler, "alice", state); slices.Contains(ids, root.ID) {
			t.Fatalf("unreplied and undismissed %s is already in %s: %v", root.ID, state, ids)
		}
	}
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(root.ID, 0), 0)
	markURL := "/api/v2/me/marks/thread/" + root.ID
	current := apitest.DispatchRequest(t, handler, http.MethodGet, markURL, nil, "alice")
	if mark := apitest.DecodeBody[apiinbox.MarkV2](t, current); current.Code != http.StatusOK || mark.DismissedAt != nil || apitest.Muted(mark.Muted) {
		t.Fatalf("mark after refused mute: %d %s", current.Code, current.Body.String())
	}
	dismissed := apitest.DispatchRequest(t, handler, http.MethodPatch, markURL, map[string]any{"version": 0, "dismissed": true}, "alice")
	if mark := apitest.DecodeBody[apiinbox.MarkV2](t, dismissed); dismissed.Code != http.StatusOK || mark.DismissedAt == nil || apitest.Muted(mark.Muted) {
		t.Fatalf("ordinary Dismiss of an unreplied thread: %d %s", dismissed.Code, dismissed.Body.String())
	}
	done := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateDismissedForTest, root.ID)
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(root.ID, done.Version), 1)
	muted := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateDismissedForTest, root.ID)
	if !apitest.Muted(muted.Muted) || muted.DismissedAt == nil || done.DismissedAt == nil || !muted.DismissedAt.Equal(*done.DismissedAt) {
		t.Fatalf("muting the Done row changed its dismissal: before=%+v after=%+v", done, muted)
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

func TestMuteAndDismissFollowDeepIssueMessages(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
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
	drawn := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateInboxForTest, root.ID)
	if drawn.Reply.ID != parent.ID || drawn.UnreadCount != 64 {
		t.Fatalf("the root should show 64 unread replies through %s: %+v", parent.ID, drawn)
	}
	row := "reply:" + root.ID
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(root.ID, drawn.Version), 1)
	before := readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts.ThreadsUnread
	apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "My follow-up.", "in_reply_to": parent.ID}, "alice")
	deep := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "A result at depth 65.", "in_reply_to": parent.ID,
	}, "bob")
	if deep.InReplyTo == nil || *deep.InReplyTo != parent.ID {
		t.Fatalf("the reply at depth 65 did not attach to the depth 64 message %s: %+v", parent.ID, deep)
	}
	done := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateDismissedForTest, root.ID)
	if !apitest.Muted(done.Muted) || done.Reply.ID != deep.ID || done.Unread || done.UnreadCount != 0 {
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
	inbox := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateInboxForTest, root.ID)
	if inbox.Reply.ID != later.ID || !inbox.Unread || inbox.UnreadCount != 1 {
		t.Fatalf("ordinary Dismiss should clear after a deep reply: %+v", inbox)
	}
}

func TestMutedAskThreadStaysRestorableWhenTheAskIsHandedToTheMuter(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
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
	drawn := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateInboxForTest, ask.ID)
	row := "reply:" + ask.ID
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(ask.ID, drawn.Version), 1)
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
	if !slices.ContainsFunc(inbox.Items, func(item apiinbox.MeInboxEntryForTest) bool {
		return item.Ask != nil && item.Ask.ID == ask.ID && item.Ask.WaitingOn == "human"
	}) || slices.ContainsFunc(inbox.Items, func(item apiinbox.MeInboxEntryForTest) bool {
		return item.Thread != nil && item.Thread.ThreadID == ask.ID
	}) {
		t.Errorf("Alice's Inbox must show the ask awaiting her answer and no Reply row: %+v", inbox.Items)
	}
	for _, counts := range []apiinbox.MeInboxCountsForTest{inbox.Counts, readUnifiedInboxAs(t, handler, "alice", "?shape=counts").Counts} {
		if counts.AsksWaiting != before.AsksWaiting+1 || counts.ThreadsUnread != before.ThreadsUnread || counts.NeedsYou != before.NeedsYou+1 {
			t.Errorf("Alice's counts should gain just the assigned ask: before=%+v got=%+v", before, counts)
		}
	}
	done := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateDismissedForTest, ask.ID)
	if !apitest.Muted(done.Muted) || done.UnreadCount != 0 || done.Reply.ID != write.ID {
		t.Errorf("the muted Thread in Done should show the newest comment as read: %+v", done)
	}
	legacyDone := apitest.ThreadRowsOf(t, handler, "/api/v1/me/replies", apiinbox.MyRepliesStateDismissedForTest)
	if !slices.ContainsFunc(legacyDone, func(candidate displaymodel.MyReplyRow) bool {
		return candidate.ThreadID == ask.ID && apitest.Muted(candidate.Muted) && candidate.UnreadCount == 0
	}) {
		t.Errorf("the legacy Dismissed list omitted the reassigned ask's read, muted Thread: %+v", legacyDone)
	}
	if got := apitest.RestoreRows(t, handler, "alice", row); got != 1 {
		t.Fatalf("restore on the reassigned ask thread changed %d rows, want 1", got)
	}
	if ids := apitest.ThreadsInState(t, handler, "alice", apiinbox.MyRepliesStateDismissedForTest); slices.Contains(ids, ask.ID) {
		t.Fatalf("restored Thread still appears in Done: %v", ids)
	}
	markResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/thread/"+ask.ID, nil, "alice")
	mark := apitest.DecodeBody[apiinbox.MarkV2](t, markResponse)
	if markResponse.Code != http.StatusOK || mark.Version == nil || mark.DismissedAt != nil || apitest.Muted(mark.Muted) {
		t.Fatalf("the restore did not clear the mark: %d %s", markResponse.Code, markResponse.Body.String())
	}
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(ask.ID, mark.Version), 0)
	writeDiscussion("The first region has capacity.", true)
	apitest.HandAskOn(t, handler, ask.ID, "bob", "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The schedule moved.", "ask_id": ask.ID}, "bob")
	restored := requireInboxMuteRow(t, handler, apiinbox.MyRepliesStateInboxForTest, ask.ID)
	if apitest.Muted(restored.Muted) || !restored.Unread || restored.DismissedAt != nil {
		t.Fatalf("ordinary traffic after restore and hand-back should make the Thread unread: %+v", restored)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", ask.ID); at != nil {
		t.Fatalf("restored thread is still dismissed at %s", at)
	}
}

func TestMutedIsAMemberOfThreadAndMessageMarksAloneAndARefusalWritesNothing(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	readBefore, unreadBefore := apitest.ThreadMark(t, database, "alice", seed.First)
	eventsBefore := apitest.CountEvents(t, database, "user_thread_state.updated")
	version := testserver.MuteBodyV2(t, database, "alice", seed.First)["items"].([]map[string]any)[0]["version"]
	agent := testserver.DismissItemsV2(t, database, "alice", apitest.MarkedV2{Kind: "message", ID: seed.Agent})[0]
	for _, refused := range []struct {
		name, path, code string
		body             map[string]any
	}{
		{"an Agent conversation's mute without the replies the page drew", "/api/v2/me/marks/message/" + seed.Agent, "INVALID_STATE",
			map[string]any{"muted": true}},
		{"an Agent conversation's mute beside dismissed false", "/api/v2/me/marks/message/" + seed.Agent, "INVALID_STATE",
			map[string]any{"dismissed": false, "muted": true, "newest_reply": agent["newest_reply"], "unread_replies": agent["unread_replies"]}},
		{"a Reply thread beside an Agent conversation's mute without its replies", "/api/v2/me/marks", "INVALID_STATE",
			map[string]any{"items": []map[string]any{{"kind": "thread", "id": seed.First, "muted": true, "version": version}, {"kind": "message", "id": seed.Agent, "muted": true}}}},
		{"an issue's mark", "/api/v2/me/marks/issue/" + seed.FirstIssue, "INVALID_STATE", map[string]any{"muted": true}},
		{"a mute without a version", "/api/v2/me/marks/thread/" + seed.First, "INVALID_STATE", map[string]any{"muted": true}},
		{"a mute beside dismissed false", "/api/v2/me/marks/thread/" + seed.First, "INVALID_STATE",
			map[string]any{"muted": true, "dismissed": false, "version": version}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, refused.path, refused.body, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
			t.Errorf("%s: %d %s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Errorf("a refused mute dismissed the Reply thread at %s", at)
	}
	if read, unread := apitest.ThreadMark(t, database, "alice", seed.First); !read.Equal(readBefore) || unread != unreadBefore {
		t.Errorf("a refused mute changed the read mark to %s (unread=%t)", read, unread)
	}
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at != nil {
		t.Errorf("a refused mute dismissed the Agent conversation at %s", at)
	}
	if events := apitest.CountEvents(t, database, "user_thread_state.updated"); events != eventsBefore {
		t.Errorf("a refused mute appended %d thread state events", events-eventsBefore)
	}
	apitest.RequireMuteCount(t, handler, "alice", apitest.MuteAt(seed.First, version), 1)
}
