//go:build testhooks

package legion_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func questionFollowedBy(t *testing.T, f *routedrives.SightFixture, issue string, agents ...string) string {
	t.Helper()
	question := testserver.OpenAskAs(t, f.Rig.Handler, issue, "session-asker", "Is the checklist ready?")
	for _, agent := range agents {
		apitest.RequireTaken(t, agent+" follows", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, "/api/v2/follows/"+agent+"/"+question,
			map[string]any{"kind": "ask", "state": "following"}, "alice"), http.StatusOK)
	}
	return question
}

// Who follows a question, and what an agent follows, is what the reader sees once every wait of the read is over. Each
// read names an agent without a project, so that it waits for the bindings of the pods.
func TestAReadOfFollowsDecidesAgainAfterTheWaitForThePods(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{}
	f, read, turn := newAgainRig(t, reader, nil)
	stays := questionFollowedBy(t, f, againOtherIssue, againLeaves, againStays, againUnplaced)
	if before := read("/api/v2/follows?node=" + stays); !strings.Contains(before, `"`+againLeaves+`"`) || !strings.Contains(before, `"`+againStays+`"`) {
		t.Fatalf("UNKNOWN: before the change the list is %s, want both placed agents in it", before)
	}
	happened := false
	reader.atBindings = func() { turn(); happened = true }
	after := read("/api/v2/follows?node=" + stays)
	if !happened {
		t.Fatal("UNKNOWN: the read made no wait")
	}
	if strings.Contains(after, againLeaves) || !strings.Contains(after, `"`+againStays+`"`) {
		t.Errorf("the list after the wait is %s, want %s and not %s", after, againStays, againLeaves)
	}
}

func TestANodeThatIsHiddenDuringTheWaitIsAnsweredAsAMissingOne(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{}
	f, read, turn := newAgainRig(t, reader, nil)
	node := questionFollowedBy(t, f, f.Seen.Issue, againUnplaced)
	read("/api/v2/follows?node=" + node)
	happened := false
	reader.atBindings = func() { turn(); happened = true }
	get := func(id string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/follows?node="+id, nil, apitest.SightOutsider)
	}
	hidden, unknown := get(node), uuid.NewString()
	if !happened {
		t.Fatal("UNKNOWN: the read made no wait")
	}
	if missing := get(unknown); hidden.Code != http.StatusNotFound || strings.ReplaceAll(hidden.Body.String(), node, unknown) != missing.Body.String() {
		t.Errorf("after the wait the question is answered %d %s, want what an unknown id gets: %d %s", hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
}

// What an agent follows is read again after each of its two waits, for the pods and for the listener.
func TestWhatAnAgentFollowsIsReadAgainAfterEachWait(t *testing.T) {
	t.Parallel()
	for _, wait := range []string{"the pods", "the listener"} {
		t.Run(wait, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			reader.BindingsField = map[string]podview.Binding{againUnplaced: {Pod: "a-pod", Owner: apitest.SightRestricted}}
			var atListener atomic.Pointer[func()]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if event := atListener.Swap(nil); event != nil {
					(*event)()
				}
				row := fmt.Sprintf(`{"session_id":%q,"title":"","machine_id":"example-listener","roles":[],"last_seen":200,"topics":[]}`, againUnplaced)
				if !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
					row = "[" + row + "]"
				}
				_, _ = io.WriteString(w, row)
			}))
			testcleanup.Add(t, listener.Close)
			f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader, Register: apptest.RegisterModules}), nil)
			testserver.CreateTestIssue(t, f.Rig.Handler, "OTHER", "An issue of another project")
			stays, leaves := questionFollowedBy(t, f, againOtherIssue, againUnplaced), questionFollowedBy(t, f, f.Seen.Issue, againUnplaced)
			user := model.Actor{Kind: "user", ID: "alice"}
			for _, issue := range []string{againOtherIssue, f.Seen.Issue} {
				testserver.SeedUnsubscribeEvent(t, f.Rig.Database, core.IssueOwnerForTest(issue), "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
					SessionID: againUnplaced, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue, ">")},
				}, time.Time{})
			}
			read := func() string {
				t.Helper()
				response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/follows?agent="+againUnplaced, nil, apitest.SightRestricted)
				apitest.WantStatus(t, "what the agent follows", response, http.StatusOK)
				return response.Body.String()
			}
			holds := func(body, node string) bool { return strings.Contains(body, `"id":"`+node+`"`) }
			apitest.AccessWrite(t, f.Rig.Database, "list the reader in OTHER", func(tx pgx.Tx) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, f.Rig.Deps.Events, "OTHER", access.PrincipalPerson, apitest.SightRestricted, user)
				return err
			})
			if before := read(); !holds(before, stays) || !holds(before, leaves) || !holds(before, againOtherIssue) || !holds(before, f.Seen.Issue) {
				t.Fatalf("UNKNOWN: before the change the list is %s, want both questions and both issues", before)
			}
			happened := false
			event := func() {
				happened = true
				apitest.AccessWrite(t, f.Rig.Database, "take the reader off "+apitest.SightSeen, func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, f.Rig.Deps.Events, apitest.SightSeen, access.PrincipalPerson, apitest.SightRestricted, user)
					return err
				})
				api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
			}
			if wait == "the pods" {
				reader.atBindings = event
			} else {
				atListener.Store(&event)
			}
			after := read()
			if !happened {
				t.Fatalf("UNKNOWN: the read made no wait for %s", wait)
			}
			if !holds(after, stays) || !holds(after, againOtherIssue) || holds(after, leaves) || holds(after, f.Seen.Issue) {
				t.Errorf("after the wait for %s the list is %s, want the question and the issue of OTHER alone", wait, after)
			}
		})
	}
}
