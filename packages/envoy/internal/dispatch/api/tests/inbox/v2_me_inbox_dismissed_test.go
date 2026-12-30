//go:build testhooks

package inbox_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV2DismissedInboxRefusesWrongScopeAndPaging(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/me/inbox/dismissed")
	testserver.AssertScopeRefused(t, "a session reading Done", tour.Send(t, route, testserver.TourRequest{
		As: testserver.TourBearer(tour.ScopelessToken), Query: url.Values{"session": {apitest.TourSession}},
	}, ""), model.ScopePerson)
	alice := testserver.TourPerson("alice")
	for _, bad := range []struct {
		key, value string
		code       apicode.Code
	}{
		{"cursor", "not-a-cursor", apicode.InvalidQuery},
		{"state", "inbox", apicode.QueryKeyUnknown},
		{"offset", "1", apicode.QueryKeyUnknown},
	} {
		response := tour.Send(t, route, testserver.TourRequest{
			As: alice, Query: url.Values{bad.key: {bad.value}},
		}, "")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != bad.code.Name() {
			t.Errorf("Done with %s=%s: %d %s, want 400 %s", bad.key, bad.value, response.Code, response.Body.String(), bad.code.Name())
		}
	}
}

func TestV2DismissedInboxAppliesItsDeclaredFiltersAndCursor(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	if got := testserver.DismissRows(t, handler, database, "alice",
		"reply:"+seed.First, "reply:"+seed.Second, "reply:"+seed.Document, "agent:"+seed.Agent); got != 4 {
		t.Fatalf("seed Done: dismissed %d rows, want 4", got)
	}
	at := apitest.ThreadDismissal(t, database, "alice", seed.First)
	if at == nil {
		t.Fatal("seed Done did not dismiss the first Reply")
	}
	artifact := threadArtifact(t, database, "alice", seed.Document)
	for _, test := range []struct {
		query url.Values
		want  []string
	}{
		{url.Values{"kind": {"agent"}}, []string{seed.Agent}},
		{url.Values{"kind": {"reply,agent"}, "issue": {seed.FirstIssue}}, []string{seed.First}},
		{url.Values{"artifact": {artifact}}, []string{seed.Document}},
		{url.Values{"issue": {seed.FirstIssue}, "cursor": {at.UTC().Format(time.RFC3339Nano) + "," + seed.First}}, nil},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox/dismissed?"+test.query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("Done with %s: %d %s", test.query.Encode(), response.Code, response.Body.String())
		}
		var got []string
		for _, row := range apitest.DecodeBody[displaymodel.MyRepliesResponse](t, response).Rows {
			got = append(got, row.ThreadID)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("Done with %s: rows %v, want %v", test.query.Encode(), got, test.want)
		}
	}
}

func TestV2InboxMuteStatusRequiresCurrentAccessAndOwnDirectRoot(t *testing.T) {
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
	const path = "/api/v2/me/inbox/dismissed/"
	read := func(t *testing.T, handler http.Handler, target, login string, status int, muted bool) {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path+target, nil, login)
		if answer.Code != status {
			t.Fatalf("status of %s for %s = %d %s, want %d", target, login, answer.Code, answer.Body.String(), status)
		}
		if status == http.StatusOK {
			got := apitest.DecodeBody[map[string]bool](t, answer)
			if value, exists := got["muted"]; len(got) != 1 || !exists || value != muted {
				t.Fatalf("mark of %s for %s = %v, want only muted=%t", target, login, got, muted)
			}
		}
	}
	read(t, handler, "reply/"+root.ID, bob, http.StatusOK, true)
	public := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": countsPublicProject, "title": "Public release"}, bob))
	control := apitest.CreateThreadComment(t, handler, public.Key, map[string]any{"body": "Public thread"}, bob)
	message := apitest.CreateIssueMessage(t, handler, private.Key, map[string]any{"body": "Private message"}, bob)
	const marks = "/api/v2/me/marks"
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
	read(t, handler, "reply/"+root.ID, bob, http.StatusNotFound, false)
	if after := list(ids + "&limit=1"); after.Total != 1 || len(after.Items) != 1 || after.Items[0].ID != control.ID {
		t.Errorf("the marks page must count and list only the public control: %+v", after)
	}
	if privateOnly := list("id=" + root.ID); privateOnly.Total != 0 || len(privateOnly.Items) != 0 {
		t.Errorf("the revoked reader still sees the private mark: %+v", privateOnly)
	}
	for _, id := range []string{root.ID, message.ID} {
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			var body any
			if method == http.MethodPatch {
				body = map[string]any{"dismissed": false}
			}
			answer := apitest.DispatchRequest(t, handler, method, marks+"/thread/"+id, body, bob)
			if answer.Code != http.StatusNotFound || apitest.DecodeBody[map[string]any](t, answer)["code"] != "THREAD_NOT_FOUND" {
				t.Errorf("%s exposed an inaccessible thread mark: %d %s", method, answer.Code, answer.Body.String())
			}
		}
	}
	visible := apitest.DispatchRequest(t, handler, http.MethodGet, marks+"/thread/"+control.ID, nil, bob)
	if visible.Code != http.StatusOK || apitest.DecodeBody[core.MarkV2](t, visible).ID != control.ID {
		t.Fatalf("the public mark must remain readable: %d %s", visible.Code, visible.Body.String())
	}

	t.Run("direct Agent", func(t *testing.T) {
		seed := testserver.SeedInboxMute(t)
		agentRow := "agent:" + seed.Agent
		if count := testserver.DismissRows(t, seed.Handler, seed.Database, "alice", agentRow); count != 1 {
			t.Fatalf("ordinary Agent Dismiss changed %d rows, want 1", count)
		}
		read(t, seed.Handler, "agent/"+seed.Agent, "alice", http.StatusOK, false)
		apitest.RequireMuteCount(t, seed.Handler, "alice", testserver.DismissBody(t, seed.Database, "alice", []string{agentRow}), 1)
		read(t, seed.Handler, "agent/"+seed.Agent, "alice", http.StatusOK, true)
		read(t, seed.Handler, "agent/"+seed.Agent, "bob", http.StatusNotFound, false)
	})
}
