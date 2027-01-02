//go:build testhooks

package conversations_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

func TestAMessageOutlivesAShortOutageThroughDirect(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	var reads atomic.Int64
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		if call.LooksUp("s1") && reads.Add(1) == 1 {
			return envoytest.Unavailable("unexpected EOF")
		}
		return nil
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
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
	if stored := listener.Sends(); len(stored) != 1 || stored[0].Subject != "notifications.dispatch.agent.TEST.s1" {
		t.Errorf("the stream stored %+v, want the message once", stored)
	}
}

func TestAPrivateMentionIsStoredForNoSessionWithoutTheProject(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.Calls.On(clock)
	outsider := envoytest.Live("s2", "outsider", "steer")
	outsider.Projects = []string{"OTHER"}
	listener.Set(outsider)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock, TakeoverWindow: conversations.ListenerTakeoverWindowForTest,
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
	refused := listener.Envoy.Calls(envoytest.AskResolve, "s2")
	if want := map[string]string{"session:s1": "sent", "session:s2": "failed"}; !maps.Equal(ended, want) || refused != 1 {
		t.Errorf("the mentions ended %v after %d questions of the session without the project, want %v after one", ended, refused, want)
	}
	for _, call := range listener.Envoy.Each(envoytest.AskResolve) {
		if call.Send.PrivateTo != "TEST" {
			t.Errorf("the mention of %s names the project %q, want TEST", call.Send.Session, call.Send.PrivateTo)
		}
	}
	if stored := listener.Sends(); len(stored) != 1 || stored[0].Subject != "notifications.dispatch.agent.TEST.s1" {
		t.Errorf("the stream stored %+v, want the comment for the session with the project alone", stored)
	}
}

func TestTheSubscriberListAsksOnlyForWhatItShows(t *testing.T) {
	t.Parallel()
	const live, silent, unrecorded = "follows-live", "follows-silent", "follows-unrecorded"
	now := time.Now()
	listener := envoytest.New(t, envoytest.Live(live, "the title of "+live).SeenAt(now.Add(-time.Minute)),
		envoytest.Away(silent, "the title of "+silent, now.Add(-10*time.Minute)))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	key := testserver.CreateTestIssue(t, handler, "TEST", "A followed issue")
	for _, session := range []string{live, silent, unrecorded} {
		listener.Follow(session, contracts.LegacyDispatchIssueSubject(key, ">"))
	}
	before := len(listener.Asked())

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
	asked := slices.DeleteFunc(listener.Asked()[before:], func(question string) bool {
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
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != apicode.EnvoyUnavailable.Name() {
		t.Fatalf("the subscribers with no listener: status=%d body=%s, want 503 %s", response.Code, response.Body.String(), apicode.EnvoyUnavailable.Name())
	}
}
