package changeplan

import (
	"strings"
	"testing"
)

func markSource() scripted {
	return scripted{
		people:  []Person{{Email: "ada@example.com", Name: "Ada"}, {Email: "bo@example.com", Name: "Bo"}},
		yes:     map[string]bool{"op:mark": true},
		choices: map[string]string{},
		unsure:  map[string]bool{},
	}
}

const markMessageID = "f1e2d3c4-0000-4000-8000-000000000001"

// TestARequestForARecordBesideTheWorkPlansItsOwnOperation holds each record the bar writes
// beside the work to the arguments its route takes, from scripted judgments.
func TestARequestForARecordBesideTheWorkPlansItsOwnOperation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		issue   string
		yes     map[string]bool
		choices map[string]string
		tool    string
		want    string
	}{
		"a priority is opened": {
			words:   `open a priority merge-queue called "The merge queue"`,
			choices: map[string]string{"mark_operation": "priority_open"},
			tool:    "dispatch_priority",
			want:    `{"priority":"merge-queue","title":"The merge queue"}`,
		},
		"a priority is closed": {
			words:   "close the merge-queue priority",
			yes:     map[string]bool{"close": true},
			choices: map[string]string{"mark_operation": "priority_update"},
			tool:    "dispatch_priority_update",
			want:    `{"priority":"merge-queue","remove":true}`,
		},
		"a priority is given to a person": {
			words:   "give the merge-queue priority to Bo",
			yes:     map[string]bool{"owner": true},
			choices: map[string]string{"mark_operation": "priority_update", "person": "bo@example.com"},
			tool:    "dispatch_priority_update",
			want:    `{"owner":"bo@example.com","priority":"merge-queue"}`,
		},
		"a check result is retracted": {
			words:   `retract the result f1e2d3c4-0000-4000-8000-000000000003, "the run was wrong"`,
			choices: map[string]string{"mark_operation": "result_retract"},
			tool:    "dispatch_result",
			want:    `{"reason":"the run was wrong","retract":"f1e2d3c4-0000-4000-8000-000000000003"}`,
		},
		"an agent's turn is stopped": {
			words:   "stop turn 3 of f1e2d3c4-0000-4000-8000-000000000004",
			choices: map[string]string{"mark_operation": "interrupt"},
			tool:    "dispatch_interrupt",
			want:    `{"session":"f1e2d3c4-0000-4000-8000-000000000004","turn":"3"}`,
		},
		"a decision is agreed with": {
			words:   `agree with the decision "one-queue"`,
			issue:   "DEMO-1",
			choices: map[string]string{"mark_operation": "decision_agree"},
			tool:    "dispatch_decision_agree",
			want:    `{"decision":"one-queue","issue":"DEMO-1"}`,
		},
		"the whole Inbox is marked read": {
			words:   "mark my Inbox read",
			choices: map[string]string{"mark_operation": "inbox_mark"},
			tool:    "dispatch_inbox_mark",
			want:    `{}`,
		},
		"one thread of the Inbox is marked read": {
			words:   "mark the thread 7f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c read",
			issue:   "DEMO-1",
			yes:     map[string]bool{"one": true},
			choices: map[string]string{"mark_operation": "inbox_mark"},
			tool:    "dispatch_inbox_mark",
			want:    `{"item":"7f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c"}`,
		},
		"a session stops following an issue": {
			words:   "take f1e2d3c4-0000-4000-8000-000000000004 off DEMO-1",
			issue:   "DEMO-1",
			choices: map[string]string{"mark_operation": "unsubscribe"},
			tool:    "dispatch_unsubscribe",
			want:    `{"issue":"DEMO-1","session":"f1e2d3c4-0000-4000-8000-000000000004"}`,
		},
		"a message is deleted": {
			words:   "delete the message " + markMessageID,
			choices: map[string]string{"mark_operation": "message_delete"},
			tool:    "dispatch_delete_message",
			want:    `{"message":"` + markMessageID + `"}`,
		},
		"a message's words are corrected": {
			words:   `correct the message ` + markMessageID + ` to say "Read this instead."`,
			choices: map[string]string{"mark_operation": "message_edit"},
			tool:    "dispatch_edit_message",
			want:    `{"body":"Read this instead.","message":"` + markMessageID + `"}`,
		},
		"a message is sent to its agent again": {
			words:   "send the message " + markMessageID + " again",
			choices: map[string]string{"mark_operation": "message_again", "delivery": "aside"},
			tool:    "dispatch_message_delivery",
			want:    `{"delivery":"aside","message":"` + markMessageID + `"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := markSource()
			if tc.issue != "" {
				source.issues = map[string]Issue{tc.issue: {Key: tc.issue, Project: "DEMO", Title: "Login"}}
			}
			for id, answer := range tc.yes {
				source.yes[id] = answer
			}
			for id, answer := range tc.choices {
				source.choices[id] = answer
			}
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: tc.issue, Project: "DEMO"})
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
				t.Error("the plan says nothing about what it writes")
			}
		})
	}
}

// TestAMarkRequestAsksRatherThanGuesses is the control: where a judgment is unsure, or the
// request leaves out what the route needs, the planner asks and plans nothing.
func TestAMarkRequestAsksRatherThanGuesses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		issue   string
		yes     map[string]bool
		choices map[string]string
		unsure  map[string]bool
		want    string
	}{
		"which record is meant": {
			words:   "sort out my Inbox and the queue",
			choices: map[string]string{"mark_operation": "inbox_mark"},
			unsure:  map[string]bool{"mark_operation": true},
			want:    "I can open or change a priority",
		},
		"which result is retracted": {
			words:   "retract that result",
			choices: map[string]string{"mark_operation": "result_retract"},
			want:    "Which check result should I retract",
		},
		"why the result is retracted": {
			words:   "retract the result f1e2d3c4-0000-4000-8000-000000000003",
			choices: map[string]string{"mark_operation": "result_retract"},
			want:    "Why is the result retracted",
		},
		"which turn is stopped": {
			words:   "stop f1e2d3c4-0000-4000-8000-000000000004",
			choices: map[string]string{"mark_operation": "interrupt"},
			want:    "Which turn should I stop",
		},
		"which priority is meant": {
			words:   "close that priority",
			yes:     map[string]bool{"close": true},
			choices: map[string]string{"mark_operation": "priority_update"},
			want:    "Which priority do you mean",
		},
		"which thread of the Inbox is meant": {
			words:   "mark that thread read",
			yes:     map[string]bool{"one": true},
			choices: map[string]string{"mark_operation": "inbox_mark"},
			want:    "Which thread of the Inbox do you mean",
		},
		"agreement cannot be taken back": {
			words:   "take back my agreement with the one-queue decision of DEMO-1",
			issue:   "DEMO-1",
			yes:     map[string]bool{"remove": true},
			choices: map[string]string{"mark_operation": "decision_agree"},
			want:    "has no way to take it back",
		},
		"which message is meant": {
			words:   "delete that message",
			choices: map[string]string{"mark_operation": "message_delete"},
			want:    "Which message do you mean",
		},
		"what the correction should say": {
			words:   "correct the message " + markMessageID,
			choices: map[string]string{"mark_operation": "message_edit"},
			want:    "What should the message say",
		},
		"a record the bar needs more for": {
			words:   "record a deploy of acme/ferry",
			choices: map[string]string{"mark_operation": "other_record"},
			want:    "I can record a check result",
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := markSource()
			if tc.issue != "" {
				source.issues = map[string]Issue{tc.issue: {Key: tc.issue, Project: "DEMO", Title: "Login"}}
			}
			for id, answer := range tc.yes {
				source.yes[id] = answer
			}
			for id, answer := range tc.choices {
				source.choices[id] = answer
			}
			for id, answer := range tc.unsure {
				source.unsure[id] = answer
			}
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: tc.issue, Project: "DEMO"})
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

// TestARequestAboutAnIssueReachesNoMarkOperation is the quiet false positive beside the walk
// above: with the mark judgment answered no, nothing of this file runs.
func TestARequestAboutAnIssueReachesNoMarkOperation(t *testing.T) {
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
		for _, mark := range []string{"dispatch_priority", "dispatch_inbox_mark", "dispatch_interrupt",
			"dispatch_unsubscribe", "dispatch_delete_message", "dispatch_edit_message"} {
			if change.Tool == mark {
				t.Errorf("a request about an issue planned %s", change.Tool)
			}
		}
	}
}
