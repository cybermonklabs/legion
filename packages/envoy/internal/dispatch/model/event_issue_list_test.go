package model

import (
	"encoding/json"
	"strings"
	"testing"
)

// An event written before Dispatch stored an issue's list fields, as a release before them
// serves it and as the log holds it (a null issue_list column), reads with no IssueList and
// encodes with no issue_list member, so a reader is handed the envelope it was handed before.
// An event that carries the fields keeps each one through a scan of the column and an encode, and
// keeps the three states of its resolved priority apart: a priority, null (the issue resolves
// none) and absent (unknown), which no decode turns into null. It keeps the three states of its
// ancestors apart the same way: a chain nearest first, the empty chain of a root ([]) and absent
// (unknown), and its parent, null for a root, on every member.
//
// Negative control: Ancestors tagged `omitempty` encodes a root's known empty chain with no
// ancestors member, so `[]` reads back as unknown, and the row "a root's known empty chain" fails
// with `encodes as {...,"resolved_priority":null}, want {...,"resolved_priority":null,"ancestors":[]}`.
func TestAnEventWrittenBeforeTheIssueListReadsAndEncodesWithNone(t *testing.T) {
	t.Parallel()
	const before = `{"id":7,"issue_key":"ACME-1","artifact_id":null,"project":"ACME","seq":3,` +
		`"type":"comment.created","actor":{"kind":"user","id":"alice"},"notify":true,` +
		`"created_at":"2026-10-14T09:30:00Z","payload":{"id":"c1","body":"Ship it."}}`
	var event Event
	if err := json.Unmarshal([]byte(before), &event); err != nil {
		t.Fatalf("decode an event a release before the field wrote: %v", err)
	}
	if event.IssueList != nil {
		t.Fatalf("an event with no issue_list member decodes with IssueList %+v, want none", *event.IssueList)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode it again: %v", err)
	}
	if strings.Contains(string(encoded), `"issue_list"`) {
		t.Fatalf("an event with no IssueList encodes as %s, want no issue_list member", encoded)
	}

	for name, column := range map[string][]byte{"a null column": nil, "a JSON null": []byte(`null`)} {
		event := Event{IssueList: &EventIssueList{Status: "todo"}}
		if err := event.ScanIssueList(column); err != nil {
			t.Fatalf("scan %s: %v", name, err)
		}
		if event.IssueList != nil {
			t.Errorf("%s scans as IssueList %+v, want none", name, *event.IssueList)
		}
	}

	// Each column is spelled as Postgres prints a jsonb, and each wants the member as the
	// envelope encodes it.
	for name, carried := range map[string]struct{ column, want string }{
		"a known priority": {
			column: `{"labels": ["L", "ui"], "parent": null, "status": "in_progress", "assignee": "bob", "ancestors": [], "resolved_priority": 1}`,
			want:   `{"status":"in_progress","labels":["L","ui"],"assignee":"bob","parent":null,"resolved_priority":1,"ancestors":[]}`,
		},
		"a priority known to be none beside a chain not yet filled": {
			column: `{"labels": [], "parent": null, "status": "triage", "assignee": null, "resolved_priority": null}`,
			want:   `{"status":"triage","labels":[],"assignee":null,"parent":null,"resolved_priority":null}`,
		},
		"an unknown priority and chain": {
			column: `{"labels": [], "parent": "ACME-2", "status": "triage", "assignee": null}`,
			want:   `{"status":"triage","labels":[],"assignee":null,"parent":"ACME-2"}`,
		},
		"a child's chain nearest first": {
			column: `{"labels": [], "parent": "ACME-2", "status": "todo", "assignee": null, "ancestors": ["ACME-2", "ACME-1"], "resolved_priority": 2}`,
			want:   `{"status":"todo","labels":[],"assignee":null,"parent":"ACME-2","resolved_priority":2,"ancestors":["ACME-2","ACME-1"]}`,
		},
		"a root's known empty chain": {
			column: `{"labels": [], "parent": null, "status": "todo", "assignee": null, "ancestors": [], "resolved_priority": null}`,
			want:   `{"status":"todo","labels":[],"assignee":null,"parent":null,"resolved_priority":null,"ancestors":[]}`,
		},
	} {
		var event Event
		if err := event.ScanIssueList([]byte(carried.column)); err != nil {
			t.Fatalf("scan the column of %s: %v", name, err)
		}
		if event.IssueList == nil {
			t.Fatalf("the column of %s scans as no IssueList", name)
		}
		encoded, err := json.Marshal(event.IssueList)
		if err != nil {
			t.Fatalf("encode the fields of %s: %v", name, err)
		}
		if string(encoded) != carried.want {
			t.Errorf("the column of %s encodes as %s, want %s", name, encoded, carried.want)
		}
		var again EventIssueList
		if err := json.Unmarshal(encoded, &again); err != nil {
			t.Fatalf("decode the fields of %s again: %v", name, err)
		}
		if reencoded, err := json.Marshal(again); err != nil || string(reencoded) != carried.want {
			t.Errorf("the fields of %s decode and encode again as %s (%v), want %s", name, reencoded, err, carried.want)
		}
	}
}

// An issue_list stored with no parent member - every event a release before the member wrote, and
// every one such a release writes while a newer one rolls out - reads with its parent unknown:
// it decodes and encodes again with no parent member, through a scan of the column and a decode of
// the envelope alike, never as `"parent":null`, which says the issue is a root. A known root keeps
// its null and a child its key.
//
// Negative control: Parent as a *string tagged `json:"parent"` (two states) encodes the unknown
// parent as null, and the row "no parent member" fails with
// `encodes as {"status":"todo","labels":[],"assignee":null,"parent":null}, want {"status":"todo","labels":[],"assignee":null}`.
func TestAnIssueListWithNoParentMemberKeepsItsParentUnknown(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ column, want string }{
		"no parent member": {
			column: `{"labels": [], "status": "todo", "assignee": null}`,
			want:   `{"status":"todo","labels":[],"assignee":null}`,
		},
		"a known root": {
			column: `{"labels": [], "parent": null, "status": "todo", "assignee": null}`,
			want:   `{"status":"todo","labels":[],"assignee":null,"parent":null}`,
		},
		"a child": {
			column: `{"labels": [], "parent": "ACME-2", "status": "todo", "assignee": null}`,
			want:   `{"status":"todo","labels":[],"assignee":null,"parent":"ACME-2"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var event Event
			if err := event.ScanIssueList([]byte(row.column)); err != nil || event.IssueList == nil {
				t.Fatalf("scan %s: %+v, %v", row.column, event.IssueList, err)
			}
			encoded, err := json.Marshal(event.IssueList)
			if err != nil || string(encoded) != row.want {
				t.Fatalf("encodes as %s (%v), want %s", encoded, err, row.want)
			}
			var envelope Event
			if err := json.Unmarshal([]byte(`{"id":1,"type":"comment.created","issue_list":`+row.column+`}`), &envelope); err != nil {
				t.Fatalf("decode an envelope carrying %s: %v", row.column, err)
			}
			if again, err := json.Marshal(envelope.IssueList); err != nil || string(again) != row.want {
				t.Errorf("an envelope's issue_list encodes again as %s (%v), want %s", again, err, row.want)
			}
		})
	}
}
