//go:build !race && testhooks

package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

//nolint:paralleltest // its document holds about a million CRDT items.
func TestASettlementLeavesADocumentAtTheItemLimitLoadable(t *testing.T) {
	const typed = "Typed one.\n"
	full := newLimitedDocument(t, maxUpdateItems, limitedText+limitedAsk, typed, 1)

	settleNow(full.service, full.id)

	full.requireOwed(true, "after a settlement whose block id fits and whose repair does not")
	full.requireResumed(false, "after the refused settlement")
	waitFor(t, 30*time.Second, "the idle room to close", func() bool {
		sweepIdleRoomsNow(full.service)
		return !full.service.roomHeld(full.id)
	})
	full.requireLoads(0, 0)

	edit, err := joinedApplyOps(full.service, full.id, []model.EditOp{{Op: "replace", Find: "Kept paragraph.", With: "Edited paragraph."}}, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil || !edit.Changed {
		t.Fatalf("edit the full document: changed %t, error %v", edit.Changed, err)
	}
	settleNow(full.service, full.id)
	full.requireOwed(false, "after an edit rebuilt its history")
	if text := latestVersionMarkdown(t, full.service, full.id); !strings.HasPrefix(text, "Edited paragraph.\n") || !strings.HasSuffix(text, typed) {
		t.Errorf("the settled version reads %q, want the edit and the typed %q", text, typed)
	}
}
