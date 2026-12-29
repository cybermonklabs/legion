package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func markLookups(seen *[]string) Lookups {
	return Lookups{
		Person:    Holder{Kind: "user", ID: "ada@example.com"},
		SessionID: "session-1",
		Read: func(_ context.Context, kind, reference string) (json.RawMessage, error) {
			*seen = append(*seen, kind+" "+reference)
			switch {
			case kind == "issue" && reference == "CORE-1":
				return json.RawMessage(`{"key":"CORE-1","project":"CORE","last_seq":7}`), nil
			case kind == "message" && reference == "f1e2d3c4-0000-4000-8000-000000000001":
				return json.RawMessage(`{"id":"f1e2d3c4-0000-4000-8000-000000000001","issue_key":"CORE-1","deleted":false}`), nil
			case kind == "message" && reference == "f1e2d3c4-0000-4000-8000-000000000002":
				return json.RawMessage(`{"id":"f1e2d3c4-0000-4000-8000-000000000002","issue_key":"CORE-1","deleted":true}`), nil
			case kind == "priority" && reference == "merge-queue":
				return json.RawMessage(`{"id":"merge-queue","title":"The merge queue","description":"","owner":"ada@example.com","closed":false}`), nil
			case kind == "result" && reference == "f1e2d3c4-0000-4000-8000-000000000003":
				return json.RawMessage(`{"id":"f1e2d3c4-0000-4000-8000-000000000003","issue_key":"CORE-1"}`), nil
			case kind == "agent_session" && reference == "session-9":
				return json.RawMessage(`{"session_id":"session-9","title":"the implementer","issue_key":"CORE-1"}`), nil
			case kind == "decision" && reference == "CORE-1#one-queue":
				return json.RawMessage(`{"issue_key":"CORE-1","block_id":"one-queue","text_sha256":"abc123","kept_by":""}`), nil
			}
			return nil, Refusal{Reason: "the target does not exist or is not available to this person"}
		},
	}
}

func markRow(tool, arguments string) Row {
	return Row{Tool: tool, Class: registeredWrites[tool].Class, Arguments: json.RawMessage(arguments)}
}

// TestAMarkRowTakesThePersonsOwnRouteAndShowsWhatItWrites holds each mark operation to the
// route the person's own click takes, to the record it says it acts on, and to naming what the
// row would write. A record the person cannot read is refused by the walk below, not planned.
func TestAMarkRowTakesThePersonsOwnRouteAndShowsWhatItWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		item      string
		issue     string
		fields    []string
		method    string
		path      string
		body      string
		read      string
	}{
		"a priority is opened": {
			tool: "dispatch_priority", arguments: `{"priority":"merge-queue","title":"The merge queue"}`,
			item: "merge-queue", fields: []string{"priority"},
			method: "POST", path: "/api/v2/priorities",
			body: `{"id":"merge-queue","title":"The merge queue"}`,
		},
		"a priority is closed": {
			tool: "dispatch_priority_update", arguments: `{"priority":"merge-queue","remove":true}`,
			item: "merge-queue", fields: []string{"closed"},
			method: "DELETE", path: "/api/v2/priorities/merge-queue", body: ``,
		},
		"a priority's title changes": {
			tool: "dispatch_priority_update", arguments: `{"priority":"merge-queue","title":"The queue, held"}`,
			item: "merge-queue", fields: []string{"title"},
			method: "PATCH", path: "/api/v2/priorities/merge-queue", body: `{"title":"The queue, held"}`,
		},
		"a check result is recorded": {
			tool:      "dispatch_result",
			arguments: `{"issue":"CORE-1","check":"build","verdict":"pass","commit":"c0ffee"}`,
			item:      "CORE-1", issue: "CORE-1", fields: []string{"result"},
			method: "POST", path: "/api/v2/issues/CORE-1/results",
			body: `{"check":"build","verdict":"pass","commit":"c0ffee"}`,
		},
		"a check result is retracted": {
			tool:      "dispatch_result",
			arguments: `{"retract":"f1e2d3c4-0000-4000-8000-000000000003","reason":"the run was wrong"}`,
			item:      "f1e2d3c4-0000-4000-8000-000000000003", issue: "CORE-1", fields: []string{"result"},
			method: "PUT", path: "/api/v2/results/f1e2d3c4-0000-4000-8000-000000000003/state",
			body: `{"state":"retracted","reason":"the run was wrong"}`,
		},
		"a result is carried from another issue": {
			tool:      "dispatch_result_carry",
			arguments: `{"issue":"CORE-1","check":"build","carried_from":"CORE-2","reason":"the same commit"}`,
			item:      "CORE-1", issue: "CORE-1", fields: []string{"result"},
			method: "POST", path: "/api/v2/issues/CORE-1/result-carries",
			body: `{"check":"build","carried_from":"CORE-2","reason":"the same commit"}`,
		},
		"an agent's turn is stopped": {
			tool: "dispatch_interrupt", arguments: `{"session":"session-9","turn":"3"}`,
			item: "session-9", issue: "CORE-1", fields: []string{"turn"},
			method: "POST", path: "/api/v2/agents/session-9/interrupts", body: `{"turn_id":"3"}`,
		},
		"a decision is agreed with": {
			tool: "dispatch_decision_agree", arguments: `{"issue":"CORE-1","decision":"one-queue"}`,
			item: "CORE-1", issue: "CORE-1", fields: []string{"agreed"},
			method: "PUT", path: "/api/v2/issues/CORE-1/decisions/one-queue/state",
			body: `{"text_sha256":"abc123","state":"kept"}`,
		},
		"one thread of the Inbox is marked read": {
			tool: "dispatch_inbox_mark", arguments: `{"item":"c0ffee00-0000-4000-8000-000000000001"}`,
			item: "ada@example.com", fields: []string{"mark"},
			method: "PATCH", path: "/api/v2/me/marks/thread/c0ffee00-0000-4000-8000-000000000001",
			read: "read_through",
		},
		"the whole Inbox is marked read": {
			tool: "dispatch_inbox_mark", arguments: `{}`,
			item: "ada@example.com", fields: []string{"mark"},
			method: "PATCH", path: "/api/v2/me/marks", read: "set",
		},
		"a session stops following an issue": {
			tool: "dispatch_unsubscribe", arguments: `{"session":"session-9","issue":"CORE-1"}`,
			item: "CORE-1", issue: "CORE-1", fields: []string{"following"},
			method: "DELETE", path: "/api/v2/issues/CORE-1/subscribers/session-9", body: ``,
		},
		"a message's words are corrected": {
			tool:      "dispatch_edit_message",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000001","body":"Read this instead."}`,
			item:      "f1e2d3c4-0000-4000-8000-000000000001", issue: "CORE-1", fields: []string{"message"},
			method: "PATCH", path: "/api/v2/messages/f1e2d3c4-0000-4000-8000-000000000001",
			body: `{"body":"Read this instead."}`,
		},
		"a message is deleted": {
			tool: "dispatch_delete_message", arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000001"}`,
			item: "f1e2d3c4-0000-4000-8000-000000000001", issue: "CORE-1", fields: []string{"message"},
			method: "DELETE", path: "/api/v2/messages/f1e2d3c4-0000-4000-8000-000000000001", body: ``,
		},
		"a message is sent to its agent again": {
			tool:      "dispatch_message_delivery",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000001","delivery":"aside"}`,
			item:      "f1e2d3c4-0000-4000-8000-000000000001", issue: "CORE-1", fields: []string{"delivery"},
			method: "POST", path: "/api/v2/messages/f1e2d3c4-0000-4000-8000-000000000001/deliveries",
			body: `{"delivery":"aside"}`,
		},
		"a delivery attempt is taken": {
			tool:      "dispatch_delivery_state",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000001","attempt":"2","state":"accepted"}`,
			item:      "f1e2d3c4-0000-4000-8000-000000000001", issue: "CORE-1", fields: []string{"delivery"},
			method: "PUT", path: "/api/v2/messages/f1e2d3c4-0000-4000-8000-000000000001/deliveries/2/state",
			body: `{"state":"accepted"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			lookups := markLookups(&seen)
			row := markRow(tc.tool, tc.arguments)
			shown, err := Observe(t.Context(), lookups, row, nil)
			if err != nil {
				t.Fatalf("observe %s: %v", tc.tool, err)
			}
			if shown.Item != tc.item || shown.Issue != tc.issue {
				t.Errorf("the row acts on %q of issue %q, want %q of %q", shown.Item, shown.Issue, tc.item, tc.issue)
			}
			if got := joinFields(shown.Fields); got != joinFields(tc.fields) {
				t.Errorf("the row writes %s, want %s", got, joinFields(tc.fields))
			}
			row.Observation = shown
			if err := CheckVisibility(t.Context(), lookups, row); err != nil {
				t.Errorf("the row's own target is not visible to the person who planned it: %v", err)
			}
			calls, err := Translate(t.Context(), lookups, row)
			if err != nil {
				t.Fatalf("translate %s: %v", tc.tool, err)
			}
			if len(calls) != 1 {
				t.Fatalf("%s takes %d calls, want one", tc.tool, len(calls))
			}
			if calls[0].Method != tc.method || calls[0].Path != tc.path {
				t.Errorf("%s calls %s %s, want %s %s", tc.tool, calls[0].Method, calls[0].Path, tc.method, tc.path)
			}
			if tc.read != "" {
				checkReadThrough(t, calls[0].Body, tc.read)
			} else if tc.body == "" {
				if calls[0].Body != nil {
					t.Errorf("%s sends body %s, want none", tc.tool, calls[0].Body)
				}
			} else {
				checkE3JSON(t, "body", calls[0].Body, tc.body)
			}
		})
	}
}

func checkReadThrough(t *testing.T, body json.RawMessage, where string) {
	t.Helper()
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatalf("the Inbox mark sends %s, not an object: %v", body, err)
	}
	marks := sent
	if where == "set" {
		if filter, ok := sent["filter"].(map[string]any); !ok || len(filter) != 0 || len(sent) != 2 {
			t.Fatalf("the whole-Inbox mark sends %s, want an empty filter and a set", body)
		}
		marks, _ = sent["set"].(map[string]any)
	}
	through, _ := marks["read_through"].(string)
	at, err := time.Parse(time.RFC3339, through)
	if len(marks) != 1 || err != nil || at.After(time.Now()) {
		t.Fatalf("the Inbox mark sends %s, want read_through alone, an RFC3339 time not after now", body)
	}
}

// TestAMarkRowIsRefusedWithoutARecordTheHolderReadsOrAValueToWrite is the control for the walk
// above: each row below must be refused, and the refusal must name why. Without it a walk that
// planned everything, visible or not, would read as a clean one.
func TestAMarkRowIsRefusedWithoutARecordTheHolderReadsOrAValueToWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		want      string
	}{
		"a message the person cannot read": {
			tool:      "dispatch_edit_message",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-00000000ffff","body":"Read this instead."}`,
			want:      "the target does not exist or is not available to this person",
		},
		"a message a correction has already taken away": {
			tool:      "dispatch_delete_message",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000002"}`,
			want:      "the message is deleted, and a deleted message takes no further change",
		},
		"a priority change that names no value": {
			tool: "dispatch_priority_update", arguments: `{"priority":"merge-queue"}`,
			want: "name a value to change: title, description or owner, or remove the priority",
		},
		"a retraction that says nothing": {
			tool: "dispatch_result", arguments: `{"retract":"f1e2d3c4-0000-4000-8000-000000000003"}`,
			want: "retracting a result needs the reason it is retracted",
		},
		"a result that names no commit": {
			tool: "dispatch_result", arguments: `{"issue":"CORE-1","check":"build","verdict":"pass"}`,
			want: "recording a result needs an issue, a check, a verdict and a commit",
		},
		"an unsubscribe that names both an issue and a document": {
			tool:      "dispatch_unsubscribe",
			arguments: `{"session":"session-9","issue":"CORE-1","artifact":"f1e2d3c4-0000-4000-8000-000000000009"}`,
			want:      "name the issue or the document the session stops following, not both",
		},
		"a correction with no words": {
			tool:      "dispatch_edit_message",
			arguments: `{"message":"f1e2d3c4-0000-4000-8000-000000000001","body":"   "}`,
			want:      "a reply or a correction of a message needs its words",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			_, err := Observe(t.Context(), markLookups(&seen), markRow(tc.tool, tc.arguments), nil)
			var refused Refusal
			if !errors.As(err, &refused) {
				t.Fatalf("observe %s answered %v, want a refusal saying %q", tc.tool, err, tc.want)
			}
			if refused.Reason != tc.want {
				t.Errorf("the refusal says %q, want %q", refused.Reason, tc.want)
			}
		})
	}
}
