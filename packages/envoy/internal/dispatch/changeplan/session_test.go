//go:build testhooks

package changeplan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
)

func TestThisAgentIsTheSessionOnThePage(t *testing.T) {
	t.Parallel()
	for name, request := range map[string]Request{
		"an issue's page":        {Words: "tell this agent to stop", Page: going.Page{Issue: "DEMO-24", Project: "DEMO", Path: "/issues/DEMO-24", Session: "ses_33"}},
		"the session's own page": {Words: "tell this agent to stop", Page: going.Page{Path: "/agents/ses_33/live", Session: "ses_33"}},
	} {
		_, calls, err := choose(t, answering(picked(none, 0.9)), request)
		if err != nil || len(calls) == 0 {
			t.Fatalf("%s: chose with %d judgments (%v)", name, len(calls), err)
		}
		for _, call := range calls {
			var state struct {
				Page string `json:"page"`
			}
			if err := json.Unmarshal(call.state, &state); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(state.Page, "agent session ses_33, the agent that words such as this agent mean") {
				t.Errorf("%s: a judgment reads the page as %q, without the agent session on it", name, state.Page)
			}
		}
	}
}
