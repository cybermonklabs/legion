package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEditNoticeAnAnswerInAnItemStoredSpacedSendsNone(t *testing.T) {
	t.Parallel()
	const spaced = "- Listed.\n  :::ask{#decision urgency=\"high\" multiple=\"false\" state=\"open\"}\n" +
		"  Which one?\n\n  - A\n  - B\n  :::\n- Second.\n"
	const answered = "- Listed.\n  :::ask{#decision urgency=\"high\" multiple=\"false\" state=\"answered\"" +
		" answered_by=\"alice@example.com\" answered_at=\"2026-11-02T05:00:00Z\" selected=\"[&#x22;A&#x22;]\"}\n" +
		"  Which one?\n  - A\n  - B\n  :::\n- Second.\n"
	service, _ := newTestService(t)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	document := createIssueDocument(t, service.store, 2, spaced)
	addPersonsVersion(t, service.store, document, 2, answered, alice)
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("sweep after an answer in an item stored spaced = %d sent, %v; want none sent", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("the answer sent %d edit notices, want none: %+v", len(edits), edits)
	}
}
