//go:build testhooks

package callerfixture

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			Raw: []byte(`{"v":1,"kind":"test"}`), ContentType: "application/json"}
	}),
)

const agentChange = http.MethodPatch + " /api/v2/agents/{session_id}"

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	agentChange:               agentChangeStep(agentChange, ""),
	agentChange + "/settings": agentChangeStep(agentChange+"/settings", testserver.AgentSettingStep),
})

func agentChangeStep(entry, name string) CallerRequest {
	return func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		t.Helper()
		for _, step := range testserver.TourSteps() {
			if step.Route() == agentChange && step.Name == name {
				return CallerTourWrite(step, entry)(t, w, m)
			}
		}
		t.Fatalf("the tour holds no step %q of %s", name, agentChange)
		return nil
	}
}
