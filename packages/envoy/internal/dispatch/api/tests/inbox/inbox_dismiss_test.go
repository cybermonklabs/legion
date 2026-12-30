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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// One request dismisses exactly the threads it names, of both kinds, and takes them out of the
// Inbox list while leaving every other thread where it was. A dismissed thread is read as well, so
// it counts as unread nowhere, and the Dismissed view lists it; restore puts it back.
func TestDismissTakesTheNamedThreadsOutOfTheInbox(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database

	dismissed := testserver.DismissRows(t, handler, database, "alice",
		api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent)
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

	inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest)
	left := []string{seed.Second, seed.Other, seed.Document}
	slices.Sort(left)
	if !slices.Equal(inbox, left) {
		t.Fatalf("state=inbox = %#v, want every thread the request left alone", inbox)
	}
	away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest)
	want := []string{seed.First, seed.Agent}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the two threads dismissed", away)
	}
	if unread := apitest.UnreadThreads(t, handler, "alice"); slices.Contains(unread, seed.First) || slices.Contains(unread, seed.Agent) {
		t.Fatalf("state=unread = %#v, want neither dismissed thread", unread)
	}
	events := apitest.CountEvents(t, database, "user_thread_state.updated") + apitest.CountEvents(t, database, "user_agent_state.updated")
	if again := testserver.DismissRows(t, handler, database, "alice",
		api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent); again != 0 {
		t.Fatalf("the second dismiss changed %d, want 0", again)
	}
	after := apitest.CountEvents(t, database, "user_thread_state.updated") + apitest.CountEvents(t, database, "user_agent_state.updated")
	if after != events {
		t.Fatalf("a dismiss that changed nothing appended %d events, want none", after-events)
	}

	if restored := apitest.RestoreRows(t, handler, "alice",
		api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent); restored != 2 {
		t.Fatalf("restored = %d, want both threads", restored)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("thread %s still carries the mark %s after a restore", seed.First, at)
	}
	back := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest)
	slices.Sort(back)
	everything := []string{seed.First, seed.Second, seed.Other, seed.Document, seed.Agent}
	slices.Sort(everything)
	if !slices.Equal(back, everything) {
		t.Fatalf("state=inbox = %#v after the restore, want every thread", back)
	}
	if away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v after the restore, want nothing", away)
	}
}

func TestDismissedHistoryNamesTheEventThatDismissedEachThread(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	token := apitest.MintPersonalToken(t, handler, "alice", "proxy", []string{model.ScopePerson, model.ScopeApprove})
	const path = "/api/v1/me/inbox/dismiss?session=s1"
	reply, agent := api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent
	direct := api.InboxDismissReplyPrefixForTest + seed.Second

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
		key := api.InboxDismissReplyPrefixForTest + thread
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
// whose newest reply is at or before dismiss_through: a thread written in since stays in the Inbox.
// restore with the same filters puts back the ones dismissed at or before the mark.
func TestDismissTakesWhatTheFiltersMatchThroughTheMark(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	later := apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+seed.SecondIssue+"/comments", "Written after?")

	if dismissed := apitest.DismissThrough(t, handler, "alice", seed.Cutoff, map[string]any{"project": []string{"TEST"}}); dismissed != 3 {
		t.Fatalf("dismissed = %d, want TEST's two issue threads and its document thread", dismissed)
	}
	away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest)
	want := []string{seed.First, seed.Second, seed.Document}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the project's three threads", away)
	}
	inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest)
	left := []string{seed.Other, seed.Agent, later}
	slices.Sort(left)
	if !slices.Equal(inbox, left) {
		t.Fatalf("state=inbox = %#v, want the other project's thread, the Agent thread and the one written in since", inbox)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", later); at != nil {
		t.Fatalf("the thread written in after the mark was dismissed at %s", at)
	}

	if dismissed := apitest.DismissThrough(t, handler, "alice", testserver.DatabaseNow(t, database.Pool), nil); dismissed != 3 {
		t.Fatalf("dismissed = %d, want the three threads left in the Inbox", dismissed)
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); len(inbox) != 0 {
		t.Fatalf("state=inbox = %#v, want nothing left in it", inbox)
	}

	response := apitest.PostInboxDismiss(t, handler, "alice", map[string]any{
		"dismiss_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
		"project":         []string{"TEST"},
		"restore":         true,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("restore TEST: status=%d body=%s", response.Code, response.Body.String())
	}
	if restored := apitest.DismissedBy(t, response); restored != 4 {
		t.Fatalf("restored = %d, want TEST's four threads", restored)
	}
	back := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest)
	slices.Sort(back)
	want = []string{seed.First, seed.Second, seed.Document, later}
	slices.Sort(want)
	if !slices.Equal(back, want) {
		t.Fatalf("state=inbox = %#v, want TEST's four threads back", back)
	}
	away = apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest)
	want = []string{seed.Other, seed.Agent}
	slices.Sort(want)
	if !slices.Equal(away, want) {
		t.Fatalf("state=dismissed = %#v, want the threads TEST's filter never named", away)
	}

	unfiltered := apitest.PostInboxDismiss(t, handler, "alice", map[string]any{
		"dismiss_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
		"restore":         true,
	})
	if unfiltered.Code != http.StatusOK {
		t.Fatalf("restore everything: status=%d body=%s", unfiltered.Code, unfiltered.Body.String())
	}
	if restored := apitest.DismissedBy(t, unfiltered); restored != 2 {
		t.Fatalf("restored = %d, want the other project's thread and the Agent thread", restored)
	}
	if away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); len(away) != 0 {
		t.Fatalf("state=dismissed = %#v, want nothing dismissed", away)
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); len(inbox) != 6 {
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

	if dismissed := testserver.DismissRows(t, handler, database, "alice",
		api.InboxDismissReplyPrefixForTest+seed.First, api.InboxDismissAgentPrefixForTest+seed.Agent); dismissed != 2 {
		t.Fatalf("dismissed = %d, want both threads", dismissed)
	}

	apitest.CreateThreadComment(t, handler, seed.FirstIssue, map[string]any{"body": "Still mine.", "reply_to": seed.First}, "alice")
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at == nil {
		t.Fatalf("thread %s came back on the caller's own reply", seed.First)
	}
	if away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); !slices.Contains(away, seed.First) {
		t.Fatalf("state=dismissed = %#v, want the thread the caller replied in still there", away)
	}

	apitest.SessionComment(t, handler, comments, map[string]any{"body": "One more thing.", "reply_to": seed.First})
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("thread %s still carries the mark %s after somebody else wrote in it", seed.First, at)
	}
	if _, unread := apitest.ThreadMark(t, database, "alice", seed.First); !unread {
		t.Fatalf("thread %s came back read, want it unread", seed.First)
	}
	if unread := apitest.UnreadThreads(t, handler, "alice"); !slices.Contains(unread, seed.First) {
		t.Fatalf("state=unread = %#v, want the thread that came back", unread)
	}

	replied := apitest.ReplyTo(t, handler, seed.Agent, "And another thing.")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); !slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread back", inbox)
	}
	if away := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateDismissedForTest); slices.Contains(away, seed.Agent) {
		t.Fatalf("state=dismissed = %#v, want the agent thread gone from it", away)
	}
	if unread := apitest.UnreadThreads(t, handler, "alice"); !slices.Contains(unread, seed.Agent) {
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
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Should we ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice asks: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "bob", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("bob's answer is missing")
	}
	row := api.InboxDismissReplyPrefixForTest + ask.ID
	body := testserver.DismissBody(t, database, "alice", []string{row})
	drawn := apitest.ThreadRowWrites(t, database, "alice", ask.ID)
	if drawn.LastReply != ask.ID {
		t.Fatalf("last_reply_id = %q, want the ask's own id %s, which 0096 passes as the answer's write",
			drawn.LastReply, ask.ID)
	}

	answeredAt := core.TimestampValueForTest(first.Answer.At)
	apitest.AnswerAskForChange(t, handler, ask.ID, "bob", "Hold", &answeredAt)
	changed := apitest.ThreadRowWrites(t, database, "alice", ask.ID)
	if changed.LastReply != drawn.LastReply {
		t.Fatalf("last_reply_id %q after the change, want the %q it already held: this row is about the write that moves no id",
			changed.LastReply, drawn.LastReply)
	}
	if changed.Version == drawn.Version {
		t.Fatalf("version %d after a changed answer, want it moved off the %d the page drew",
			changed.Version, drawn.Version)
	}

	response := apitest.PostInboxDismiss(t, handler, "alice", body)
	if response.Code != http.StatusOK {
		t.Fatalf("the dismiss answered %d %s", response.Code, response.Body.String())
	}
	if dismissed := apitest.DismissedBy(t, response); dismissed != 0 {
		t.Fatalf("dismissed = %d, want none: the answer the page drew is not the answer the thread holds", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", ask.ID); at != nil {
		t.Fatalf("the ask's thread was dismissed at %s, over an answer nobody has read", at)
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); !slices.Contains(inbox, ask.ID) {
		t.Fatalf("state=inbox = %#v, want the ask's thread still in it", inbox)
	}
	if unread := apitest.UnreadThreads(t, handler, "alice"); !slices.Contains(unread, ask.ID) {
		t.Fatalf("state=unread = %#v, want the ask's thread unread", unread)
	}
	if dismissed := testserver.DismissRows(t, handler, database, "alice", row); dismissed != 1 {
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
	row := api.InboxDismissAgentPrefixForTest + seed.Agent
	body := testserver.DismissBody(t, database, "alice", []string{row})

	replied := apitest.ReplyTo(t, handler, seed.Agent, "And another thing.")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the agent thread: status=%d body=%s", replied.Code, replied.Body.String())
	}
	read := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
		"read_through": testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano),
	}, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("alice reads the conversation: status=%d body=%s", read.Code, read.Body.String())
	}
	drawn, _ := body["seen_replies"].(map[string]any)[row].(map[string]any)
	landed, _ := testserver.SeenRepliesOf(t, database, "alice", []string{row})[row].(map[string]any)
	if unread, _ := landed["unread_replies"].([]string); len(unread) != 0 {
		t.Fatalf("the thread holds %v unread, want none: this row is about what the drawn-unread clause lets through", unread)
	}
	if drawn["newest_reply"] == landed["newest_reply"] {
		t.Fatalf("the thread's newest reply is still the %v the page drew, so the press carries nothing stale", drawn["newest_reply"])
	}

	dismissChangedNothing(t, apitest.PostInboxDismiss(t, handler, "alice", body),
		"the thread's newest reply is not the one the page drew")
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at != nil {
		t.Fatalf("the agent thread was dismissed at %s, over a reply the page never drew", at)
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); !slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want the agent thread still in it", inbox)
	}
	if dismissed := testserver.DismissRows(t, handler, database, "alice", row); dismissed != 1 {
		t.Fatalf("a press from a page that drew the reply changed %d, want the agent thread", dismissed)
	}
}

// Every refusal, by status and code. The route's own, which say nothing of what the page drew:
// an Ask row's id, which the Inbox draws no Dismiss on, a row id of neither shape, an id that is
// not a uuid, the two forms together, a missing or unreadable dismiss_through where the filters
// are used, a narrowing the list itself refuses, and a session, for whom the Inbox is nobody's.
//
// Then the seven seen_replies answers, what a named dismissal carries for every row it names,
// with a row here for every shape each is refused in (readInboxDismissSeen and dismissInbox):
// a row threads names and seen_replies leaves out, which is also what a client written before
// the page's draw was asked for sends; an entry for a row threads does not name, which is a page
// asking about a row it did not ask to dismiss; a reply: entry that is not that row's one
// version; an agent: entry that is not the newest_reply and unread_replies the page drew - each
// of those two refused where the entry or one of its values is of the wrong type, where the
// row's own field is left out, and where the other kind's field is carried in its place, which
// leaves the entry's own field out as well (a member beside its own fields is ignored instead:
// TestDismissIgnoresAMemberANewerPageAdds); an id that is not a uuid; and the map on a restore,
// which checks nothing, or beside the filters, where the server draws the rows itself.
func TestDismissRefusesWhatItCannotChange(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Add(-time.Hour))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	thread := "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	root := "0a4f4b0c-2c3b-4f6a-9b6a-7a1f0d2e5c48"
	other := "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	drawnReply := "b1e9c0d2-5f84-4a3e-9c21-6d7f8e9a0b13"
	replyRow := api.InboxDismissReplyPrefixForTest + thread
	agentRow := api.InboxDismissAgentPrefixForTest + root
	replyDrawn := map[string]any{"version": 3}
	agentDrawn := map[string]any{"newest_reply": drawnReply, "unread_replies": []string{drawnReply}}
	named := func(row string, entry any) map[string]any {
		return map[string]any{"threads": []string{row}, "seen_replies": map[string]any{row: entry}}
	}
	now := fake.Now().UTC().Format(time.RFC3339Nano)
	for name, refusal := range map[string]struct {
		body map[string]any
		code string
	}{
		"an ask row":             {map[string]any{"threads": []string{api.InboxDismissAskPrefixForTest + thread}}, "INVALID_QUERY"},
		"no prefix":              {map[string]any{"threads": []string{thread}}, "INVALID_QUERY"},
		"another prefix":         {map[string]any{"threads": []string{"comment:" + thread}}, "INVALID_QUERY"},
		"not a uuid":             {map[string]any{"threads": []string{api.InboxDismissReplyPrefixForTest + "not-a-uuid"}}, "INVALID_QUERY"},
		"threads with a mark":    {map[string]any{"threads": []string{replyRow}, "dismiss_through": now}, "INVALID_QUERY"},
		"threads with a filter":  {map[string]any{"threads": []string{replyRow}, "issue": issue.Key}, "INVALID_QUERY"},
		"no mark":                {map[string]any{}, "INVALID_STATE"},
		"no mark with filters":   {map[string]any{"project": []string{"TEST"}}, "INVALID_STATE"},
		"unreadable mark":        {map[string]any{"dismiss_through": "yesterday"}, "INVALID_STATE"},
		"mark ahead":             {map[string]any{"dismiss_through": fake.Now().Add(time.Minute + time.Second).UTC().Format(time.RFC3339Nano)}, "INVALID_STATE"},
		"both owners":            {map[string]any{"dismiss_through": now, "issue": issue.Key, "artifact": thread}, "INVALID_QUERY"},
		"unknown kind":           {map[string]any{"dismiss_through": now, "kind": []string{"ask"}}, "INVALID_QUERY"},
		"unknown priority":       {map[string]any{"dismiss_through": now, "priority": []string{"P9"}}, "INVALID_QUERY"},
		"unreadable owner":       {map[string]any{"dismiss_through": now, "artifact": "not-a-uuid"}, "INVALID_QUERY"},
		"no seen_replies at all": {map[string]any{"threads": []string{replyRow}}, "INVALID_QUERY"},
		"a named row left out": {map[string]any{"threads": []string{replyRow, agentRow},
			"seen_replies": map[string]any{agentRow: agentDrawn}}, "INVALID_QUERY"},
		"an entry for a row threads does not name": {map[string]any{"threads": []string{replyRow},
			"seen_replies": map[string]any{api.InboxDismissReplyPrefixForTest + other: replyDrawn}}, "INVALID_QUERY"},
		"an entry keyed by no row id": {map[string]any{"threads": []string{replyRow},
			"seen_replies": map[string]any{"comment:" + thread: replyDrawn}}, "INVALID_QUERY"},
		"a reply entry that is not an object": {named(replyRow, 3), "INVALID_QUERY"},
		"a reply version of the wrong type":   {named(replyRow, map[string]any{"version": "3"}), "INVALID_QUERY"},
		"a reply entry with no version":       {named(replyRow, map[string]any{}), "INVALID_QUERY"},
		"a reply version below zero":          {named(replyRow, map[string]any{"version": -1}), "INVALID_QUERY"},
		"a reply entry that is an agent entry": {named(replyRow,
			map[string]any{"newest_reply": drawnReply, "unread_replies": []string{drawnReply}}), "INVALID_QUERY"},
		"an agent entry that is not an object": {named(agentRow, []any{drawnReply}), "INVALID_QUERY"},
		"an agent newest_reply of the wrong type": {named(agentRow,
			map[string]any{"newest_reply": 3, "unread_replies": []string{}}), "INVALID_QUERY"},
		"an agent unread_replies of the wrong type": {named(agentRow,
			map[string]any{"newest_reply": drawnReply, "unread_replies": drawnReply}), "INVALID_QUERY"},
		"an agent entry with no newest_reply": {named(agentRow,
			map[string]any{"unread_replies": []string{drawnReply}}), "INVALID_QUERY"},
		"an agent entry with no unread_replies": {named(agentRow,
			map[string]any{"newest_reply": drawnReply}), "INVALID_QUERY"},
		"an agent entry that is a reply entry": {named(agentRow,
			map[string]any{"version": 3}), "INVALID_QUERY"},
		"a newest_reply that is not a reply id": {named(agentRow,
			map[string]any{"newest_reply": "not-a-uuid", "unread_replies": []string{}}), "INVALID_QUERY"},
		"an unread_replies holding what is not a reply id": {named(agentRow,
			map[string]any{"newest_reply": drawnReply, "unread_replies": []string{"not-a-uuid"}}), "INVALID_QUERY"},
		"seen_replies on a restore": {map[string]any{"threads": []string{replyRow}, "restore": true,
			"seen_replies": map[string]any{replyRow: replyDrawn}}, "INVALID_QUERY"},
		"seen_replies under the filters": {map[string]any{"dismiss_through": now, "project": []string{"TEST"},
			"seen_replies": map[string]any{replyRow: replyDrawn}}, "INVALID_QUERY"},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.PostInboxDismiss(t, handler, "alice", refusal.body)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refusal.code+`"`) {
				t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), refusal.code)
			}
		})
	}
	bearer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/me/inbox/dismiss",
		map[string]any{"threads": []string{replyRow}})
	if bearer.Code != http.StatusForbidden {
		t.Fatalf("a session's dismiss: status=%d body=%s, want 403", bearer.Code, bearer.Body.String())
	}
}

// A page of a newer build may carry a member of its own in what it drew, and a release rolls
// with that page's requests reaching this build, so a member a seen_replies entry's shape does
// not declare is ignored, as the body around it ignores one (readInboxDismissSeenEntry, and
// docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once"). Both kinds of row here carry
// such a member, and the dismissal lands on what this build read of each entry.
func TestDismissIgnoresAMemberANewerPageAdds(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	rows := []string{api.InboxDismissReplyPrefixForTest + seed.First, api.InboxDismissAgentPrefixForTest + seed.Agent}
	body := testserver.DismissBody(t, database, "alice", rows)
	drawn, _ := body["seen_replies"].(map[string]any)
	for _, row := range rows {
		entry, isObject := drawn[row].(map[string]any)
		if !isObject {
			t.Fatalf("the page drew %#v in %s, want the object its kind takes", drawn[row], row)
		}
		entry["drawn_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	response := apitest.PostInboxDismiss(t, handler, "alice", body)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want the dismissal taken with a member this build does not"+
			" declare in each entry", response.Code, response.Body.String())
	}
	if dismissed := apitest.DismissedBy(t, response); dismissed != 2 {
		t.Fatalf("dismissed = %d, want the Reply thread and the Agent thread", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at == nil {
		t.Fatalf("thread %s carries no dismissal mark", seed.First)
	}
	if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at == nil {
		t.Fatal("the agent thread carries no dismissal mark")
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); slices.Contains(inbox, seed.First) ||
		slices.Contains(inbox, seed.Agent) {
		t.Fatalf("state=inbox = %#v, want neither dismissed thread", inbox)
	}
}

// The Dismissed view reads newest dismissal first, a page at a time from the cursor the page before
// it answered, and its own paging alone: limit and offset are refused there, as a cursor is refused
// under every other state.
func TestDismissedPagesFromItsCursor(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Dismissed order", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := []string{}
	for index := range 3 {
		thread := apitest.SeedUnreadThread(t, handler, comments, fmt.Sprintf("Dismissed %d?", index))
		if dismissed := testserver.DismissRows(t, handler, database, "alice", api.InboxDismissReplyPrefixForTest+thread); dismissed != 1 {
			t.Fatalf("dismiss %s: changed %d, want 1", thread, dismissed)
		}
		threads = append(threads, thread)
	}

	page := apitest.GetMyReplies(t, handler, "alice", "?state=dismissed")
	if page.Total != 3 || len(page.Rows) != 3 || page.Limit != api.MyRepliesDismissedPageForTest {
		t.Fatalf("dismissed page = %#v, want the three threads at a page of %d", page, api.MyRepliesDismissedPageForTest)
	}
	for index, row := range page.Rows {
		if row.ThreadID != threads[len(threads)-1-index] {
			t.Fatalf("row %d = %s, want %s: newest dismissal first", index, row.ThreadID, threads[len(threads)-1-index])
		}
		if row.DismissedAt == nil {
			t.Fatalf("row %d carries no dismissal mark: %#v", index, row)
		}
	}
	if page.NextCursor != "" {
		t.Fatalf("next_cursor = %q on a page that did not fill", page.NextCursor)
	}
	from := api.MyRepliesCursorOfForTest(page.Rows[0])
	next := apitest.GetMyReplies(t, handler, "alice", "?state=dismissed&cursor="+from)
	if len(next.Rows) != 2 || next.Rows[0].ThreadID != threads[1] {
		t.Fatalf("page from the cursor = %#v, want the two older dismissals", next.Rows)
	}

	for query, code := range map[string]string{
		"?state=dismissed&limit=1":    "INVALID_QUERY",
		"?state=dismissed&offset=1":   "INVALID_QUERY",
		"?state=dismissed&cursor=x":   "INVALID_QUERY",
		"?state=inbox&cursor=" + from: "INVALID_QUERY",
		"?cursor=" + from:             "INVALID_QUERY",
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("%s: status=%d body=%s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

// Two dismisses by one person and a Mark all read beside them, over the same threads, at once: two
// tabs, two devices, or a bulk dismiss racing the button. All three move the same user_threads rows
// and all three append under the same project, so the rows and the project are all that can order
// them - which is the lock order markInboxReadThreads writes down, taken by this route too. The
// crossing is made rather than waited for, exactly as TestInboxReadRacingAnotherMarkAll makes it:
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
		apitest.RestoreRows(t, handler, "alice", dismissRowIDs(threads)...)
		unreadAgain(t, database, threads)
		gate, marks := raceGate(t, database, threads)
		mark := testserver.DatabaseNow(t, database.Pool)
		dismissing := testserver.DismissBody(t, database, "alice", dismissRowIDs(marks))
		held := apitest.HoldGateThread(t, database, gate)
		first, second, queued := raceBehindGate(t, round, held,
			[2]string{"the dismiss in thread_id order", "the dismiss in heap order"},
			func() *httptest.ResponseRecorder {
				return apitest.PostInboxDismiss(t, byThreadID, "alice", dismissing)
			},
			func() *httptest.ResponseRecorder {
				return apitest.PostInboxDismiss(t, byHeap, "alice", dismissing)
			})
		if queued != 2 {
			t.Fatalf("round %d: %d dismisses queued on the gate row, want both of them", round, queued)
		}
		if first.Code != http.StatusOK || second.Code != http.StatusOK {
			t.Fatalf("round %d: the dismiss in thread_id order %d %s, the dismiss in heap order %d %s",
				round, first.Code, first.Body.String(), second.Code, second.Body.String())
		}
		if changed := apitest.DismissedBy(t, first) + apitest.DismissedBy(t, second); changed != len(marks) {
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
		apitest.RestoreRows(t, handler, "alice", dismissRowIDs(threads)...)
		unreadAgain(t, database, threads)
		everything := testserver.DismissBody(t, database, "alice", dismissRowIDs(threads))
		dismiss, all := apitest.Race(t, round,
			func() *httptest.ResponseRecorder {
				return apitest.PostInboxDismiss(t, byThreadID, "alice", everything)
			},
			func() *httptest.ResponseRecorder {
				return apitest.PostInboxRead(t, byHeap, "alice", map[string]any{
					"read_through": mark.UTC().Format(time.RFC3339Nano),
				})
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

func dismissRowIDs(threads []string) []string {
	rows := make([]string, 0, len(threads))
	for _, thread := range threads {
		rows = append(rows, api.InboxDismissReplyPrefixForTest+thread)
	}
	return rows
}

// A dismissal of a read thread leaves the Inbox's count where it was: state=unread answers the
// unread rows alone, dismissed or not, so the badge never moves on a dismiss of something read.
func TestDismissLeavesTheUnreadCountAsItWas(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	if marked := apitest.MarkThreadRead(t, handler, "alice", seed.Second, testserver.DatabaseNow(t, database.Pool)); marked.Code != http.StatusNoContent {
		t.Fatalf("read the thread: status=%d body=%s", marked.Code, marked.Body.String())
	}
	before := apitest.UnreadThreads(t, handler, "alice")
	if slices.Contains(before, seed.Second) {
		t.Fatalf("state=unread = %#v, want the thread just read out of it", before)
	}

	if dismissed := testserver.DismissRows(t, handler, database, "alice", api.InboxDismissReplyPrefixForTest+seed.Second); dismissed != 1 {
		t.Fatalf("dismissed = %d, want the read thread", dismissed)
	}
	if after := apitest.UnreadThreads(t, handler, "alice"); !slices.Equal(after, before) {
		t.Fatalf("state=unread = %#v after dismissing a read thread, want %#v", after, before)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.Second); at == nil {
		t.Fatalf("thread %s carries no dismissal mark", seed.Second)
	}
	if inbox := apitest.ThreadsInState(t, handler, "alice", api.MyRepliesStateInboxForTest); slices.Contains(inbox, seed.Second) {
		t.Fatalf("state=inbox = %#v, want the dismissed thread gone", inbox)
	}
}

// A row the caller has nothing of - another person's thread, or an id no thread carries - changes
// nothing and answers 0, as a read mark on a thread they never wrote in writes nothing.
func TestDismissLeavesAThreadThatIsNotTheCallersAlone(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	apitest.GetMyReplies(t, handler, "bob", "")
	if dismissed := testserver.DismissRows(t, handler, database, "bob", api.InboxDismissReplyPrefixForTest+seed.First); dismissed != 0 {
		t.Fatalf("bob dismissed %d of alice's threads, want 0", dismissed)
	}
	if at := apitest.ThreadDismissal(t, database, "alice", seed.First); at != nil {
		t.Fatalf("alice's thread was dismissed at %s by bob's request", at)
	}
	if dismissed := testserver.DismissRows(t, handler, database, "alice",
		api.InboxDismissReplyPrefixForTest+"7c9e6679-7425-40de-944b-e07fc1f90ae7"); dismissed != 0 {
		t.Fatalf("dismissing an id no thread carries changed %d, want 0", dismissed)
	}
}

// One event per project the dismissal moved rows in, naming no thread, and one per session whose
// agent thread it changed, exactly as the mark-all appends them.
func TestDismissAppendsOneEventPerProjectAndSession(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	agentStates := apitest.CountEvents(t, database, "user_agent_state.updated")

	if dismissed := apitest.DismissThrough(t, handler, "alice", testserver.DatabaseNow(t, database.Pool), nil); dismissed != 5 {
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
}
