package changeplan

import (
	"slices"
	"testing"
)

func yesTo(ids ...string) map[string]bool {
	yes := map[string]bool{}
	for _, id := range ids {
		yes[id] = true
	}
	return yes
}

// A message goes on the issue that the request names before the page's issue, and the bar asks
// when the agent works on more than one of the issues named.
func TestAMessageGoesOnTheIssueTheRequestNames(t *testing.T) {
	t.Parallel()
	worker := func(keys ...string) map[string][]Agent {
		agents := map[string][]Agent{}
		for _, key := range keys {
			agents[key] = []Agent{{ID: "session-impl-01", Title: "Implementer", Role: "implementer", Issues: []string{key}}}
		}
		return agents
	}
	source := func(agents map[string][]Agent) scripted {
		return scripted{issues: board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-3", nil)), agents: agents,
			yes: yesTo("op:send", "pick:send:session-impl-01"), choices: map[string]string{"val:send:session-impl-01:delivery": "steer"},
			bodies: `{"items":[{"id":"send:session-impl-01","body":"Rebase first."}]}`}
	}
	question := "Implementer works on DEMO-2 and DEMO-3. Which issue should the message go on?"
	for name, tc := range map[string]struct {
		agents  map[string][]Agent
		request Request
		want    string
	}{
		"the named issue before the page's": {worker("DEMO-1", "DEMO-2"), Request{Words: "tell the agent on DEMO-2 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-2","session":"session-impl-01"}`},
		"the page's issue when none is named": {worker("DEMO-1", "DEMO-2"), Request{Words: "tell the implementer to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-1","session":"session-impl-01"}`},
		"two named issues the agent works on": {worker("DEMO-2", "DEMO-3"), Request{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Issue: "DEMO-1", Project: "DEMO"},
			question},
		"the issue the answer names": {worker("DEMO-2", "DEMO-3"), Request{Words: "DEMO-3", Issue: "DEMO-1", Project: "DEMO",
			Earlier: []Turn{{Words: "tell the agent on DEMO-2 and DEMO-3 to rebase first", Reply: question}}},
			`dispatch_send_to_agent {"body":"Rebase first.","delivery":"steer","issue":"DEMO-3","session":"session-impl-01"}`},
	} {
		if got := calls(t, source(tc.agents), tc.request); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}
}
