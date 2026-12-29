package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

const (
	recordDocumentID = "01a2be39-e8b2-75ca-ad23-721d75814379"
	recordThreadID   = "01a2be39-e8b2-75ca-ad23-721d75814380"
	recordAskID      = "01a2be39-e8b2-75ca-ad23-721d75814381"
)

// recordLookups answers one issue, one document of it, one thread and one ask. Anything else is
// a target the person does not read, which is the control below.
func recordLookups() Lookups {
	return Lookups{
		Person:    Holder{Kind: "user", ID: "ada@example.com"},
		SessionID: "session-1",
		Record: func(_ context.Context, tool string, args map[string]any) (json.RawMessage, error) {
			hidden := Refusal{Reason: "the target does not exist or is not available to this person"}
			switch {
			case args["artifact"] == "design.md" && args["issue"] == "CORE-1":
				return json.RawMessage(`{"id":"` + recordDocumentID + `","issue":"CORE-1","name":"design.md"}`), nil
			case tool == "dispatch_ask" && args["issue"] == "CORE-1":
				return json.RawMessage(`{"id":"CORE-1","issue":"CORE-1"}`), nil
			case args["comment"] == recordThreadID:
				return json.RawMessage(`{"id":"` + recordThreadID + `","issue":"CORE-1","state":"open","body":"As it stands."}`), nil
			case args["ask"] == recordAskID:
				return json.RawMessage(`{"id":"` + recordAskID + `","issue":"CORE-1","state":"open","question":"Which one?"}`), nil
			}
			return nil, hidden
		},
	}
}

func recordRow(tool, arguments string) Row {
	return Row{Tool: tool, Class: registeredWrites[tool].Class, Arguments: json.RawMessage(arguments)}
}

// TestARecordRowTakesThePersonsOwnRouteAndShowsWhatChanges holds every operation on a document,
// a thread or an ask to the route the person's own click takes, and to naming what the change
// leaves behind.
func TestARecordRowTakesThePersonsOwnRouteAndShowsWhatChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		item      string
		issue     string
		fields    []string
		before    string
		after     string
		method    string
		path      string
		body      string
	}{
		"a document is renamed": {
			tool: "dispatch_artifact_rename", arguments: `{"issue":"CORE-1","artifact":"design.md","name":"Design.md"}`,
			item: recordDocumentID, issue: "CORE-1", fields: []string{"name"},
			before: `{"name":"design.md"}`, after: `{"name":"Design.md"}`,
			method: "PATCH", path: "/api/v2/artifacts/" + recordDocumentID, body: `{"name":"Design.md"}`,
		},
		"a document is approved": {
			tool: "dispatch_review", arguments: `{"issue":"CORE-1","artifact":"design.md","version":2,"verdict":"approved"}`,
			item: recordDocumentID, issue: "CORE-1", fields: []string{"review"},
			before: `null`, after: `{"state":"approved","version":2}`,
			method: "POST", path: "/api/v2/artifacts/" + recordDocumentID + "/reviews", body: `{"state":"approved","version":2}`,
		},
		"a document is deleted": {
			tool: "dispatch_artifact_delete", arguments: `{"issue":"CORE-1","artifact":"design.md"}`,
			item: recordDocumentID, issue: "CORE-1", fields: []string{"deleted"},
			before: `{"deleted":false}`, after: `{"deleted":true}`,
			method: "DELETE", path: "/api/v2/artifacts/" + recordDocumentID, body: ``,
		},
		"a thread is resolved": {
			tool: "dispatch_resolve_comment", arguments: `{"comment":"` + recordThreadID + `"}`,
			item: recordThreadID, issue: "CORE-1", fields: []string{"state"},
			before: `{"state":"open"}`, after: `{"state":"resolved"}`,
			method: "PUT", path: "/api/v2/comments/" + recordThreadID + "/state", body: `{"state":"resolved"}`,
		},
		"an ask is reworded": {
			tool: "dispatch_edit_ask", arguments: `{"ask":"` + recordAskID + `","question":"Which one of the two?"}`,
			item: recordAskID, issue: "CORE-1", fields: []string{"question"},
			before: `{"question":"Which one?"}`, after: `{"question":"Which one of the two?"}`,
			method: "PATCH", path: "/api/v2/asks/" + recordAskID, body: `{"question":"Which one of the two?"}`,
		},
		"an ask is opened on an issue": {
			tool: "dispatch_ask", arguments: `{"issue":"CORE-1","question":"Which one?"}`,
			item: "CORE-1", issue: "CORE-1", fields: []string{"ask"},
			before: `null`, after: `{"question":"Which one?"}`,
			method: "POST", path: "/api/v2/issues/CORE-1/asks", body: `{"question":"Which one?"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			lookups := recordLookups()
			row := recordRow(tc.tool, tc.arguments)
			shown, err := Observe(t.Context(), lookups, row, nil)
			if err != nil {
				t.Fatalf("observe %s: %v", tc.tool, err)
			}
			if shown.Item != tc.item || shown.Issue != tc.issue {
				t.Errorf("the row acts on %q of %q, want %q of %q", shown.Item, shown.Issue, tc.item, tc.issue)
			}
			if got := joinFields(shown.Fields); got != joinFields(tc.fields) {
				t.Errorf("the row changes %s, want %s", got, joinFields(tc.fields))
			}
			checkE3JSON(t, "before", shown.Before, tc.before)
			checkE3JSON(t, "after", shown.After, tc.after)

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
			if tc.body == "" {
				if calls[0].Body != nil {
					t.Errorf("%s sends body %s, want none", tc.tool, calls[0].Body)
				}
				return
			}
			checkE3JSON(t, "body", calls[0].Body, tc.body)
		})
	}
}

// TestARecordRowIsRefusedWithoutATargetTheHolderReadsOrAValueToWrite is the control for the walk
// above: each row below must be refused, and the refusal must name why.
func TestARecordRowIsRefusedWithoutATargetTheHolderReadsOrAValueToWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		want      string
	}{
		"a document the person cannot read": {
			tool: "dispatch_artifact_rename", arguments: `{"issue":"CORE-1","artifact":"hidden.md","name":"Shown.md"}`,
			want: "the target does not exist or is not available to this person",
		},
		"a thread the person cannot read": {
			tool: "dispatch_resolve_comment", arguments: `{"comment":"01a2be39-e8b2-75ca-ad23-721d75814999"}`,
			want: "the target does not exist or is not available to this person",
		},
		"a request for changes with no reason": {
			tool: "dispatch_review", arguments: `{"issue":"CORE-1","artifact":"design.md","version":2,"verdict":"changes_requested"}`,
			want: "a request for changes needs a reason",
		},
		"a reword with no question": {
			tool: "dispatch_edit_ask", arguments: `{"ask":"` + recordAskID + `","question":"  "}`,
			want: "rewording an ask needs its new question",
		},
		"a rename with no name": {
			tool: "dispatch_artifact_rename", arguments: `{"issue":"CORE-1","artifact":"design.md"}`,
			want: `argument "name" is required`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Observe(t.Context(), recordLookups(), recordRow(tc.tool, tc.arguments), nil)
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
