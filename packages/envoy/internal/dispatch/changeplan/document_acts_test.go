package changeplan

import (
	"strings"
	"testing"
)

func recordSource() scripted {
	return scripted{
		issues: map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
		people: []Person{{Email: "ada@example.com", Name: "Ada"}},
		records: map[string][]Record{"DEMO-1": {
			{ID: "a1", Kind: documentRecord, Name: "Plan", Version: 3},
			{ID: "c1", Kind: threadRecord, Name: "the handle stays", State: "open"},
			{ID: "k1", Kind: askRecord, Name: "Which handle?", State: "open"},
		}},
		yes:     map[string]bool{"op:record": true},
		choices: map[string]string{},
		unsure:  map[string]bool{},
		titles:  `{"text":"the words"}`,
	}
}

// TestARequestToChangeADocumentAThreadOrAnAskPlansItsOwnOperation holds each record operation to
// the arguments its route takes, from scripted judgments.
func TestARequestToChangeADocumentAThreadOrAnAskPlansItsOwnOperation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		choices map[string]string
		tool    string
		want    string
	}{
		"renaming a document": {
			words:   `rename the plan to "Login plan"`,
			choices: map[string]string{recordPick: "document_rename"},
			tool:    "dispatch_artifact_rename",
			want:    `{"artifact":"a1","issue":"DEMO-1","name":"Login plan"}`,
		},
		"deleting a document": {
			words:   "delete the plan",
			choices: map[string]string{recordPick: "document_delete"},
			tool:    "dispatch_artifact_delete",
			want:    `{"artifact":"a1","issue":"DEMO-1"}`,
		},
		"asking a person to approve a document": {
			words:   "ask for approval of the plan",
			choices: map[string]string{recordPick: "document_approval"},
			tool:    "dispatch_request_approval",
			want:    `{"artifact":"a1","issue":"DEMO-1","summary":"the words"}`,
		},
		"recording a verdict on a document": {
			words:   "the plan looks good to me",
			choices: map[string]string{recordPick: "document_review", "verdict": "approved"},
			tool:    "dispatch_review",
			want:    `{"artifact":"a1","issue":"DEMO-1","verdict":"approved","version":3}`,
		},
		"asking for changes to a document": {
			words:   "the plan needs more on the rollout",
			choices: map[string]string{recordPick: "document_review", "verdict": "changes_requested"},
			tool:    "dispatch_review",
			want:    `{"artifact":"a1","issue":"DEMO-1","reason":"the words","verdict":"changes_requested","version":3}`,
		},
		"recording the plan review's approval": {
			words:   "the plan review approves the plan",
			choices: map[string]string{recordPick: "document_plan"},
			tool:    "dispatch_plan_approve",
			want:    `{"artifact":"a1","issue":"DEMO-1","version":3}`,
		},
		"rebuilding a document": {
			words:   "rebuild the plan from its file",
			choices: map[string]string{recordPick: "document_rebuild"},
			tool:    "dispatch_artifact_rebuild",
			want:    `{"artifact":"a1","issue":"DEMO-1"}`,
		},
		"naming a document's version": {
			words:   "name this version of the plan",
			choices: map[string]string{recordPick: "document_version"},
			tool:    "dispatch_artifact_version",
			want:    `{"artifact":"a1","issue":"DEMO-1","summary":"the words"}`,
		},
		"resolving a comment thread": {
			words:   "that comment is addressed",
			choices: map[string]string{recordPick: "thread_resolve"},
			tool:    "dispatch_resolve_comment",
			want:    `{"comment":"c1"}`,
		},
		"reopening a comment thread": {
			words:   "reopen that comment",
			choices: map[string]string{recordPick: "thread_reopen"},
			tool:    "dispatch_reopen_comment",
			want:    `{"comment":"c1"}`,
		},
		"accepting a suggestion": {
			words:   "take that suggestion",
			choices: map[string]string{recordPick: "suggestion_accept"},
			tool:    "dispatch_accept_suggestion",
			want:    `{"comment":"c1"}`,
		},
		"rejecting a suggestion": {
			words:   "leave that suggestion",
			choices: map[string]string{recordPick: "suggestion_reject"},
			tool:    "dispatch_reject_suggestion",
			want:    `{"comment":"c1"}`,
		},
		"correcting a comment": {
			words:   "fix my comment",
			choices: map[string]string{recordPick: "comment_edit"},
			tool:    "dispatch_edit_comment",
			want:    `{"body":"the words","comment":"c1"}`,
		},
		"deleting a comment": {
			words:   "delete my comment",
			choices: map[string]string{recordPick: "comment_delete"},
			tool:    "dispatch_delete_comment",
			want:    `{"comment":"c1"}`,
		},
		"sending a comment to its agent again": {
			words:   "send that comment to the agent again",
			choices: map[string]string{recordPick: "comment_deliver", "delivery": "steer"},
			tool:    "dispatch_comment_deliver",
			want:    `{"comment":"c1","delivery":"steer"}`,
		},
		"putting a question to a person": {
			words:   "ask Ada which handle to keep",
			choices: map[string]string{recordPick: "ask_open"},
			tool:    "dispatch_ask",
			want:    `{"issue":"DEMO-1","question":"the words"}`,
		},
		"rewording an open question": {
			words:   "correct my question",
			choices: map[string]string{recordPick: "ask_reword"},
			tool:    "dispatch_edit_ask",
			want:    `{"ask":"k1","question":"the words"}`,
		},
		"retracting an open question": {
			words:   "never mind my question",
			choices: map[string]string{recordPick: "ask_resolve", "resolution": "retracted"},
			tool:    "dispatch_resolve_ask",
			want:    `{"ask":"k1","kind":"retracted","reason":"the words"}`,
		},
		"declining an approval": {
			words:   "I will not approve that",
			choices: map[string]string{recordPick: "ask_decline"},
			tool:    "dispatch_decline_ask",
			want:    `{"ask":"k1","reason":"the words"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := recordSource()
			for id, answer := range tc.choices {
				source.choices[id] = answer
			}
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Issue: "DEMO-1", Project: "DEMO"})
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

// TestARecordRowPicksTheOneTheRequestNames holds the row to the typed judgment where the issue
// holds more than one of its kind.
func TestARecordRowPicksTheOneTheRequestNames(t *testing.T) {
	t.Parallel()
	source := recordSource()
	source.records["DEMO-1"] = append(source.records["DEMO-1"], Record{ID: "a2", Kind: documentRecord, Name: "Verification", Version: 1})
	source.choices[recordPick] = "document_delete"
	source.choices[recordRow] = "a2"
	outcome, err := Plan(t.Context(), source, Request{Words: "delete the verification document", Issue: "DEMO-1", Project: "DEMO"})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if outcome.Proposal == nil || len(outcome.Proposal.Changes) != 1 {
		t.Fatalf("outcome = %+v, want one change", outcome)
	}
	if got := string(outcome.Proposal.Changes[0].Arguments); got != `{"artifact":"a2","issue":"DEMO-1"}` {
		t.Errorf("the change is %s, want the document the request names", got)
	}
}

// TestARecordRequestAsksRatherThanGuesses is the control: where a judgment is unsure, where the
// issue holds nothing of the kind, or where the request leaves out what the route needs, the
// planner asks and plans nothing.
func TestARecordRequestAsksRatherThanGuesses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words   string
		issue   string
		choices map[string]string
		unsure  map[string]bool
		empty   bool
		more    bool
		titles  string
		want    string
	}{
		"which change is meant": {
			words:   "sort out the plan",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "document_delete"},
			unsure:  map[string]bool{recordPick: true},
			want:    "I can rename, delete, rebuild or name a version of a document",
		},
		"which issue holds it": {
			words:   "delete the plan",
			choices: map[string]string{recordPick: "document_delete"},
			want:    "Which issue holds it?",
		},
		"which document is meant": {
			words:   "delete that document",
			issue:   "DEMO-1",
			more:    true,
			choices: map[string]string{recordPick: "document_delete", recordRow: "a1"},
			unsure:  map[string]bool{recordRow: true},
			want:    "Which document do you mean?",
		},
		"the issue holds none of the kind": {
			words:   "resolve that comment",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "thread_resolve"},
			empty:   true,
			want:    "I find no comment there to change",
		},
		"the new name is missing": {
			words:   "rename the plan",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "document_rename"},
			want:    "What should Plan be called?",
		},
		"the words to write are missing": {
			words:   "fix my comment",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "comment_edit"},
			titles:  `{"text":""}`,
			want:    "What should the comment say?",
		},
		"which verdict is recorded": {
			words:   "I read the plan",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "document_review", "verdict": "approved"},
			unsure:  map[string]bool{"verdict": true},
			want:    "Is Plan approved, or are changes asked for?",
		},
		"how the question closes": {
			words:   "close my question",
			issue:   "DEMO-1",
			choices: map[string]string{recordPick: "ask_resolve", "resolution": "resolved"},
			unsure:  map[string]bool{"resolution": true},
			want:    "retracted, or closed as settled",
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := recordSource()
			if tc.empty {
				source.records = map[string][]Record{}
			}
			if tc.more {
				source.records["DEMO-1"] = append(source.records["DEMO-1"], Record{ID: "a2", Kind: documentRecord, Name: "Verification", Version: 1})
			}
			if tc.titles != "" {
				source.titles = tc.titles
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

// TestARequestAboutAnIssueReachesNoRecordOperation is the quiet false positive beside the walk
// above: with the record judgment answered no, nothing of this file runs.
func TestARequestAboutAnIssueReachesNoRecordOperation(t *testing.T) {
	t.Parallel()
	source := scripted{
		issues:  map[string]Issue{"DEMO-1": {Key: "DEMO-1", Project: "DEMO", Title: "Login"}},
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
		for operation, act := range recordActs {
			if change.Tool == act.tool {
				t.Errorf("a request about an issue planned %s, the tool of %s", change.Tool, operation)
			}
		}
	}
}
