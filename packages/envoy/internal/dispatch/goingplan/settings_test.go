package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func settingLookups(seen *[]string) Lookups {
	return Lookups{
		Person:    Holder{Kind: "user", ID: "ada@example.com"},
		SessionID: "session-1",
		Read: func(_ context.Context, kind, reference string) (json.RawMessage, error) {
			*seen = append(*seen, kind+" "+reference)
			switch {
			case kind == "project" && reference == "CORE":
				return json.RawMessage(`{"key":"CORE","default_assignee":"ada@example.com","default_repository":"acme/core",
					"proven_sessions":false,"owner":"ada@example.com","visibility":"public","people":["bo@example.com"]}`), nil
			case kind == "person" && reference == "bo@example.com":
				return json.RawMessage(`{"login":"bo@example.com","member_kind":"full"}`), nil
			}
			return nil, Refusal{Reason: "the target does not exist or is not available to this person"}
		},
	}
}

func settingRow(tool, arguments string) Row {
	return Row{Tool: tool, Class: registeredWrites[tool].Class, Arguments: json.RawMessage(arguments)}
}

// TestASettingRowTakesThePersonsOwnRouteAndShowsWhatChanges holds every setting operation to
// the route the person's own click takes, and to naming what each change leaves behind. A
// change of what the person cannot read is the control: it must be refused, not planned.
func TestASettingRowTakesThePersonsOwnRouteAndShowsWhatChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		item      string
		fields    []string
		before    string
		after     string
		method    string
		path      string
		body      string
	}{
		"a project is created": {
			tool: "dispatch_project", arguments: `{"key":"new","name":"New"}`,
			item: "NEW", fields: []string{"project"}, before: `null`, after: `{"key":"new","name":"New"}`,
			method: "POST", path: "/api/v2/projects", body: `{"key":"new","name":"New"}`,
		},
		"a project's default repository is cleared": {
			tool: "dispatch_project_update", arguments: `{"project":"CORE","default_repository":null}`,
			item: "CORE", fields: []string{"default_repository"},
			before: `{"default_repository":"acme/core"}`, after: `{"default_repository":null}`,
			method: "PATCH", path: "/api/v2/projects/CORE", body: `{"default_repository":null}`,
		},
		"a project is given to another person": {
			tool: "dispatch_project_access", arguments: `{"project":"CORE","owner":"bo@example.com"}`,
			item: "CORE", fields: []string{"owner"},
			before: `{"owner":"ada@example.com"}`, after: `{"owner":"bo@example.com"}`,
			method: "PUT", path: "/api/v2/projects/CORE/access", body: `{"owner":"bo@example.com"}`,
		},
		"a person is taken off a project's list": {
			tool: "dispatch_project_member", arguments: `{"project":"CORE","person":"bo@example.com","remove":true}`,
			item: "CORE", fields: []string{"listed"},
			before: `{"listed":true}`, after: `{"listed":false}`,
			method: "DELETE", path: "/api/v2/projects/CORE/access/persons/bo@example.com", body: ``,
		},
		"a person is made a restricted member": {
			tool: "dispatch_member_kind", arguments: `{"person":"bo@example.com","member_kind":"restricted"}`,
			item: "bo@example.com", fields: []string{"member_kind"},
			before: `{"member_kind":"full"}`, after: `{"member_kind":"restricted"}`,
			method: "PUT", path: "/api/v2/members/bo@example.com", body: `{"member_kind":"restricted"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			lookups := settingLookups(&seen)
			row := settingRow(tc.tool, tc.arguments)
			shown, err := Observe(t.Context(), lookups, row, nil)
			if err != nil {
				t.Fatalf("observe %s: %v", tc.tool, err)
			}
			if shown.Item != tc.item {
				t.Errorf("the row acts on %q, want %q", shown.Item, tc.item)
			}
			if shown.Issue != "" {
				t.Errorf("the row names issue %q, want none", shown.Issue)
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
			} else {
				checkE3JSON(t, "body", calls[0].Body, tc.body)
			}
		})
	}
}

func joinFields(fields []string) string {
	out, _ := json.Marshal(fields)
	return string(out)
}

// TestASettingRowIsRefusedWithoutATargetTheHolderReadsOrAValueToWrite is the control for the
// walk above: each row below must be refused, and the refusal must name why.
func TestASettingRowIsRefusedWithoutATargetTheHolderReadsOrAValueToWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		arguments string
		want      string
	}{
		"a project the person cannot read": {
			tool: "dispatch_project_update", arguments: `{"project":"HIDDEN","proven_sessions":true}`,
			want: "the target does not exist or is not available to this person",
		},
		"an update that names no setting": {
			tool: "dispatch_project_update", arguments: `{"project":"CORE"}`,
			want: "name a setting to change: default_assignee, default_repository or proven_sessions",
		},
		"an access change that names neither owner nor visibility": {
			tool: "dispatch_project_access", arguments: `{"project":"CORE"}`,
			want: "name the owner to give the project to, the visibility to set, or both",
		},
		"a create that names no key": {
			tool: "dispatch_project", arguments: `{"name":"New"}`,
			want: `argument "key" is required`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			_, err := Observe(t.Context(), settingLookups(&seen), settingRow(tc.tool, tc.arguments), nil)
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
