//go:build testhooks

package legion_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnIssuesLegionLiveViewAloneRefusesAnIssueThatIsNotAString(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	subscribe := func(t *testing.T, sub, view string) *testserver.SocketClient {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
		client.SendText(t, []byte(`{"type":"subscribe","sub":"`+sub+`","view":`+view+`}`))
		return client
	}
	for _, issue := range []struct{ what, member string }{
		{"no issue", ``},
		{"a string issue", `,"issue":"INFRA-7"`},
		{"the issue 7", `,"issue":7`},
		{"an issue that is an object", `,"issue":{"key":"INFRA-7"}`},
	} {
		t.Run("an events view with "+issue.what+" starts the feed", func(t *testing.T) {
			testserver.EventsStart(t, subscribe(t, "e", `{"kind":"events"`+issue.member+`}`), "e")
		})
		t.Run("a pipeline view with "+issue.what+" is answered its snapshot", func(t *testing.T) {
			subscribe(t, "p", `{"kind":"pipeline"`+issue.member+`}`).Snapshot(t, "p")
		})
	}
	for _, issue := range []struct{ what, member string }{
		{"the issue 7", `7`},
		{"an issue that is an object", `{"key":"INFRA-7"}`},
	} {
		t.Run("a legion_issue view of "+issue.what+" is refused in its own words", func(t *testing.T) {
			refusal := subscribe(t, "i", `{"kind":"legion_issue","issue":`+issue.member+`}`).Refusal(t, "i", "INVALID_FRAME")
			if !strings.HasPrefix(refusal.Message, "a legion_issue view") {
				t.Errorf("the refusal says %q, want the legion_issue kind's own words, not the decode's", refusal.Message)
			}
		})
	}
}

// The socket keeps what its caller saw until the notice of a change arrives, and no notice arrives here.
// The listener's first connection marks each view, so the view has to settle before it keeps an answer
// that a subscriber could be handed.
func TestASubscriptionToALegionIssueReadsItsCallersProjectsAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().UTC())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: fake}, nil)
	hub := rig.HubOnClock(fake)
	apitest.SeedLegionProjects(t, rig.Handler, "HIDE")
	apitest.NameLegionDaemon(t, rig.Handler, "HIDE", "http://legion-hide.internal:13370")
	hidden := apitest.SeedLegionIssue(t, rig.Database, "HIDE", 1, "Hidden soon", "a", nil, "")
	testserver.SeedMember(t, rig.Database, (*api.ServerDepsForTest(rig.Served)), "full@example.com", "full", "")
	follow := []byte(`{"type":"subscribe","sub":"i","view":{"kind":"legion_issue","issue":"` + hidden + `"}}`)
	alice, member := rig.DialBuild(t, "dev", apitest.AsUser("alice")), rig.DialBuild(t, "dev", apitest.AsUser("full@example.com"))
	alice.SendText(t, follow)
	alice.Snapshot(t, "i")
	hub.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, hub)

	apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, "HIDE", "alice")
	member.SendText(t, follow)
	member.Refusal(t, "i", "NOT_FOUND")
}
