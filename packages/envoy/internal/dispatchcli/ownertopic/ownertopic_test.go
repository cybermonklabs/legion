package ownertopic

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestIssueTopicIsTheCanonicalSubjectUnderTheProject(t *testing.T) {
	got := Issue("DSP-12")
	want := Owner{Label: "DSP-12", Topic: "notifications.dispatch.issue.DSP.DSP-12.>"}
	if got != want {
		t.Fatalf("Issue = %+v, want %+v", got, want)
	}
}

func TestDocumentTopicIsTheDocumentSubject(t *testing.T) {
	got := Document("DSP", "notes-md")
	want := Owner{Label: "DSP/notes-md", Topic: "notifications.dispatch.document.DSP.notes-md.>"}
	if got != want {
		t.Fatalf("Document = %+v, want %+v", got, want)
	}
}

func TestCovers(t *testing.T) {
	issue := Issue("DSP-12")
	document := Document("DSP", "notes-md")
	for _, tc := range []struct {
		name  string
		topic string
		owner Owner
		want  bool
	}{
		{"the issue's own topic", "notifications.dispatch.issue.DSP.DSP-12.>", issue, true},
		{"the legacy form of the issue's topic", "notifications.dispatch.issue.DSP-12.>", issue, true},
		{"every issue of the project", "notifications.dispatch.issue.DSP.>", issue, true},
		{"every Dispatch event", "notifications.dispatch.>", issue, true},
		{"a wildcard issue key", "notifications.dispatch.issue.*.>", issue, true},
		{"another issue", "notifications.dispatch.issue.DSP.DSP-13.>", issue, false},
		{"one event type of the issue only", "notifications.dispatch.issue.DSP.DSP-12.comment.created", issue, false},
		{"the issue's subject without a tail", "notifications.dispatch.issue.DSP.DSP-12", issue, false},
		{"the document's own topic", "notifications.dispatch.document.DSP.notes-md.>", document, true},
		{"every document of the project", "notifications.dispatch.document.DSP.>", document, true},
		{"another document", "notifications.dispatch.document.DSP.plan-md.>", document, false},
		{"an issue topic for a document", "notifications.dispatch.issue.DSP.>", document, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Covers(tc.topic, tc.owner); got != tc.want {
				t.Fatalf("Covers(%q, %q) = %v, want %v", tc.topic, tc.owner.Topic, got, tc.want)
			}
		})
	}
}

func TestSubscribeLine(t *testing.T) {
	issue := Issue("DSP-12")
	if got := SubscribeLine(issue, nil, false); got != "" {
		t.Fatalf("unknown topics: %q, want none", got)
	}
	if got := SubscribeLine(issue, []string{"notifications.dispatch.issue.DSP.>"}, true); got != "" {
		t.Fatalf("covered: %q, want none", got)
	}
	want := "For every event on DSP-12: envoy_subscribe notifications.dispatch.issue.DSP.DSP-12.>"
	if got := SubscribeLine(issue, []string{"notifications.dispatch.issue.DSP.DSP-13.>"}, true); got != want {
		t.Fatalf("not covered: %q, want %q", got, want)
	}
	if got := SubscribeLine(issue, nil, true); got != want {
		t.Fatalf("no topic: %q, want %q", got, want)
	}
}

func TestNotSubscribed(t *testing.T) {
	document := Document("DSP", "notes-md")
	for _, tc := range []struct {
		name   string
		topics []string
		known  bool
		want   string
	}{
		{"unknown subscriptions", nil, false, ""},
		{"a covering subscription", []string{"notifications.dispatch.document.DSP.>"}, true, ""},
		{"no covering subscription", []string{"notifications.dispatch.issue.DSP.>"}, true, " (not subscribed to DSP/notes-md; envoy_subscribe notifications.dispatch.document.DSP.notes-md.> for every event on it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Topics: tc.topics, TopicsKnown: tc.known}
			if got := NotSubscribed(context.Background(), x, document); got != tc.want {
				t.Fatalf("NotSubscribed = %q, want %q", got, tc.want)
			}
		})
	}
}
