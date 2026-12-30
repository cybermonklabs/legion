//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheWritersOwnAnswerOrDeclineDismissesTheThreadAndTheirReplyKeepsIt(t *testing.T) {
	t.Parallel()
	f := testserver.NewOwnDismissFixture(t)
	t.Run("I1: every write into a thread is listed with the route that reaches it, only a person's own answer, review or decline dismisses, and their own reply keeps the thread", func(t *testing.T) {
		rows := testserver.OwnDismissInventory(f)
		for _, row := range rows {
			t.Run(row.Name, func(t *testing.T) {
				t.Logf("%s via %s (dismisses: %t, keeps: %t)", row.Site, row.Route, row.Dismisses, row.Keeps)
				if row.Drive == nil {
					if row.Reason == "" || row.Dismisses || row.Keeps {
						t.Fatal("an undriven site must say why it cannot be exercised as an own write")
					}
					t.Log(row.Reason)
					return
				}
				written := row.Drive(t)
				switch {
				case row.Dismisses:
					testserver.RequireOwnDismissal(t, f, written)
					requireOwnDismissalReceipt(t, f, written)
					written.Person = "bob"
				case row.Keeps:
					testserver.RequireOwnReplyKeeps(t, f, written)
				}
				testserver.RequireNoOwnDismissal(t, f, written)
			})
		}
	})
	t.Run("own reply after another raised the version keeps the thread, read", func(t *testing.T) {
		root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "When do we cut the branch?"}, "alice")
		apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Thursday.", "reply_to": root.ID}, "bob")
		before := apitest.ThreadRowWrites(t, f.Database, "alice", root.ID)
		if before.Version != 1 {
			t.Fatalf("alice's version after bob's reply = %d, want 1", before.Version)
		}
		apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Thursday it is.", "reply_to": root.ID}, "alice")
		testserver.RequireOwnReplyKeeps(t, f, apitest.OwnWrite{Person: "alice", RootID: root.ID})
		if after := apitest.ThreadRowWrites(t, f.Database, "alice", root.ID); after.Version != before.Version {
			t.Errorf("alice's own reply moved her version from %d to %d", before.Version, after.Version)
		}
	})
	t.Run("own reply under an Agent thread marks its replies read and keeps the row in the Inbox", func(t *testing.T) {
		requireOwnAgentReplyReadMarks(t, f)
	})
	t.Run("the next write by somebody else brings each thread back, and touches that thread alone", func(t *testing.T) {
		requireOwnDismissalClears(t)
	})
	t.Run("the census reads zero differences", func(t *testing.T) {
		apitest.RequireStoreCensusZero(t, f.Database, "after own answers, declines and replies")
	})
}

func TestNativeAnswerDismissalRejectsAnotherAsksReceipt(t *testing.T) {
	t.Parallel()
	f := testserver.NewOwnDismissFixture(t)
	earlier := f.Answer("v1")(t)
	answered := f.Answer("v1")(t)
	if earlier.RootID == answered.RootID || earlier.DismissalEvent == answered.DismissalEvent {
		t.Fatalf("the two answer writes must name distinct asks and events: earlier %+v, target %+v", earlier, answered)
	}
	requireOwnDismissalReceipt(t, f, answered)

	replacement := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+answered.RootID+"/answer", map[string]any{
		"selected": []string{"Hold"}, "expected_edited_at": nil, "expected_answer_at": answered.At,
	}, "alice")
	apitest.RequireOwnWriteStatus(t, replacement, http.StatusOK)
	replacementEvent := apitest.InboxDismissalEventsWritten(t, replacement, 1)[0]
	if replacementEvent == answered.DismissalEvent {
		t.Fatalf("the replacement reused the original receipt %d", replacementEvent)
	}
	answered.DismissalEvent = replacementEvent
	requireOwnDismissalReceipt(t, f, answered)

	apitest.SeedExec(t, f.Database, "point the dismissal at Alice's earlier answer on the same issue", `
		update user_threads set dismissal_event_id = $1
		where login = 'alice' and thread_id = $2`, earlier.DismissalEvent, answered.RootID)
	if dismissal, listed := apitest.InboxDismissalHistory(t, f.Handler, "alice")[answered.RootID]; !listed || dismissal != nil {
		t.Fatalf("dismissal with another ask's receipt %d = %+v (listed %v), want unknown provenance", earlier.DismissalEvent, dismissal, listed)
	}

	apitest.SeedExec(t, f.Database, "leave the dismissed ask without a receipt like a legacy mark", `
		update user_threads set dismissal_event_id = null
		where login = 'alice' and thread_id = $1`, answered.RootID)
	if dismissal, listed := apitest.InboxDismissalHistory(t, f.Handler, "alice")[answered.RootID]; !listed || dismissal != nil {
		t.Fatalf("dismissal without a receipt = %+v (listed %v), want unknown provenance", dismissal, listed)
	}
}

func requireOwnDismissalReceipt(t *testing.T, f *testserver.OwnDismissFixture, written apitest.OwnWrite) {
	t.Helper()
	dismissal := apitest.InboxDismissalHistory(t, f.Handler, written.Person)[written.RootID]
	if written.DismissalEvent <= 0 || dismissal == nil || dismissal.EventID != written.DismissalEvent || dismissal.Act != nil {
		t.Errorf("%s's native dismissal of %s = %+v, want receipt %d with no delegation", written.Person, written.RootID, dismissal, written.DismissalEvent)
	}
}

func requireOwnAgentReplyReadMarks(t *testing.T, f *testserver.OwnDismissFixture) {
	t.Helper()
	root, first := apitest.AgentThread(t, f.Handler, "btw", "Can you check the release?", "Checking now.")
	followed := apitest.ReplyTo(t, f.Handler, root.ID, "The release is green.")
	apitest.RequireOwnWriteStatus(t, followed, http.StatusCreated)
	second := apitest.DecodeBody[model.Message](t, followed)
	otherRoot, otherReply := apitest.AgentThread(t, f.Handler, "btw", "Can you check the canary too?", "Still checking.")
	state := func() core.UserAgentStateForTest {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice")
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		return apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, response)["s1"]
	}
	before := state()
	if before.ReadThrough != nil || before.UnreadReplies < 3 {
		t.Fatalf("before alice's reply s1 has state %#v, want both threads unread and no session read mark", before)
	}
	inbox := apitest.GetMyReplies(t, f.Handler, "alice", "?kind=agent&state=inbox")
	if row := apitest.ReplyRow(t, inbox, root.ID); row.UnreadCount != 2 || !row.Unread {
		t.Fatalf("before alice's reply her Agent row is %#v, want two unread replies", row)
	}

	reply := apitest.OwnDismissAgentReplyAt(t, f.Handler, "/api/v1/agents/s1/messages", first.ID, "Thanks for both updates.", "")
	testserver.RequireOwnReplyKeeps(t, f, apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true})
	var marked []string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select array_agg(reply_id::text order by reply_id) from user_agent_reply_read
		where login = 'alice' and session_id = 's1' and reply_id = any($1::uuid[])
	`, []string{first.ID, second.ID, otherReply.ID, reply.ID}).Scan(&marked); err != nil {
		t.Fatalf("read the per-reply marks: %v", err)
	}
	want := []string{first.ID, second.ID}
	slices.Sort(want)
	if !slices.Equal(marked, want) {
		t.Errorf("per-reply marks = %v, want %v (both session replies under %s)", marked, want, root.ID)
	}
	if after := state(); after.ReadThrough != nil || after.UnreadReplies != before.UnreadReplies-2 {
		t.Errorf("s1's state after the reply is %#v, want %d unread and no session read mark", after, before.UnreadReplies-2)
	}
	for _, check := range []struct {
		root   string
		unread bool
	}{{root.ID, false}, {otherRoot.ID, true}} {
		if testserver.WindowEntry(t, f.Handler, "alice", "s1", check.root).Unread != check.unread {
			t.Errorf("Agents page does not show thread %s with unread=%t", check.root, check.unread)
		}
	}
}

func requireOwnDismissalClears(t *testing.T) {
	t.Helper()
	f := testserver.NewOwnDismissFixture(t)
	ask := f.CreateAsk(t, "bob", "v1")
	apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Do we keep the flag?", "ask_id": ask.ID}, "alice")
	apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "One release more.", "ask_id": ask.ID}, "carol")
	f.RequireInboxThread(t, ask.ID)
	apitest.AnswerAskForChange(t, f.Handler, ask.ID, "alice", "Ship", nil)
	testserver.RequireOwnDismissal(t, f, f.AnsweredWrite(t, ask.ID))
	if changed := testserver.DismissRows(t, f.Handler, f.Database, "carol", api.InboxDismissReplyPrefixForTest+ask.ID); changed != 1 {
		t.Fatalf("carol's dismissal changed %d threads, want 1", changed)
	}
	root, _ := apitest.AgentThread(t, f.Handler, "btw", "Can you look at the build?", "Looking now.")
	f.RequireInboxThread(t, root.ID)
	if changed := testserver.DismissRows(t, f.Handler, f.Database, "alice", api.InboxDismissAgentPrefixForTest+root.ID); changed != 1 {
		t.Fatalf("alice's dismissal of her Agent row changed %d threads, want 1", changed)
	}
	agent := apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
	agentMark := apitest.ProjectedDismissal(t, f.Database, agent)
	if agentMark == nil {
		t.Fatalf("alice's Dismiss left her Agent row %s without a mark", root.ID)
	}

	const otherThreads = 1000
	shape := &apitest.DismissedScaleShape{Handler: f.Handler, Database: f.Database, Issue: f.Issue}
	apitest.DismissedScaleCommentPairs(t, shape, apitest.DismissedScalePileLabel, otherThreads, apitest.DismissedScalePileAge)
	apitest.MarkDismissedScaleThreads(t, shape, otherThreads)
	readOtherDismissals := func() []string {
		return apitest.DismissedScaleStrings(t, shape, `
			select concat(login, ':', id, ':', dismissed_at, ':', written_by) from (
				select login, thread_id as id, dismissed_at, xmin::text as written_by from user_threads
				where dismissed_at is not null and thread_id <> $1
				union all
				select login, message_id, dismissed_at, xmin::text from user_agent_thread_dismissed
				where message_id <> $2
			) marks order by login, id
		`, ask.ID, root.ID)
	}
	otherBefore := readOtherDismissals()
	if len(otherBefore) != otherThreads {
		t.Fatalf("the seed marked %d other threads, want %d", len(otherBefore), otherThreads)
	}
	aliceVersion := apitest.ThreadRowWrites(t, f.Database, "alice", ask.ID).Version
	carolVersion := apitest.ThreadRowWrites(t, f.Database, "carol", ask.ID).Version
	apitest.SessionComment(t, f.Handler, "/api/v1/issues/"+f.Issue+"/comments",
		map[string]any{"body": "The flag stays one release.", "ask_id": ask.ID})
	for _, check := range []struct {
		login   string
		version int64
	}{{"alice", aliceVersion}, {"carol", carolVersion}} {
		testserver.RequireOwnDismissalCleared(t, f, apitest.OwnWrite{Person: check.login, RootID: ask.ID})
		if version := apitest.ThreadRowWrites(t, f.Database, check.login, ask.ID).Version; version != check.version+1 {
			t.Errorf("%s's version after the session's reply = %d, want %d", check.login, version, check.version+1)
		}
	}
	if mark := apitest.ProjectedDismissal(t, f.Database, agent); mark == nil || !mark.Equal(*agentMark) {
		t.Errorf("the session's comment moved the unrelated Agent mark from %s to %v", *agentMark, mark)
	}
	apitest.RequireOwnWriteStatus(t, apitest.ReplyTo(t, f.Handler, root.ID, "Still green."), http.StatusCreated)
	testserver.RequireOwnDismissalCleared(t, f, agent)
	if after := readOtherDismissals(); !slices.Equal(after, otherBefore) {
		t.Errorf("the other dismissals changed after both returns (before %d, after %d)", len(otherBefore), len(after))
	}
}

func TestAnOwnWriteOnAThreadTheInboxDoesNotListWritesNoDismissal(t *testing.T) {
	t.Parallel()
	f := testserver.NewOwnDismissFixture(t)
	path := "/api/v1/issues/" + f.Issue + "/comments"
	for _, test := range []struct {
		name string
		own  func(*testing.T) (rootID, commentsPath, replyField string)
	}{
		{"answer", func(t *testing.T) (string, string, string) {
			ask := f.CreateAsk(t, "bob", "v1")
			apitest.AnswerAskForChange(t, f.Handler, ask.ID, "alice", "Ship", nil)
			return ask.ID, path, "ask_id"
		}},
		{"approval review", func(t *testing.T) (string, string, string) {
			issue := apitest.CreateInteractionIssue(t, f.Handler, "OWNH", "An approval without replies", "A spec")
			apitest.AssignIssue(t, f.Handler, issue.Key, "bob")
			ask := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID)
			apitest.ReviewDocument(t, f.Handler, issue.PrimaryArtifactID, "alice", "approved", "")
			f.AnsweredWrite(t, ask.ID)
			return ask.ID, "/api/v1/issues/" + issue.Key + "/comments", "ask_id"
		}},
		{"first reply to someone else's comment", func(t *testing.T) (string, string, string) {
			root := apitest.OwnDismissComment(t, f.Handler, path, map[string]any{"body": "Can it ship?"}, "bob")
			apitest.OwnDismissComment(t, f.Handler, path, map[string]any{"body": "It can.", "reply_to": root.ID}, "alice")
			return root.ID, path, "reply_to"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, comments, replyField := test.own(t)
			written := apitest.OwnWrite{Person: "alice", RootID: root}
			testserver.RequireNoOwnDismissal(t, f, written)
			if slices.Contains(apitest.ThreadsInState(t, f.Handler, "alice", api.MyRepliesStateInboxForTest), root) {
				t.Errorf("alice's Inbox lists %s before someone else replied", root)
			}
			apitest.OwnDismissComment(t, f.Handler, comments, map[string]any{"body": "Thanks.", replyField: root}, "bob")
			testserver.RequireOwnDismissalCleared(t, f, written)
		})
	}
}
