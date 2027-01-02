package subscribe_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

const issueSuffix = " (not subscribed to DSP-42; envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.> for every event on it)"

func known(topics ...string) *cmdtest.Exec {
	return &cmdtest.Exec{Topics: topics, TopicsKnown: true}
}

func TestIssueTopicNamesTheIssueUnderItsProject(t *testing.T) {
	got := subscribe.IssueTopic("DSP-42")
	want := subscribe.Owner{Label: "DSP-42", Topic: "notifications.dispatch.issue.DSP.DSP-42.>"}
	if got != want {
		t.Fatalf("IssueTopic = %+v, want %+v", got, want)
	}
}

func TestDocumentTopicNamesTheDocumentUnderItsProject(t *testing.T) {
	got := subscribe.DocumentTopic("CORE", "runbook-md")
	want := subscribe.Owner{Label: "CORE/runbook-md", Topic: "notifications.dispatch.document.CORE.runbook-md.>"}
	if got != want {
		t.Fatalf("DocumentTopic = %+v, want %+v", got, want)
	}
}

func TestNotSubscribedCoversAsTheListenerMatches(t *testing.T) {
	ctx := context.Background()
	issue := subscribe.IssueTopic("DSP-42")
	for _, topic := range []string{
		"notifications.dispatch.issue.DSP-42.>",
		"notifications.dispatch.issue.DSP.DSP-42.>",
		"notifications.dispatch.issue.*.>",
		"notifications.dispatch.issue.>",
		"notifications.dispatch.>",
		"notifications.>",
		">",
	} {
		if got := subscribe.NotSubscribed(ctx, known(topic), issue); got != "" {
			t.Errorf("%s: suffix %q, want none since the topic covers the issue", topic, got)
		}
	}
	for _, topic := range []string{
		"notifications.dispatch.issue.DSP-42",
		"notifications.dispatch.issue.DSP.>",
		"notifications.dispatch.issue.*.DSP-42.>",
		"notifications.dispatch.issue.DSP.*.>",
		"notifications.dispatch.issue.DSP-42.*",
		"notifications.dispatch.issue.DSP-42.ask.>",
		"notifications.dispatch.issue.DSP-4.>",
		"notifications.dispatch.issue.DSP-420.>",
		"notifications.dispatch.issue.DSP-42.comment.created",
		"notifications.dispatch.document.DSP.spec.>",
		"notifications.agent.ses-1",
		"notifications.role.reviewer",
	} {
		if got := subscribe.NotSubscribed(ctx, known(topic), issue); got != issueSuffix {
			t.Errorf("%s: suffix %q, want %q", topic, got, issueSuffix)
		}
	}
}

func TestNotSubscribedToADocument(t *testing.T) {
	ctx := context.Background()
	document := subscribe.DocumentTopic("CORE", "runbook-md")
	for _, topic := range []string{"notifications.dispatch.document.CORE.runbook-md.>", "notifications.dispatch.document.CORE.*.>"} {
		if got := subscribe.NotSubscribed(ctx, known(topic), document); got != "" {
			t.Errorf("%s: suffix %q, want none", topic, got)
		}
	}
	want := " (not subscribed to CORE/runbook-md; envoy_subscribe notifications.dispatch.document.CORE.runbook-md.> for every event on it)"
	if got := subscribe.NotSubscribed(ctx, known("notifications.dispatch.issue.>"), document); got != want {
		t.Errorf("suffix %q, want %q", got, want)
	}
}

func TestNotSubscribedNeedsAKnownInterest(t *testing.T) {
	ctx := context.Background()
	issue := subscribe.IssueTopic("DSP-42")
	if got := subscribe.NotSubscribed(ctx, &cmdtest.Exec{}, issue); got != "" {
		t.Errorf("unknown interest: suffix %q, want none", got)
	}
	if got := subscribe.Line(ctx, &cmdtest.Exec{}, issue); got != "" {
		t.Errorf("unknown interest: line %q, want none", got)
	}
	if got := subscribe.NotSubscribed(ctx, known(), issue); got != issueSuffix {
		t.Errorf("no topic: suffix %q, want %q", got, issueSuffix)
	}
}

func TestLineNamesTheTopicToSubscribe(t *testing.T) {
	ctx := context.Background()
	issue := subscribe.IssueTopic("DSP-42")
	want := "For every event on DSP-42: envoy_subscribe notifications.dispatch.issue.DSP.DSP-42.>"
	if got := subscribe.Line(ctx, known("notifications.role.reviewer"), issue); got != want {
		t.Errorf("line %q, want %q", got, want)
	}
	if got := subscribe.Line(ctx, known("notifications.dispatch.issue.DSP-42.>"), issue); got != "" {
		t.Errorf("covered: line %q, want none", got)
	}
}
