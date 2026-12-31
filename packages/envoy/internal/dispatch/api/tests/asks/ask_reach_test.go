//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type routedAskCase struct {
	name      string
	key       string
	claimedBy *string
	want      testserver.AskReachRead
}

type askReachExpectation struct {
	name     string
	issueKey string
	want     testserver.AskReachRead
}

func openRoutedAsks(t *testing.T, handler http.Handler, database *store.Store, cases []routedAskCase) map[string]askReachExpectation {
	t.Helper()
	expected := map[string]askReachExpectation{}
	for _, issue := range cases {
		askID := testserver.OpenAskAs(t, handler, issue.key, "session-asker", issue.name+"?")
		if _, err := database.Pool.Exec(context.Background(), `
			update issues set claimed_by = $2::jsonb,
				claimed_at = case when $2::jsonb is null then null else now() end, route = $3
			where key = $1
		`, issue.key, issue.claimedBy, issue.want.Route); err != nil {
			t.Fatalf("set claim and route of %s: %v", issue.key, err)
		}
		expected[askID] = askReachExpectation{name: issue.name, issueKey: issue.key, want: issue.want}
	}
	return expected
}

func requireAskReaches(t *testing.T, handler http.Handler, roster *apitest.FakeRoster, expected map[string]askReachExpectation) {
	t.Helper()
	lookups := func() int32 {
		if roster == nil {
			return 0
		}
		return roster.Lookups.Load()
	}
	for askID, want := range expected {
		before := lookups()
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read %s ask: status=%d body=%s", want.name, read.Code, read.Body.String())
		}
		if got := apitest.DecodeBody[testserver.AskReachRead](t, read); !got.Matches(want.want) {
			t.Fatalf("%s: ask read %s, want %s", want.name, got, want.want)
		}
		wantCalls := int32(0)
		if roster != nil && want.want.Route != nil {
			wantCalls = 1
		}
		if calls := lookups() - before; calls != wantCalls {
			t.Fatalf("%s: ask read made %d listener calls, want %d", want.name, calls, wantCalls)
		}
	}

	before := lookups()
	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	if roster != nil {
		if calls := lookups() - before; calls != 1 {
			t.Fatalf("an inbox read made %d listener calls, want 1 for every routed ask on it", calls)
		}
	}
	inboxRows := apitest.DecodeBody[[]struct {
		ID     string                  `json:"id"`
		Thread testserver.AskReachRead `json:"thread"`
	}](t, inbox)
	seen := map[string]bool{}
	for _, row := range inboxRows {
		want, ok := expected[row.ID]
		if !ok {
			continue
		}
		seen[row.ID] = true
		if !row.Thread.Matches(want.want) {
			t.Fatalf("%s: inbox thread %s, want %s", want.name, row.Thread, want.want)
		}
	}
	if len(seen) != len(expected) {
		t.Fatalf("inbox listed %d of the %d asks: %#v", len(seen), len(expected), inboxRows)
	}

	for askID, want := range expected {
		if want.issueKey == "" {
			continue
		}
		rows := listIssueAskRows(t, handler, want.issueKey, "?thread=1")
		if len(rows) != 1 || rows[0].ID != askID || rows[0].Thread == nil {
			t.Fatalf("%s: issue ask list = %#v, want its one ask with a thread", want.name, rows)
		}
		thread := rows[0].Thread
		got := testserver.AskReachRead{
			Claimant: thread.Claimant, Route: thread.Route, RouteStatus: thread.RouteStatus, RouteHolder: thread.RouteHolder,
		}
		if !got.Matches(want.want) {
			t.Fatalf("%s: issue ask list thread %s, want %s", want.name, got, want.want)
		}
	}
}

func TestAskReadsCarryTheIssueClaimantAndRoute(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("session-routed")
	roster.Set("ses-reviewer", "reviewer")
	handler, database := testserver.RouteStatusServer(t, roster)

	sessionClaimed := apitest.CreateInteractionIssue(t, handler, "TEST", "Transport rollout", "A spec").Key
	personClaimed := apitest.CreateAnswerListIssue(t, handler, "Billing export").Key
	vacantRole := apitest.CreateAnswerListIssue(t, handler, "Release notes").Key
	unclaimed := apitest.CreateAnswerListIssue(t, handler, "Onboarding copy").Key
	expected := openRoutedAsks(t, handler, database, []routedAskCase{
		{
			name:      "session claim, live session route",
			key:       sessionClaimed,
			claimedBy: new(`{"kind":"session","id":"session-claimant"}`),
			want: testserver.AskReachRead{
				Claimant: new("session-claimant"), Route: new("session:session-routed"),
				RouteStatus: new("live"), RouteHolder: new("session-routed"),
			},
		},
		{
			name:      "person claim, held role route",
			key:       personClaimed,
			claimedBy: new(`{"kind":"user","id":"alice"}`),
			want:      testserver.AskReachRead{Route: new("role:reviewer"), RouteStatus: new("live"), RouteHolder: new("ses-reviewer")},
		},
		{
			name: "no claim, role route nobody holds",
			key:  vacantRole,
			want: testserver.AskReachRead{Route: new("role:sre"), RouteStatus: new("no_holder")},
		},
		{name: "no claim, no route", key: unclaimed},
	})

	artifact := testserver.CreateProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	documentAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Document question", "actor": apitest.SessionActor(),
	})
	if documentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}
	documentAskID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, documentAsk).ID
	expected[documentAskID] = askReachExpectation{name: "project document ask"}

	requireAskReaches(t, handler, roster, expected)
}

func unknownReachCases(t *testing.T, handler http.Handler) []routedAskCase {
	t.Helper()
	return []routedAskCase{
		{
			name:      "session claim, session route",
			key:       apitest.CreateInteractionIssue(t, handler, "TEST", "Transport rollout", "A spec").Key,
			claimedBy: new(`{"kind":"session","id":"session-claimant"}`),
			want: testserver.AskReachRead{
				Claimant: new("session-claimant"), Route: new("session:session-routed"), RouteStatus: new("unknown"),
			},
		},
		{
			name: "no claim, role route",
			key:  apitest.CreateAnswerListIssue(t, handler, "Release notes").Key,
			want: testserver.AskReachRead{Route: new("role:reviewer"), RouteStatus: new("unknown")},
		},
		{name: "no claim, no route", key: apitest.CreateAnswerListIssue(t, handler, "Onboarding copy").Key},
	}
}

func TestAskReadsReachUnknownWhenTheListenerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("session-routed")
	roster.Set("ses-reviewer", "reviewer")
	roster.Down.Store(true)
	handler, database := testserver.RouteStatusServer(t, roster)
	requireAskReaches(t, handler, nil, openRoutedAsks(t, handler, database, unknownReachCases(t, handler)))
}

func TestAskReadsReachUnknownWithoutAConfiguredListener(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	requireAskReaches(t, handler, nil, openRoutedAsks(t, handler, database, unknownReachCases(t, handler)))
}
