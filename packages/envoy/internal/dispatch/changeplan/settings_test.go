package changeplan

import (
	"strings"
	"testing"
)

func settingSource() scripted {
	return scripted{
		people:  []Person{{Email: "ada@example.com", Name: "Ada"}, {Email: "bo@example.com", Name: "Bo"}},
		yes:     map[string]bool{"op:setting": true},
		choices: map[string]string{},
		unsure:  map[string]bool{},
	}
}

// TestARequestToChangeHowDispatchIsSetUpPlansItsOwnOperation holds each setting operation to
// the arguments its route takes, from scripted judgments.
func TestARequestToChangeHowDispatchIsSetUpPlansItsOwnOperation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		yes     map[string]bool
		choices map[string]string
		tool    string
		want    string
	}{
		"the project's default assignee": {
			words:   "unassigned work in DEMO should go to Ada",
			yes:     map[string]bool{"assignee": true},
			choices: map[string]string{"setting_operation": "project_update", "person": "ada@example.com"},
			tool:    "dispatch_project_update",
			want:    `{"default_assignee":"ada@example.com","project":"DEMO"}`,
		},
		"the project's default repository": {
			words:   "issues in DEMO should default to acme/demo",
			yes:     map[string]bool{"repository": true},
			choices: map[string]string{"setting_operation": "project_update"},
			tool:    "dispatch_project_update",
			want:    `{"default_repository":"acme/demo","project":"DEMO"}`,
		},
		"giving the project away": {
			words:   "give DEMO to Bo and make it public",
			yes:     map[string]bool{"owner": true},
			choices: map[string]string{"setting_operation": "project_access", "person": "bo@example.com", "visibility": "public"},
			tool:    "dispatch_project_access",
			want:    `{"owner":"bo@example.com","project":"DEMO","visibility":"public"}`,
		},
		"naming a person on the list": {
			words:   "let Bo see DEMO",
			choices: map[string]string{"setting_operation": "project_member", "person": "bo@example.com"},
			tool:    "dispatch_project_member",
			want:    `{"person":"bo@example.com","project":"DEMO"}`,
		},
		"taking a person off the list": {
			words:   "Bo should not see DEMO any more",
			yes:     map[string]bool{"remove": true},
			choices: map[string]string{"setting_operation": "project_member", "person": "bo@example.com"},
			tool:    "dispatch_project_member",
			want:    `{"person":"bo@example.com","project":"DEMO","remove":true}`,
		},
		"a person's member kind": {
			words:   "make Bo a full member",
			choices: map[string]string{"setting_operation": "member_kind", "person": "bo@example.com", "kind": "full"},
			tool:    "dispatch_member_kind",
			want:    `{"member_kind":"full","person":"bo@example.com"}`,
		},
		"a new project": {
			words:   `create a project NOVA called "Nova"`,
			choices: map[string]string{"setting_operation": "project_create"},
			tool:    "dispatch_project",
			want:    `{"key":"NOVA","name":"Nova"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := settingSource()
			for id, answer := range tc.yes {
				source.yes[id] = answer
			}
			for id, answer := range tc.choices {
				source.choices[id] = answer
			}
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words})
			if err != nil {
				t.Fatalf("plan %q: %v", tc.words, err)
			}
			if outcome.Proposal == nil || len(outcome.Proposal.Changes) != 1 {
				t.Fatalf("outcome = %+v, want one change of %s", outcome, tc.tool)
			}
			change := outcome.Proposal.Changes[0]
			if change.Tool != tc.tool {
				t.Errorf("the plan calls %s, want %s", change.Tool, tc.tool)
			}
			if got := string(change.Arguments); got != tc.want {
				t.Errorf("the change is %s, want %s", got, tc.want)
			}
			if outcome.Proposal.Summary == "" {
				t.Error("the plan says nothing about what it changes")
			}
		})
	}
}

// TestASettingRequestAsksRatherThanGuesses is the control: where a judgment is unsure, or the
// request leaves out what the route needs, the planner asks and plans nothing.
func TestASettingRequestAsksRatherThanGuesses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		yes     map[string]bool
		choices map[string]string
		unsure  map[string]bool
		want    string
	}{
		"which change is meant": {
			words:   "sort out DEMO",
			choices: map[string]string{"setting_operation": "project_access"},
			unsure:  map[string]bool{"setting_operation": true},
			want:    "I can create a project",
		},
		"which project is meant": {
			words:   "let Bo see DEMO and OPS",
			choices: map[string]string{"setting_operation": "project_member", "person": "bo@example.com"},
			want:    "Which project do you mean",
		},
		"which person is meant": {
			words:   "let them see DEMO",
			choices: map[string]string{"setting_operation": "project_member", "person": "ada@example.com"},
			unsure:  map[string]bool{"person": true},
			want:    "Which person do you mean?",
		},
		"which repository is meant": {
			words:   "change the default repository of DEMO",
			yes:     map[string]bool{"repository": true},
			choices: map[string]string{"setting_operation": "project_update"},
			want:    "Which repository should DEMO take by default",
		},
		"nothing to change on the project": {
			words:   "look at DEMO's settings",
			choices: map[string]string{"setting_operation": "project_update"},
			want:    "What should change about DEMO",
		},
		"the new project has no key or name": {
			words:   "create a project for the new team",
			choices: map[string]string{"setting_operation": "project_create"},
			want:    "Which key should the new project take",
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := settingSource()
			for id, answer := range tc.yes {
				source.yes[id] = answer
			}
			for id, answer := range tc.choices {
				source.choices[id] = answer
			}
			for id, answer := range tc.unsure {
				source.unsure[id] = answer
			}
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words})
			if err != nil {
				t.Fatalf("plan %q: %v", tc.words, err)
			}
			if outcome.Proposal != nil {
				t.Fatalf("the plan proposes %+v, want a question saying %q", outcome.Proposal, tc.want)
			}
			if !strings.Contains(outcome.Question, tc.want) {
				t.Errorf("the question is %q, want it to say %q", outcome.Question, tc.want)
			}
		})
	}
}

// TestARequestAboutAnIssueReachesNoSettingOperation is the quiet false positive beside the
// walk above: with the setting judgment answered no, nothing of this file runs.
func TestARequestAboutAnIssueReachesNoSettingOperation(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		people:  []Person{{Email: "ada@example.com", Name: "Ada"}},
		yes:     map[string]bool{"op:status": true},
		choices: map[string]string{"status:DEMO-1": "done"},
	}
	outcome, err := Plan(t.Context(), source, Request{Words: "close DEMO-1", Project: "DEMO"})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if outcome.Proposal == nil {
		t.Fatalf("outcome = %+v, want the issue's own change", outcome)
	}
	for _, change := range outcome.Proposal.Changes {
		if strings.HasPrefix(change.Tool, "dispatch_project") || change.Tool == "dispatch_member_kind" {
			t.Errorf("a request about an issue planned %s", change.Tool)
		}
	}
}
