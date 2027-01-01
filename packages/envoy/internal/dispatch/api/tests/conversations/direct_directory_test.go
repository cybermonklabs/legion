//go:build testhooks

package conversations_test

import (
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestAMessageOutlivesAShortOutageThroughDirect(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Server.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
	})
	var reads atomic.Int64
	testserver.ServeThroughDirect(t, served, &apitest.EnvoySessions{Found: func(sessionID string) (listenerwire.ResolvedSession, error) {
		defer listener.Calls.Took()()
		if reads.Add(1) == 1 {
			return listenerwire.ResolvedSession{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}
		}
		return listenerwire.ResolvedSession{SessionID: sessionID, State: listenerwire.ResolvedLive, Title: "planner", Capabilities: []string{"steer"}}, nil
	}})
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
	if sends := listener.Published(); len(sends) != 1 || sends[0].Target != "s1" {
		t.Errorf("the sends were %+v, want one to s1", sends)
	}
}

func TestTheSubscriberListAsksOnlyForWhatItShows(t *testing.T) {
	t.Parallel()
	envoyURL, _ := testserver.NewFakeListener(t, nil, nil)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	key := testserver.CreateTestIssue(t, handler, "TEST", "A followed issue")
	const live, silent, unrecorded = "follows-live", "follows-silent", "follows-unrecorded"
	topic, now := contracts.LegacyDispatchIssueSubject(key, ">"), time.Now()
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
	testserver.ServeThroughDirect(t, served, sessions)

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
