package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestARowTakesTheRouteItsArgumentsChoose(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tool, args, refused, method string
	}{
		"a message on an issue":            {"dispatch_send_to_agent", `{"issue":"DSP-2","session":"s1","delivery":"aside","body":"Hi."}`, "", http.MethodPost},
		"a message straight to an agent":   {"dispatch_send_to_agent", `{"session":"s1","delivery":"aside","body":"Hi."}`, "", http.MethodPost},
		"a message to no agent":            {"dispatch_send_to_agent", `{"issue":"DSP-2","delivery":"aside","body":"Hi."}`, `"session"`, ""},
		"a message to several agents":      {"dispatch_send_to_agent", `{"sessions":["s1","s2"],"delivery":"aside","body":"Hi."}`, "", http.MethodPost},
		"a message to one and several":     {"dispatch_send_to_agent", `{"session":"s1","sessions":["s2"],"delivery":"aside","body":"Hi."}`, `"sessions"`, ""},
		"a message to several on an issue": {"dispatch_send_to_agent", `{"issue":"DSP-2","sessions":["s1","s2"],"delivery":"aside","body":"Hi."}`, `"issue"`, ""},
		"a claim":                          {"dispatch_claim", `{"issue":"DSP-2"}`, "", http.MethodPut},
		"a release":                        {"dispatch_claim", `{"issue":"DSP-2","release":true}`, "", http.MethodDelete},
		"a claim of nothing":               {"dispatch_claim", `{}`, `"issue"`, ""},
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

// A review can change the words of a comment or a message, even to "$20", which is the person's
// text and no reference to a new issue; it cannot change where they go.
func TestAReviewChangesTheWordsOfAPostButNotWhereItGoes(t *testing.T) {
	t.Parallel()
	send := Row{Tool: "dispatch_send_to_agent", Class: "send", Arguments: json.RawMessage(`{"issue":"DSP-2","session":"s1","delivery":"aside","body":"Hi."}`)}
	comment := Row{Tool: "dispatch_comment", Class: "text", Arguments: json.RawMessage(`{"issue":"DSP-2","body":"Hi."}`)}
	broadcast := Row{Tool: "dispatch_send_to_agent", Class: "send",
		Arguments: json.RawMessage(`{"sessions":["s1","s2"],"delivery":"aside","body":"Hi."}`)}
	for name, tc := range map[string]struct {
		row     Row
		values  map[string]json.RawMessage
		refused string
	}{
		"a message to another session": {send, map[string]json.RawMessage{"session": json.RawMessage(`"s2"`)}, `"session" cannot be changed in a review`},
		"a message on another issue":   {send, map[string]json.RawMessage{"issue": json.RawMessage(`"DSP-3"`)}, `"issue" cannot be changed in a review`},
		"a comment on another issue":   {comment, map[string]json.RawMessage{"issue": json.RawMessage(`"DSP-3"`)}, `"issue" cannot be changed in a review`},
		"a comment that reads $20":     {comment, map[string]json.RawMessage{"body": json.RawMessage(`"$20"`)}, ""},
		"a message that reads $0":      {send, map[string]json.RawMessage{"body": json.RawMessage(`"$0"`)}, ""},
		"a broadcast to other agents": {broadcast, map[string]json.RawMessage{"sessions": json.RawMessage(`["s3"]`)},
			`"sessions" cannot be changed in a review`},
		"a broadcast that reads $0": {broadcast, map[string]json.RawMessage{"body": json.RawMessage(`"$0"`)}, ""},
	} {
		edited, err := editRow(tc.row, tc.values, nil)
		switch {
		case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
			t.Errorf("%s: the review was not refused: %v", name, err)
		case tc.refused == "" && err != nil:
			t.Errorf("%s: the review was refused: %v", name, err)
		case tc.refused == "" && !strings.Contains(string(edited.Arguments), `"body":"$`):
			t.Errorf("%s: the row reads %s", name, edited.Arguments)
		}
	}
}

// A saved comment or message is checked again before it is written: a post whose issue the person
// can no longer see, as after losing the project, or whose words now resolve to another issue, is
// refused; one the person still sees passes.
func TestAPostIsCheckedAgainBeforeItIsWritten(t *testing.T) {
	t.Parallel()
	hidden := Refusal{Reason: "the issue does not exist or is not available to this person"}
	for _, row := range []Row{
		{Tool: "dispatch_send_to_agent", Class: "send", Item: "DSP-2", Issue: "DSP-2", Arguments: json.RawMessage(`{"issue":"DSP-2","session":"s1","delivery":"aside","body":"Hi."}`)},
		{Tool: "dispatch_comment", Class: "text", Item: "DSP-2", Issue: "DSP-2", Arguments: json.RawMessage(`{"issue":"DSP-2","body":"Hi."}`)},
	} {
		for name, tc := range map[string]struct {
			words   Words
			err     error
			refused bool
		}{
			"still seen":          {Words{Item: "DSP-2", Issue: "DSP-2"}, nil, false},
			"the project is lost": {Words{}, hidden, true},
			"now another issue":   {Words{Item: "DSP-3", Issue: "DSP-3"}, nil, true},
		} {
			lookups := Lookups{Person: Holder{Kind: "user", ID: "owner@example.test"},
				Words: func(context.Context, string, map[string]any) (Words, error) { return tc.words, tc.err }}
			err := CheckVisibility(t.Context(), lookups, row)
			var refused Refusal
			if errors.As(err, &refused) != tc.refused || err != nil && !tc.refused {
				t.Errorf("%s, %s: the check gave %v; want a refusal: %t", row.Tool, name, err, tc.refused)
			}
		}
	}
}
