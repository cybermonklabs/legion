//go:build testhooks

package inbox_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDoneReadsEachMuteFromTheRepliesListAndTheMarks(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxMute(t)
	handler, database := seed.Handler, seed.Database
	if got := testserver.DismissRows(t, handler, database, "alice", "reply:"+seed.Second); got != 1 {
		t.Fatalf("ordinary Dismiss changed %d rows, want 1", got)
	}
	apitest.RequireMuteCount(t, handler, "alice",
		testserver.DismissBody(t, database, "alice", []string{"reply:" + seed.First, "agent:" + seed.Agent}), 2)

	done := apitest.GetMyReplies(t, handler, "alice", "?state=dismissed&kind=reply,agent")
	muted := map[string]bool{}
	for _, row := range done.Rows {
		muted[row.ThreadID] = row.Muted
	}
	if want := map[string]bool{seed.First: true, seed.Agent: true, seed.Second: false}; !maps.Equal(muted, want) {
		t.Errorf("Done rows muted = %v, want %v", muted, want)
	}
	if done.MuteHeld == nil || *done.MuteHeld {
		t.Errorf("Done answers mute_held %v while mutes are allowed, want false", done.MuteHeld)
	}
	for target, want := range map[string]bool{
		"thread/" + seed.First: true, "message/" + seed.Agent: true, "thread/" + seed.Second: false,
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/"+target, nil, "alice")
		if mark := apitest.DecodeBody[core.MarkV2](t, answer); answer.Code != http.StatusOK || mark.Muted != want {
			t.Errorf("mark %s: %d %s, want muted %t", target, answer.Code, answer.Body.String(), want)
		}
	}

	held := testserver.SeedInboxRead(t)
	if page := apitest.GetMyReplies(t, held.Handler, "alice", "?state=dismissed"); page.MuteHeld == nil || !*page.MuteHeld {
		t.Errorf("Done answers mute_held %v while mutes are held, want true", page.MuteHeld)
	}
}

func TestTheMarksReadHidesAMuteOnceItsReaderLosesAccess(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	makeInboxFixtureProjectPrivate(t, database, deps)
	const bob = "bob@example.com"
	testserver.SeedMember(t, database, deps, bob, "full", countsPrivateProject)
	private := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPrivateProject, "title": "Private release"}, bob))
	root := apitest.CreateThreadComment(t, handler, private.Key, map[string]any{"body": "Ready?"}, bob)
	apitest.CreateThreadComment(t, handler, private.Key, map[string]any{"body": "Yes.", "reply_to": root.ID}, "alice")
	if ids := apitest.UnreadThreads(t, handler, bob); !slices.Contains(ids, root.ID) {
		t.Fatalf("Bob's Inbox has %v, want his private thread %s", ids, root.ID)
	}
	apitest.RequireMuteCount(t, handler, bob, testserver.DismissBody(t, database, bob, []string{"reply:" + root.ID}), 1)
	const marks = "/api/v2/me/marks"
	read := func(t *testing.T, handler http.Handler, target, login string, muted bool) {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, marks+"/"+target, nil, login)
		if mark := apitest.DecodeBody[core.MarkV2](t, answer); answer.Code != http.StatusOK || mark.Muted != muted {
			t.Fatalf("mark %s for %s: %d %s, want muted %t", target, login, answer.Code, answer.Body.String(), muted)
		}
	}
	refused := func(t *testing.T, handler http.Handler, method, target, login, code string) {
		t.Helper()
		var body any
		if method == http.MethodPatch {
			body = map[string]any{"dismissed": false}
		}
		answer := apitest.DispatchRequest(t, handler, method, marks+"/"+target, body, login)
		if got, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusNotFound || got != code {
			t.Errorf("%s mark %s for %s: %d %s, want 404 %s", method, target, login, answer.Code, answer.Body.String(), code)
		}
	}
	read(t, handler, "thread/"+root.ID, bob, true)
	public := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Public release"}, bob))
	control := apitest.CreateThreadComment(t, handler, public.Key, map[string]any{"body": "Public thread"}, bob)
	message := apitest.CreateIssueMessage(t, handler, private.Key, map[string]any{"body": "Private message"}, bob)
	list := func(query string) core.Page[core.MarkV2] {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, marks+"?kind=thread&"+query, nil, bob)
		if answer.Code != http.StatusOK {
			t.Fatalf("list thread marks: %d %s", answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[core.Page[core.MarkV2]](t, answer)
	}
	ids := "id=" + root.ID + "&id=" + message.ID + "&id=" + control.ID
	if before := list(ids); before.Total != 3 || len(before.Items) != 3 {
		t.Fatalf("expected both private marks and the public control before revocation: %+v", before)
	}
	through, _ := apitest.ThreadMark(t, database, bob, root.ID)
	apitest.AccessWrite(t, database, "revoke Bob's private project membership", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, countsPrivateProject, access.PrincipalPerson,
			bob, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	apitest.CreateThreadComment(t, handler, private.Key, map[string]any{"body": "Private update", "reply_to": root.ID}, "alice")
	if after, unread := apitest.ThreadMark(t, database, bob, root.ID); !after.After(through) || unread {
		t.Fatalf("the muted private reply did not advance the read mark: %v -> %v, unread=%t", through, after, unread)
	}
	if apitest.ThreadDismissal(t, database, bob, root.ID) == nil {
		t.Fatal("the inaccessible private mark no longer exists")
	}
	if after := list(ids + "&limit=1"); after.Total != 1 || len(after.Items) != 1 || after.Items[0].ID != control.ID {
		t.Errorf("the marks page must count and list only the public control: %+v", after)
	}
	if privateOnly := list("id=" + root.ID); privateOnly.Total != 0 || len(privateOnly.Items) != 0 {
		t.Errorf("the revoked reader still sees the private mark: %+v", privateOnly)
	}
	for _, id := range []string{root.ID, message.ID} {
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			refused(t, handler, method, "thread/"+id, bob, "THREAD_NOT_FOUND")
		}
	}
	refused(t, handler, http.MethodGet, "message/"+message.ID, bob, "MESSAGE_NOT_FOUND")
	read(t, handler, "thread/"+control.ID, bob, false)

	t.Run("direct Agent", func(t *testing.T) {
		seed := testserver.SeedInboxMute(t)
		agentRow := "agent:" + seed.Agent
		if count := testserver.DismissRows(t, seed.Handler, seed.Database, "alice", agentRow); count != 1 {
			t.Fatalf("ordinary Agent Dismiss changed %d rows, want 1", count)
		}
		read(t, seed.Handler, "message/"+seed.Agent, "alice", false)
		apitest.RequireMuteCount(t, seed.Handler, "alice", testserver.DismissBody(t, seed.Database, "alice", []string{agentRow}), 1)
		read(t, seed.Handler, "message/"+seed.Agent, "alice", true)
		read(t, seed.Handler, "message/"+seed.Agent, "bob", false)
	})
}
