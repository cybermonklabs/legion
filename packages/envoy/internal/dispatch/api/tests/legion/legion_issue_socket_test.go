//go:build testhooks

package legion_test

import (
	"strings"
	"testing"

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
