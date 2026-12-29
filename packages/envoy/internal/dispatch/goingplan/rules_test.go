package goingplan

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestARowTakesTheRouteItsArgumentsChoose(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tool, args, refused, method string
	}{
		"a message on an issue":          {"dispatch_send_to_agent", `{"issue":"DSP-2","session":"s1","delivery":"aside","body":"Hi."}`, "", http.MethodPost},
		"a message straight to an agent": {"dispatch_send_to_agent", `{"session":"s1","delivery":"aside","body":"Hi."}`, "", http.MethodPost},
		"a message to no agent":          {"dispatch_send_to_agent", `{"issue":"DSP-2","delivery":"aside","body":"Hi."}`, `"session"`, ""},
		"a claim":                        {"dispatch_claim", `{"issue":"DSP-2"}`, "", http.MethodPut},
		"a release":                      {"dispatch_claim", `{"issue":"DSP-2","release":true}`, "", http.MethodDelete},
		"a claim of nothing":             {"dispatch_claim", `{}`, `"issue"`, ""},
	} {
		tool := registeredWrites[tc.tool]
		args, err := decodeArguments(json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		err = checkArguments(tool, args)
		route, _, found := routeOf(tool, args)
		switch {
		case tc.refused == "" && err != nil:
			t.Errorf("%s is refused: %v", name, err)
		case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
			t.Errorf("%s: err = %v, want a refusal naming %s", name, err, tc.refused)
		case tc.refused == "" && (!found || route.Method != tc.method):
			t.Errorf("%s takes %s %s, want %s", name, route.Method, route.Pattern, tc.method)
		}
	}
	direct, _ := decodeArguments(json.RawMessage(`{"session":"s1","delivery":"aside","body":"Hi."}`))
	if route, _, _ := routeOf(registeredWrites["dispatch_send_to_agent"], direct); !strings.HasPrefix(route.Pattern, "/api/v2/agents/") {
		t.Errorf("a message with no issue takes %s, want the agent's own messages", route.Pattern)
	}
}
