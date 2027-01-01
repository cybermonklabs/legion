//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// One request dismisses exactly the threads it names, of both kinds, and takes them out of the
// Inbox list while leaving every other thread where it was. A dismissed thread is read as well, so
// it counts as unread nowhere, and the Dismissed view lists it; restore puts it back.
func TestDismissTakesTheNamedThreadsOutOfTheInbox(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database

	dismissed := testserver.DismissV2(t, handler, database, "alice",
		apitest.ThreadV2(seed.First), apitest.MessageV2(seed.Agent))
	if dismissed != 2 {
		t.Fatalf("dismissed = %d, want the Reply thread and the Agent thread", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at == nil {
		t.Fatalf("thread %s carries no dismissal mark", seed.First)
	}
	if _, unread := apitest.ThreadMark(t, database, "alice", seed.First); unread {
		t.Fatalf("thread %s is still unread, want a dismissal to mark it read too", seed.First)
	}
	rows := apitest.CountRows(t, database, `
		select count(*) from user_agent_thread_dismissed where login = 'alice' and message_id = $1
	`, seed.Agent)
	if rows != 1 {
		t.Fatalf("%d dismissal rows for the agent thread, want the one the request wrote", rows)
	}

	inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest)
	left := []string{seed.Second, seed.Other, seed.Document}
	slices.Sort(left)
	if !slices.Equal(inbox, left) {
		t.Fatalf("state=inbox = %#v, want every thread the request left alone", inbox)
	}
	away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest)
	want := []string{seed.First, seed.Agent}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the two threads dismissed", away)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); slices.Contains(unread, seed.First) || slices.Contains(unread, seed.Agent) {
		t.Fatalf("state=unread = %#v, want neither dismissed thread", unread)
	}
	events := apitest.CountEvents(t, database, "user_thread_state.updated") + apitest.CountEvents(t, database, "user_agent_state.updated")
	if again := testserver.DismissV2(t, handler, database, "alice",
		apitest.ThreadV2(seed.First), apitest.MessageV2(seed.Agent)); again != 0 {
		t.Fatalf("the second dismiss changed %d, want 0", again)
	}
	after := apitest.CountEvents(t, database, "user_thread_state.updated") + apitest.CountEvents(t, database, "user_agent_state.updated")
	if after != events {
		t.Fatalf("a dismiss that changed nothing appended %d events, want none", after-events)
	}

	if restored := apitest.RestoreV2(t, handler, "alice",
		apitest.ThreadV2(seed.First), apitest.MessageV2(seed.Agent)); restored != 2 {
		t.Fatalf("restored = %d, want both threads", restored)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("thread %s still carries the mark %s after a restore", seed.First, at)
	}
	back := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest)
	slices.Sort(back)
	everything := []string{seed.First, seed.Second, seed.Other, seed.Document, seed.Agent}
	slices.Sort(everything)
	if !slices.Equal(back, everything) {
		t.Fatalf("state=inbox = %#v after the restore, want every thread", back)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v after the restore, want nothing", away)
	}
}

func TestDismissedHistoryNamesTheEventThatDismissedEachThread(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	token := apitest.MintPersonalToken(t, handler, "alice", "proxy", []string{model.ScopePerson, model.ScopeApprove})
	const path = "/api/v1/me/inbox/dismiss?session=s1"
	reply, agent := apiMoveInbox.InboxDismissReplyPrefixForTest+seed.First, apiMoveInbox.InboxDismissAgentPrefixForTest+seed.Agent
	direct := apiMoveInbox.InboxDismissReplyPrefixForTest + seed.Second

	ownerEvent := inboxDismissalReceipt(t, apitest.PostInboxDismiss(t, handler, "alice",
		testserver.DismissBody(t, database, "alice", []string{direct})), 1)[0]
	replyEvent := inboxDismissalReceipt(t, apitest.AgentRequest(t, handler, http.MethodPost, path,
		testserver.DismissBody(t, database, "alice", []string{reply}), token.Token), 1)[0]
	agentEvent := inboxDismissalReceipt(t, apitest.AgentRequest(t, handler, http.MethodPost, path,
		testserver.DismissBody(t, database, "alice", []string{agent}), token.Token), 1)[0]
	if replyEvent == agentEvent {
		t.Fatalf("the two dismissals share receipt %d, want one receipt from each write", replyEvent)
	}
	rows := apitest.InboxDismissalHistory(t, handler, "alice")
	if len(rows) != 3 {
		t.Fatalf("Alice's dismissed history = %v, want exactly three threads", rows)
	}
	if owner := rows[seed.Second]; owner == nil || owner.EventID != ownerEvent || owner.Act != nil {
		t.Fatalf("the owner's dismissal = %+v, want event %d with no delegation", owner, ownerEvent)
	}
	replyDismissal := rows[seed.First]
	if replyDismissal == nil || replyDismissal.EventID != replyEvent {
		t.Fatalf("delegated Reply dismissal = %+v, want receipt %d", replyDismissal, replyEvent)
	}
	apitest.RequireActingToken(t, seed.First, replyDismissal.Act, "s1", token, model.ScopePerson, model.ScopeApprove)
	agentDismissal := rows[seed.Agent]
	if agentDismissal == nil || agentDismissal.EventID != agentEvent {
		t.Fatalf("delegated Agent dismissal = %+v, want receipt %d", agentDismissal, agentEvent)
	}
	apitest.RequireActingToken(t, seed.Agent, agentDismissal.Act, "s1", token, model.ScopePerson, model.ScopeApprove)
	if bob := apitest.InboxDismissalHistory(t, handler, "bob"); len(bob) != 0 {
		t.Fatalf("Bob's dismissed history = %v, want no rows from Alice's Inbox", bob)
	}

	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "Still mine.", "reply_to": seed.First}, "alice")
	afterReply := apitest.InboxDismissalHistory(t, handler, "alice")[seed.First]
	if afterReply == nil || afterReply.EventID != rows[seed.First].EventID {
		t.Fatalf("dismissal after the owner's reply = %+v, want the original event", afterReply)
	}
	if restored := apitest.RestoreRows(t, handler, "alice", reply); restored != 1 {
		t.Fatalf("restored %d threads, want 1", restored)
	}
	if _, found := apitest.InboxDismissalHistory(t, handler, "alice")[seed.First]; found {
		t.Fatal("the restored thread is still in dismissed history")
	}
	mark := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{
		"items": []map[string]any{{
			"kind": "thread", "id": seed.First, "dismissed": true,
			"version": apitest.ThreadRowWrites(t, database, "alice", seed.First).Version,
		}},
	}, "alice")
	if mark.Code != http.StatusOK || apitest.DecodeBody[struct {
		Updated int `json:"updated"`
	}](t, mark).Updated != 1 {
		t.Fatalf("dismiss again via marks: status=%d body=%s", mark.Code, mark.Body.String())
	}
	newEvent := apitest.InboxDismissalEventsWritten(t, mark, 1)[0]
	latest := apitest.InboxDismissalHistory(t, handler, "alice")[seed.First]
	if latest == nil || latest.EventID != newEvent || latest.Act != nil {
		t.Fatalf("dismissal after restore and re-dismiss = %+v, want event %d with no delegation", latest, newEvent)
	}

	apitest.SessionComment(t, handler, "/api/v1/issues/"+seed.FirstIssue+"/comments",
		map[string]any{"body": "Another session reply.", "reply_to": seed.First})
	if _, found := apitest.InboxDismissalHistory(t, handler, "alice")[seed.First]; found {
		t.Fatal("the thread with a new session reply is still in dismissed history")
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update user_threads set dismissed_at = now()
		where login = 'alice' and thread_id = $1`, seed.First); err != nil {
		t.Fatalf("write a legacy dismissal: %v", err)
	}
	if legacy, found := apitest.InboxDismissalHistory(t, handler, "alice")[seed.First]; !found || legacy != nil {
		t.Fatalf("legacy dismissal = %+v (listed %v), want a listed row with unknown provenance", legacy, found)
	}

	apitest.SeedExec(t, database, "swap the Reply and Agent dismissal receipts", `
		with reply as (
			update user_threads set dismissal_event_id = $2 where login = 'alice' and thread_id = $1
		)
		update user_agent_thread_dismissed set dismissal_event_id = $4 where login = 'alice' and message_id = $3
	`, seed.First, agentEvent, seed.Agent, replyEvent)
	wrong := apitest.InboxDismissalHistory(t, handler, "alice")
	if dismissal, listed := wrong[seed.First]; !listed || dismissal != nil {
		t.Fatalf("Reply dismissal with Agent receipt %d = %+v (listed %v), want unknown provenance", agentEvent, dismissal, listed)
	}
	if dismissal, listed := wrong[seed.Agent]; !listed || dismissal != nil {
		t.Fatalf("Agent dismissal with Reply receipt %d = %+v (listed %v), want unknown provenance", replyEvent, dismissal, listed)
	}
}

func TestDismissedHistoryShowsAttributionOnlyForVisibleEvents(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	public := apitest.SeedUnreadThread(t, f.Handler, "/api/v1/issues/"+f.Project(t, "VISIBLE")+"/comments", "Visible thread")
	private := apitest.SeedUnreadThread(t, f.Handler, "/api/v1/issues/"+f.Project(t, "PRIVATE")+"/comments", "Private thread")
	dismiss := func(thread string) {
		t.Helper()
		key := apiMoveInbox.InboxDismissReplyPrefixForTest + thread
		inboxDismissalReceipt(t, apitest.PostInboxDismiss(t, f.Handler, "alice",
			testserver.DismissBody(t, f.Database, "alice", []string{key})), 1)
	}
	dismiss(private)
	dismiss(public)
	first := apitest.InboxDismissalHistory(t, f.Handler, "alice")
	if first[private] == nil || first[public] == nil {
		t.Fatalf("both public dismissal events must be visible before the project changes: %+v", first)
	}

	apitest.SeedExec(t, f.Database, "retain the previous dismissal receipt", `
		update user_threads set dismissal_event_id = $2 where login = 'alice' and thread_id = $1
	`, public, first[private].EventID)
	if receipt := apitest.InboxDismissalHistory(t, f.Handler, "alice")[public]; receipt == nil || receipt.EventID != first[private].EventID {
		t.Fatalf("while both projects are public the visible thread must carry its previous receipt: %+v", receipt)
	}
	f.MakePrivate(t, "PRIVATE")
	after := apitest.InboxDismissalHistory(t, f.Handler, "alice")
	if receipt, listed := after[public]; !listed || receipt != nil {
		t.Fatalf("the visible thread must remain listed without access to its previous dismissal event: listed=%t receipt=%+v", listed, receipt)
	}
	if _, listed := after[private]; listed {
		t.Fatal("a thread in the private project remained visible")
	}
}

func inboxDismissalReceipt(t *testing.T, response *httptest.ResponseRecorder, count int) []int64 {
	t.Helper()
	if response.Code != http.StatusOK || apitest.DismissedBy(t, response) != count {
		t.Fatalf("dismiss %d threads: status=%d body=%s", count, response.Code, response.Body.String())
	}
	return apitest.InboxDismissalEventsWritten(t, response, count)
}

// A filtered request dismisses exactly the threads the list would answer under the same narrowing
// whose newest reply is at or before dismissed_through: a thread written in since stays in the Inbox.
// dismissed false with the same filters puts back the ones dismissed at or before the mark.
func TestDismissTakesWhatTheFiltersMatchThroughTheMark(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	later := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+seed.SecondIssue+"/comments", "Written after?")

	if dismissed := apitest.DismissThroughV2(t, handler, "alice", seed.Cutoff, map[string]any{"project": []string{"TEST"}}); dismissed != 3 {
		t.Fatalf("dismissed = %d, want TEST's two issue threads and its document thread", dismissed)
	}
	away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest)
	want := []string{seed.First, seed.Second, seed.Document}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the project's three threads", away)
	}
	inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest)
	left := []string{seed.Other, seed.Agent, later}
	slices.Sort(left)
	if !slices.Equal(inbox, left) {
		t.Fatalf("state=inbox = %#v, want the other project's thread, the Agent thread and the one written in since", inbox)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", later); at != nil {
		t.Fatalf("the thread written in after the mark was dismissed at %s", at)
	}

	if dismissed := apitest.DismissThroughV2(t, handler, "alice", testserver.DatabaseNow(t, database.Pool), nil); dismissed != 3 {
		t.Fatalf("dismissed = %d, want the three threads left in the Inbox", dismissed)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); len(inbox) != 0 {
		t.Fatalf("state=inbox = %#v, want nothing left in it", inbox)
	}

	if restored := apitest.RestoreThroughV2(t, handler, "alice", testserver.DatabaseNow(t, database.Pool), map[string]any{"project": []string{"TEST"}}); restored != 4 {
		t.Fatalf("restored = %d, want TEST's four threads", restored)
	}
	back := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest)
	slices.Sort(back)
	want = []string{seed.First, seed.Second, seed.Document, later}
	slices.Sort(want)
	if !slices.Equal(back, want) {
		t.Fatalf("state=inbox = %#v, want TEST's four threads back", back)
	}
	away = apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest)
	want = []string{seed.Other, seed.Agent}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the threads TEST's filter never named", away)
	}

	if restored := apitest.RestoreThroughV2(t, handler, "alice", testserver.DatabaseNow(t, database.Pool), nil); restored != 2 {
		t.Fatalf("restored = %d, want the other project's thread and the Agent thread", restored)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v, want nothing dismissed", away)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); len(inbox) != 6 {
		t.Fatalf("state=inbox = %#v, want every thread of the seed back", inbox)
	}
}

// A later write by somebody else brings a dismissed thread back, unread, and the person's own reply
// does not: a reply sent from the Dismissed view leaves the thread there. That is
// user_threads_record's one assignment (migration 20261105093501) for a Reply thread, and the
// trigger of 20261105093507 for an Agent thread, whose own cases are the test below this one.
func TestDismissEndsWhenSomebodyElseWritesAgain(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	comments := "/api/v1/issues/" + seed.FirstIssue + "/comments"

	if dismissed := testserver.DismissV2(t, handler, database, "alice",
		apitest.ThreadV2(seed.First), apitest.MessageV2(seed.Agent)); dismissed != 2 {
		t.Fatalf("dismissed = %d, want both threads", dismissed)
	}

	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "Still mine.", "reply_to": seed.First}, "alice")
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at == nil {
		t.Fatalf("thread %s came back on the caller's own reply", seed.First)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest); !slices.Contains(away, seed.First) {
		t.Fatalf("state=dismissed = %#v, want the thread the caller replied in still there", away)
	}

	apitest.SessionComment(t, handler, comments, map[string]any{"body": "One more thing.", "reply_to": seed.First})
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("thread %s still carries the mark %s after somebody else wrote in it", seed.First, at)
	}
	if _, unread := apitest.ThreadMark(t, database, "alice", seed.First); !unread {
		t.Fatalf("thread %s came back read, want it unread", seed.First)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Contains(unread, seed.First) {
		t.Fatalf("state=unread = %#v, want the thread that came back", unread)
	}

	replied := apitest.ReplyTo(t, handler, seed.Agent, "And another thing.")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); !slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread back", inbox)
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest); slices.Contains(away, seed.Agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread gone from it", away)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Contains(unread, seed.Agent) {
		t.Fatalf("state=unread = %#v, want the agent thread unread again", unread)
	}
}

// A changed ask answer is the write that moves no id at all: an answer's write is the ask itself
// (migration 0096 passes new.id as p_write), so user_threads_record assigns last_reply_id the id
// the row already held. The version is what says the write landed, and a press carrying the
// version the page drew before the change writes nothing - the answer that page showed is not
// the answer the thread holds now, so the thread stays in the Inbox, unread.
//
// A dismissal held to last_reply_id dismisses this thread over an answer nobody has read, which
// is why the row reads both columns off user_threads rather than taking the route's word for it.
func TestDismissLeavesAnAskThreadWhoseAnswerChanged(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A changed answer", "A spec")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Should we ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice asks: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	first := apitest.AnswerAskV2(t, handler, ask.ID, "bob", map[string]any{"selected": []string{"Ship"}})
	row := apitest.ThreadV2(ask.ID)
	body := testserver.DismissBodyV2(t, database, "alice", row)
	drawn := apitest.ThreadRowWrites(t, database, "alice", ask.ID)
	if drawn.LastReply != ask.ID {
		t.Fatalf("last_reply_id = %q, want the ask's own id %s, which 0096 passes as the answer's write",
			drawn.LastReply, ask.ID)
	}

	answeredAt := apiform.Timestamp(first.Answer.At)
	apitest.AnswerAskV2(t, handler, ask.ID, "bob", map[string]any{"selected": []string{"Hold"}, "expected_answer_at": answeredAt})
	changed := apitest.ThreadRowWrites(t, database, "alice", ask.ID)
	if changed.LastReply != drawn.LastReply {
		t.Fatalf("last_reply_id %q after the change, want the %q it already held: this row is about the write that moves no id",
			changed.LastReply, drawn.LastReply)
	}
	if changed.Version == drawn.Version {
		t.Fatalf("version %d after a changed answer, want it moved off the %d the page drew",
			changed.Version, drawn.Version)
	}

	response := apitest.PatchMarksV2(t, handler, "alice", body)
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if dismissed := apitest.MarksUpdatedV2(t, response); dismissed != 0 {
		t.Fatalf("dismissed = %d, want none: the answer the page drew is not the answer the thread holds", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", ask.ID); at != nil {
		t.Fatalf("the ask's thread was dismissed at %s, over an answer nobody has read", at)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); !slices.Contains(inbox, ask.ID) {
		t.Fatalf("state=inbox = %#v, want the ask's thread still in it", inbox)
	}
	if unread := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Contains(unread, ask.ID) {
		t.Fatalf("state=unread = %#v, want the ask's thread unread", unread)
	}
	if dismissed := testserver.DismissV2(t, handler, database, "alice", row); dismissed != 1 {
		t.Fatalf("a press at the version the row holds now changed %d, want the ask's thread", dismissed)
	}
}

// The stale page on the Agent half: a session reply lands after the page drew the row, and the
// press carries what that page drew. What refuses it is the newest-reply equality alone
// (inboxDismissCheckAgentRoots): by the time the press arrives nothing in the thread is unread,
// since the person read the conversation in the Agents page their Inbox tab never redrew, so
// every unread reply is one the page drew and the drawn-unread clause passes.
//
// This is the row the equality is kept for. Every other row of a reply the page never drew is
// refused by the drawn-unread clause, so without this one a later reader would take the
// equality for a second spelling of the same test and drop it - and dropping it buries a reply
// the page never showed. What it costs the Inbox is one more press: the row comes back drawn as
// read, and a press from that page dismisses it.
func TestDismissRefusesAnAgentRootWhoseNewestReplyThePageNeverDrew(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	row := apitest.MessageV2(seed.Agent)
	drawn := testserver.DismissItemsV2(t, database, "alice", row)

	replied := apitest.ReplyTo(t, handler, seed.Agent, "And another thing.")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
	}
	read := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/agent/s1", map[string]any{
		"read_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("alice reads the conversation: status=%d body=%s", read.Code, read.Body.String())
	}
	landed := testserver.DismissItemsV2(t, database, "alice", row)
	if unread, _ := landed[0]["unread_replies"].([]string); len(unread) != 0 {
		t.Fatalf("the thread holds %v unread, want none: this row is about what the drawn-unread clause lets through", unread)
	}
	if drawn[0]["newest_reply"] == landed[0]["newest_reply"] {
		t.Fatalf("the thread's newest reply is still the %v the page drew, so the press carries nothing stale", drawn[0]["newest_reply"])
	}

	dismissChangedNothing(t, apitest.PatchMarksV2(t, handler, "alice", map[string]any{"items": drawn}),
		"the thread's newest reply is not the one the page drew")
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at != nil {
		t.Fatalf("the agent thread was dismissed at %s, over a reply the page never drew", at)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); !slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread still in it", inbox)
	}
	if dismissed := testserver.DismissV2(t, handler, database, "alice", row); dismissed != 1 {
		t.Fatalf("a press from a page that drew the reply changed %d, want the agent thread", dismissed)
	}
}

// Every refusal, by status and code. The route's own, which say nothing of what the page drew: an
// ask's mark, which takes no dismissal, a kind that is none, an id that no thread has, the two forms
// together, neither, a missing or unreadable dismissed_through where the filter is used, a narrowing
// the list itself refuses, and a session, for whom the Inbox is nobody's.
//
// Then what a named dismissal carries of the row that the page drew: a thread's one version, and a
// message's newest_reply and unread_replies. Each is refused where a value is of the wrong type,
// where the row's own member is left out, and where the other kind's members stand in its place (a
// member beside its own is ignored instead: TestDismissIgnoresAMemberANewerPageAdds), and where an
// id is not a uuid.
func TestDismissRefusesWhatItCannotChange(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Add(-time.Hour))
	seed := testserver.SeedInboxReadOn(t, testserver.TestServerOptions{Clock: fake})
	handler := seed.Handler
	ask := apitest.CreateAnswerListAsk(t, handler, seed.FirstIssue, "Which way on the deploy?").ID
	drawnReply := seed.AgentReply
	item := func(kind, id string, drawn map[string]any) map[string]any {
		item := map[string]any{"kind": kind, "id": id, "dismissed": true}
		maps.Copy(item, drawn)
		return item
	}
	items := func(items ...map[string]any) map[string]any { return map[string]any{"items": items} }
	replyRow := item("thread", seed.First, map[string]any{"version": 3})
	through := func(mark any, filter map[string]any) map[string]any {
		return map[string]any{"filter": filter, "set": map[string]any{"dismissed_through": mark}}
	}
	now := fake.Now().UTC().Format(time.RFC3339Nano)
	for name, refusal := range map[string]struct {
		body map[string]any
		code string
	}{
		"an ask row":            {items(item("ask", ask, nil)), "SNOOZE_INPUT"},
		"a row with no kind":    {items(map[string]any{"id": seed.First, "dismissed": true, "version": 3}), "INVALID_KIND"},
		"a row of another kind": {items(item("comment", seed.First, map[string]any{"version": 3})), "INVALID_KIND"},
		"not a uuid":            {items(item("thread", "not-a-uuid", map[string]any{"version": 3})), "THREAD_NOT_FOUND"},
		"threads with a mark":   {map[string]any{"items": []any{replyRow}, "set": map[string]any{"dismissed_through": now}}, "INVALID_QUERY"},
		"threads with a filter": {map[string]any{"items": []any{replyRow}, "filter": map[string]any{"issue": seed.FirstIssue}}, "INVALID_QUERY"},
		"no mark":               {map[string]any{}, "INVALID_QUERY"},
		"no mark with filters":  {map[string]any{"filter": map[string]any{"project": []string{"TEST"}}, "set": map[string]any{}}, "INVALID_STATE"},
		"unreadable mark":       {through("yesterday", nil), "INVALID_STATE"},
		"mark ahead":            {through(fake.Now().Add(time.Minute+time.Second).UTC().Format(time.RFC3339Nano), nil), "INVALID_STATE"},
		"both owners":           {through(now, map[string]any{"issue": seed.FirstIssue, "artifact": seed.First}), "INVALID_QUERY"},
		"unknown kind":          {through(now, map[string]any{"kind": []string{"ask"}}), "INVALID_QUERY"},
		"unknown priority":      {through(now, map[string]any{"priority": []string{"P9"}}), "INVALID_QUERY"},
		"unreadable owner":      {through(now, map[string]any{"artifact": "not-a-uuid"}), "INVALID_QUERY"},
		"a row with no version beside a whole one": {items(item("message", seed.Agent, map[string]any{"newest_reply": drawnReply, "unread_replies": []string{drawnReply}}),
			item("thread", seed.First, nil)), "INVALID_STATE"},
		"a reply version of the wrong type": {items(item("thread", seed.First, map[string]any{"version": "3"})), "INVALID_JSON"},
		"a reply entry with no version":     {items(item("thread", seed.First, nil)), "INVALID_STATE"},
		"a reply version below zero":        {items(item("thread", seed.First, map[string]any{"version": -1})), "INVALID_STATE"},
		"a reply entry that is an agent entry": {items(item("thread", seed.First,
			map[string]any{"newest_reply": drawnReply, "unread_replies": []string{drawnReply}})), "INVALID_STATE"},
		"an agent newest_reply of the wrong type": {items(item("message", seed.Agent,
			map[string]any{"newest_reply": 3, "unread_replies": []string{}})), "INVALID_JSON"},
		"an agent unread_replies of the wrong type": {items(item("message", seed.Agent,
			map[string]any{"newest_reply": drawnReply, "unread_replies": drawnReply})), "INVALID_JSON"},
		"an agent entry with no newest_reply": {items(item("message", seed.Agent,
			map[string]any{"unread_replies": []string{drawnReply}})), "INVALID_STATE"},
		"an agent entry with no unread_replies": {items(item("message", seed.Agent,
			map[string]any{"newest_reply": drawnReply})), "INVALID_STATE"},
		"an agent entry that is a reply entry": {items(item("message", seed.Agent,
			map[string]any{"version": 3})), "INVALID_STATE"},
		"a newest_reply that is not a reply id": {items(item("message", seed.Agent,
			map[string]any{"newest_reply": "not-a-uuid", "unread_replies": []string{}})), "INVALID_STATE"},
		"an unread_replies holding what is not a reply id": {items(item("message", seed.Agent,
			map[string]any{"newest_reply": drawnReply, "unread_replies": []string{"not-a-uuid"}})), "INVALID_STATE"},
	} {
		t.Run(name, func(t *testing.T) {
			status := http.StatusBadRequest
			if refusal.code == "THREAD_NOT_FOUND" {
				status = http.StatusNotFound
			}
			response := apitest.PatchMarksV2(t, handler, "alice", refusal.body)
			if response.Code != status || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
				t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, refusal.code)
			}
		})
	}
	if away := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateDismissedForTest); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v after the refusals, want none of them to dismiss a thread", away)
	}
	bearer := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", items(replyRow))
	if bearer.Code != http.StatusForbidden {
		t.Fatalf("a session's dismiss: status=%d body=%s, want 403", bearer.Code, bearer.Body.String())
	}
}

// What only the body of POST /api/v1/me/inbox/dismiss can say wrong: seen_replies, its map from each
// row that threads names to what the page drew of it. An item of PATCH /api/v2/me/marks carries that
// itself.
func TestTheOldDismissRefusesAMapThatDoesNotFitItsRows(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	thread := "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	drawnReply := "b1e9c0d2-5f84-4a3e-9c21-6d7f8e9a0b13"
	replyRow := apiMoveInbox.InboxDismissReplyPrefixForTest + thread
	agentRow := apiMoveInbox.InboxDismissAgentPrefixForTest + "0a4f4b0c-2c3b-4f6a-9b6a-7a1f0d2e5c48"
	replyDrawn := map[string]any{"version": 3}
	named := func(rows []string, seen map[string]any) map[string]any {
		return map[string]any{"threads": rows, "seen_replies": seen}
	}
	for name, body := range map[string]map[string]any{
		"no seen_replies at all": {"threads": []string{replyRow}},
		"an entry for a row threads does not name": named([]string{replyRow}, map[string]any{
			apiMoveInbox.InboxDismissReplyPrefixForTest + "3fa85f64-5717-4562-b3fc-2c963f66afa6": replyDrawn}),
		"an entry keyed by no row id":          named([]string{replyRow}, map[string]any{"comment:" + thread: replyDrawn}),
		"a reply entry that is not an object":  named([]string{replyRow}, map[string]any{replyRow: 3}),
		"an agent entry that is not an object": named([]string{agentRow}, map[string]any{agentRow: []any{drawnReply}}),
		"seen_replies on a restore": {"threads": []string{replyRow}, "restore": true,
			"seen_replies": map[string]any{replyRow: replyDrawn}},
		"seen_replies under the filters": {"dismiss_through": time.Now().UTC().Format(time.RFC3339Nano), "project": []string{"TEST"},
			"seen_replies": map[string]any{replyRow: replyDrawn}},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.PostInboxDismiss(t, handler, "alice", body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
				t.Fatalf("status=%d body=%s, want 400 INVALID_QUERY", response.Code, response.Body.String())
			}
		})
	}
}

func TestDismissIgnoresAMemberANewerPageAdds(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	drawn := testserver.DismissItemsV2(t, database, "alice", apitest.ThreadV2(seed.First), apitest.MessageV2(seed.Agent))
	for _, item := range drawn {
		item["drawn_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	response := apitest.PatchMarksV2(t, handler, "alice", map[string]any{"items": drawn})
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want the dismissal taken with a member this build does not"+
			" declare in each item", response.Code, response.Body.String())
	}
	if dismissed := apitest.MarksUpdatedV2(t, response); dismissed != 2 {
		t.Fatalf("dismissed = %d, want the Reply thread and the Agent thread", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at == nil {
		t.Fatalf("thread %s carries no dismissal mark", seed.First)
	}
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at == nil {
		t.Fatal("the agent thread carries no dismissal mark")
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); slices.Contains(inbox, seed.First) ||
		slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want neither dismissed thread", inbox)
	}
}

// The Dismissed view reads newest dismissal first, a page at a time from the position of the last row
// of the page before it, which no other state takes.
func TestDismissedPagesFromItsCursor(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Dismissed order", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := []string{}
	for index := range 3 {
		thread := apitest.SeedUnreadThread(t, handler, comments, fmt.Sprintf("Dismissed %d?", index))
		if dismissed := testserver.DismissV2(t, handler, database, "alice", apitest.ThreadV2(thread)); dismissed != 1 {
			t.Fatalf("dismiss %s: changed %d, want 1", thread, dismissed)
		}
		threads = append(threads, thread)
	}

	page := apitest.GetMyThreadsV2(t, handler, "alice", "?state=dismissed")
	if page.Total != nil || len(page.Items) != 3 || page.Limit != 50 {
		t.Fatalf("dismissed page = %#v, want the three threads at the default page of 50, and no total", page)
	}
	for index, row := range page.Items {
		if row.ThreadID != threads[len(threads)-1-index] {
			t.Fatalf("row %d = %s, want %s: newest dismissal first", index, row.ThreadID, threads[len(threads)-1-index])
		}
		if row.DismissedAt == nil {
			t.Fatalf("row %d carries no dismissal mark: %#v", index, row)
		}
	}
	from := apiMoveInbox.MyRepliesCursorOfForTest(page.Items[0])
	for query, want := range map[string][]string{
		"?state=dismissed&before=" + from: {threads[1], threads[0]},
		"?state=dismissed&limit=1":        {threads[2]},
		"?state=dismissed&offset=1":       {threads[1], threads[0]},
	} {
		got := []string{}
		for _, row := range apitest.GetMyThreadsV2(t, handler, "alice", query).Items {
			got = append(got, row.ThreadID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s answers %v, want %v", query, got, want)
		}
	}

	for query, code := range map[string]string{
		"?state=dismissed&before=x":   "POSITION_INVALID",
		"?state=inbox&before=" + from: "INVALID_QUERY",
		"?before=" + from:             "INVALID_QUERY",
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("%s: status=%d body=%s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

// Two dismisses by one person and a Mark all read beside them, over the same threads, at once: two
// tabs, two devices, or a bulk dismiss racing the button. All three move the same user_threads rows
// and all three append under the same project, so the rows and the project are all that can order
// them - which is the lock order markInboxReadThreads writes down, taken by this route too. The two
// dismisses take the filter's form, and so does the one that races the Mark all read: a dismiss that
// names its threads takes the person's marks lock alone, so no other press of theirs runs beside
// it. The crossing is made rather than waited for, exactly as TestInboxReadRacingAnotherMarkAll makes it:
// the two dismisses run on servers whose plans are forced apart (markAllOnPlan), so they reach the
// caller's rows in two orders, and both queue behind a row the test holds (raceBehindGate).
// If this test fails because it is brittle, delete it.
func TestDismissRacingAnotherDismissAndAMarkAll(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two dismisses", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := make([]string, 0, inboxReadRaceThreads)
	for index := range inboxReadRaceThreads {
		threads = append(threads, apitest.SeedUnreadThread(t, handler, comments, fmt.Sprintf("Racing %d?", index)))
	}
	byThreadID := markAllOnPlan(t, deps, storetest.IndexScan)
	byHeap := markAllOnPlan(t, deps, storetest.SequentialScan)
	for round := range apitest.RaceRounds {
		apitest.RestoreV2(t, handler, "alice", threadMarks(threads)...)
		unreadAgain(t, database, threads)
		gate, marks := raceGate(t, database, threads)
		if left := slices.DeleteFunc(slices.Clone(threads), func(thread string) bool { return slices.Contains(marks, thread) }); len(left) > 0 {
			testserver.DismissV2(t, handler, database, "alice", threadMarks(left)...)
		}
		mark := testserver.DatabaseNow(t, database.Pool)
		dismissing := apitest.SetThroughV2("dismissed_through", mark, nil)
		held := apitest.HoldGateThread(t, database, gate)
		first, second, queued := raceBehindGate(t, round, held,
			[2]string{"the dismiss in thread_id order", "the dismiss in heap order"},
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byThreadID, "alice", dismissing)
			},
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byHeap, "alice", dismissing)
			})
		if queued != 2 {
			t.Fatalf("round %d: %d dismisses queued on the gate row, want both of them", round, queued)
		}
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("round %d: the dismiss in thread_id order %d %s, the dismiss in heap order %d %s",
				round, first.Code, first.Body.String(), second.Code, second.Body.String())
		}
		if changed := apitest.MarksUpdatedV2(t, first) + apitest.MarksUpdatedV2(t, second); changed != len(marks) {
			t.Fatalf("round %d: the two dismisses changed %d threads between them, want %d",
				round, changed, len(marks))
		}
		dismissed := threadStates(t, database, "alice", marks)
		for _, thread := range marks {
			if at := dismissed[thread].dismissedAt; at == nil {
				t.Fatalf("round %d: thread %s is in the Inbox, want it dismissed", round, thread)
			}
			if unread := dismissed[thread].unread; unread {
				t.Fatalf("round %d: thread %s is unread, want a dismissal to mark it read", round, thread)
			}
		}
		apitest.RestoreV2(t, handler, "alice", threadMarks(threads)...)
		unreadAgain(t, database, threads)
		dismiss, all := apitest.Race(t, round,
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byThreadID, "alice", dismissing)
			},
			func() *httptest.ResponseRecorder {
				return apitest.PatchMarksV2(t, byHeap, "alice", apitest.SetThroughV2("read_through", mark, nil))
			})
		if dismiss.Code != http.StatusOK || all.Code != http.StatusOK {
			t.Fatalf("round %d: dismiss %d %s, mark-all %d %s",
				round, dismiss.Code, dismiss.Body.String(), all.Code, all.Body.String())
		}
		read := threadStates(t, database, "alice", threads)
		for _, thread := range threads {
			if unread := read[thread].unread; unread {
				t.Fatalf("round %d: thread %s is unread after both wrote, want it read", round, thread)
			}
		}
	}
}

func threadMarks(threads []string) []apitest.MarkedV2 {
	marked := make([]apitest.MarkedV2, 0, len(threads))
	for _, thread := range threads {
		marked = append(marked, apitest.ThreadV2(thread))
	}
	return marked
}

// A dismissal of a read thread leaves the Inbox's count where it was: state=unread answers the
// unread rows alone, dismissed or not, so the badge never moves on a dismiss of something read.
func TestDismissLeavesTheUnreadCountAsItWas(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	if marked := apitest.MarkThreadReadV2(t, handler, "alice", seed.Second, testserver.DatabaseNow(t, database.Pool)); marked.Code != http.StatusOK {
		t.Fatalf("read the thread: status=%d body=%s", marked.Code, marked.Body.String())
	}
	before := apitest.UnreadThreadsV2(t, handler, "alice")
	if slices.Contains(before, seed.Second) {
		t.Fatalf("state=unread = %#v, want the thread just read out of it", before)
	}

	if dismissed := testserver.DismissV2(t, handler, database, "alice", apitest.ThreadV2(seed.Second)); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the read thread", dismissed)
	}
	if after := apitest.UnreadThreadsV2(t, handler, "alice"); !slices.Equal(after, before) {
		t.Fatalf("state=unread = %#v after dismissing a read thread, want %#v", after, before)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.Second); at == nil {
		t.Fatalf("thread %s carries no dismissal mark", seed.Second)
	}
	if inbox := apitest.ThreadsInStateV2(t, handler, "alice", apiMoveInbox.MyRepliesStateInboxForTest); slices.Contains(inbox, seed.Second) {
		t.Fatalf("state=inbox = %#v, want the dismissed thread gone", inbox)
	}
}

// Another person's thread changes nothing and answers 0, as a read mark on a thread they never wrote
// in writes nothing. An id that no thread has is refused.
func TestDismissLeavesAThreadThatIsNotTheCallersAlone(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	apitest.GetMyThreadsV2(t, handler, "bob", "")
	if dismissed := testserver.DismissV2(t, handler, database, "bob", apitest.ThreadV2(seed.First)); dismissed != 0 {
		t.Fatalf("bob dismissed %d of alice's threads, want 0", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("alice's thread was dismissed at %s by bob's request", at)
	}
	const missing = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	response := apitest.PatchMarksV2(t, handler, "alice", testserver.DismissBodyV2(t, database, "alice", apitest.ThreadV2(missing)))
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"THREAD_NOT_FOUND"`) {
		t.Fatalf("dismissing an id no thread has: status=%d body=%s, want 404 THREAD_NOT_FOUND", response.Code, response.Body.String())
	}
}

// One event per project the dismissal moved rows in, naming no thread, and one per session whose
// agent thread it changed, exactly as the mark-all appends them.
func TestDismissAppendsOneEventPerProjectAndSession(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	agentStates := apitest.CountEvents(t, database, "user_agent_state.updated")

	through := apitest.SetThroughV2("dismissed_through", testserver.DatabaseNow(t, database.Pool), nil)
	if dismissed := heldMarksUpdated(t, handler, "alice", through); dismissed != 5 {
		t.Fatalf("dismissed = %d, want the four Reply threads and the Agent thread", dismissed)
	}
	if projects := markAllProjects(t, database); !slices.Equal(projects, []string{"OTHER", "TEST"}) {
		t.Fatalf("dismiss events = %#v, want one for each project it changed", projects)
	}
	if got := apitest.CountEvents(t, database, "user_agent_state.updated"); got != agentStates+1 {
		t.Fatalf("%d user_agent_state.updated events, want one for the session it touched", got-agentStates)
	}
	var payload model.UserThreadStateEventPayload
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where type = 'user_thread_state.updated' order by id desc limit 1
	`).Scan(&payload); err != nil {
		t.Fatalf("read the newest dismiss event: %v", err)
	}
	if payload.Login != "alice" || payload.ThreadID != "" {
		t.Fatalf("event payload = %#v, want the login alone, as a mark-all's event carries", payload)
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"user_thread_state.updated-writer.json", map[string]any{
		"login": "alice", "thread_id": payloadcases.Absent,
	})
}
