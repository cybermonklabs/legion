//go:build testhooks

package conversations_test

import (
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestAMessageOutlivesAShortOutageThroughDirect(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	var reads atomic.Int64
	sessions := &apitest.EnvoySessions{Found: func(sessionID string) (listenerwire.ResolvedSession, error) {
		defer listener.Calls.Took()()
		if reads.Add(1) == 1 {
			return listenerwire.ResolvedSession{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}
		}
		return listenerwire.ResolvedSession{SessionID: sessionID, State: listenerwire.ResolvedLive, Title: "planner", Capabilities: []string{"steer"}}, nil
	}}
	publisher := &apitest.EnvoyPublisher{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Server.URL, EnvoyDirectory: testserver.Direct(sessions, publisher, nil),
		Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A short outage", "before")

	created := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "@s1, please look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}, "alice"))
	settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &listener.Calls)

	if asked := reads.Load(); asked < 2 {
		t.Fatalf("control: the session was read %d times, so the first read's outage ended the mention or never met it", asked)
	}
	if len(settled) != 1 || settled[0].State != "sent" {
		t.Errorf("the mention settled as %+v, want one attempt that is sent", settled)
	}
	if stored, routed := publisher.Stored(), listener.Published(); len(routed) != 0 || len(stored) != 1 || stored[0].Subject != "notifications.dispatch.agent.TEST.s1" {
		t.Errorf("the stream stored %+v, and the listener's route took %+v, want the message once on the stream", stored, routed)
	}
}

func TestAPrivateMentionIsStoredForNoSessionWithoutTheProject(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	var refused atomic.Int64
	sessions := &apitest.EnvoySessions{
		Found: func(sessionID string) (listenerwire.ResolvedSession, error) {
			return listenerwire.ResolvedSession{SessionID: sessionID, State: listenerwire.ResolvedLive, Capabilities: []string{"steer"}}, nil
		},
		Resolved: func(request listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
			defer listener.Calls.Took()()
			if request.Project != nil && *request.Project == "TEST" && request.SessionID == "s2" {
				refused.Add(1)
				return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, nil
			}
			return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeConnected}, nil
		},
	}
	publisher := &apitest.EnvoyPublisher{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Server.URL, EnvoyDirectory: testserver.Direct(sessions, publisher, nil),
		Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A private issue", "before")
	if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'TEST'`); err != nil {
		t.Fatalf("make the project private: %v", err)
	}

	created := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "@s1 and @s2, please look.", "mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}},
	}, "alice"))
	ended := map[string]string{}
	for _, attempt := range settledCommentDeliveriesOn(t, database, created.ID, clock, &listener.Calls) {
		ended[attempt.Target] = attempt.State
		if attempt.Target == "session:s2" && (attempt.Error == nil || !strings.HasPrefix(*attempt.Error, "outside_projects")) {
			t.Errorf("the mention of the session without the project ended with %v, want outside_projects", attempt.Error)
		}
	}
	if want := map[string]string{"session:s1": "sent", "session:s2": "failed"}; !maps.Equal(ended, want) || refused.Load() != 1 {
		t.Errorf("the mentions ended %v after %d refusals, want %v after one", ended, refused.Load(), want)
	}
	if stored := publisher.Stored(); len(stored) != 1 || stored[0].Subject != "notifications.dispatch.agent.TEST.s1" {
		t.Errorf("the stream stored %+v, want the comment for the session with the project alone", stored)
	}
}

func TestTheSubscriberListAsksOnlyForWhatItShows(t *testing.T) {
	t.Parallel()
	envoyURL, _ := testserver.NewFakeListener(t, nil, nil)
	var topic string
	const live, silent, unrecorded = "follows-live", "follows-silent", "follows-unrecorded"
	now := time.Now()
	ages := map[string]time.Duration{live: time.Minute, silent: 10 * time.Minute}
	sessions := &apitest.EnvoySessions{
		Following: func(subject string) []listenerwire.InterestRow {
			rows := []listenerwire.InterestRow{}
			if len(apitest.ListenerTopicsMatching([]string{topic}, subject)) == 0 {
				return rows
			}
			for _, id := range []string{live, silent, unrecorded} {
				rows = append(rows, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: []string{topic}, UpdatedAt: now.Add(-time.Hour).UnixMilli()}})
			}
			return rows
		},
		Recorded: func(sessionID string) []presence.PresenceEntry {
			age, held := ages[sessionID]
			if !held {
				return nil
			}
			return []presence.PresenceEntry{{StoredAt: now.Add(-age), Record: &native.Presence{SessionID: sessionID, Title: "the title of " + sessionID}}}
		},
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: envoyURL, EnvoyDirectory: testserver.Direct(sessions, nil, nil)})
	key := testserver.CreateTestIssue(t, handler, "TEST", "A followed issue")
	topic = contracts.LegacyDispatchIssueSubject(key, ">")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/subscribers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the subscribers: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "GET /api/v2/issues/{key}/subscribers"), response)
	type shown struct{ id, title, state string }
	var rows []shown
	for _, row := range apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response).Items {
		rows = append(rows, shown{row.SessionID, row.Title, row.State})
	}
	want := []shown{{live, "the title of " + live, envoy.StateLive}, {silent, "the title of " + silent, envoy.StateUnresponsive}, {unrecorded, "", ""}}
	if !slices.Equal(rows, want) {
		t.Errorf("the list shows %+v, want %+v", rows, want)
	}
	asked := slices.DeleteFunc(sessions.Asked(), func(question string) bool {
		return question == "follows "+contracts.LegacyDispatchIssueSubject(key, "marker") || question == "follows "+contracts.DispatchIssueSubject("TEST", key, "marker")
	})
	if only := []string{"present " + live + "," + silent + "," + unrecorded}; !slices.Equal(asked, only) {
		t.Errorf("beside the issue's own follows the list asked %q, want %q: the presence of its followers and no whole list", asked, only)
	}
}

func TestNoListenerMeansNoDirectory(t *testing.T) {
	t.Parallel()
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	if deps.Envoy != nil {
		t.Fatalf("a server with no listener's URL holds a %T, which each check for a missing listener takes for one", deps.Envoy)
	}
	key := testserver.CreateTestIssue(t, handler, "TEST", "An issue")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != apicode.EnvoyUnavailable.Name() {
		t.Fatalf("the subscribers with no listener: status=%d body=%s, want 503 %s", response.Code, response.Body.String(), apicode.EnvoyUnavailable.Name())
	}
}
