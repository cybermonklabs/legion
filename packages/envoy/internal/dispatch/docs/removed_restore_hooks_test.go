//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAnUploadRefusedAtItsRecordHoldsNoRoomRemovalItDecided(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	issue := newSpecIssue(t, head+specAskBlock("q-own", "Which store holds the corpus?"))
	ask := issue.answer(issue.spec, "q-own", "The database we run.")
	browserReplaceText(t, issue.service, issue.spec, head, model.Actor{Kind: "user", ID: "alice"})
	base := liveDocumentToken(t, issue.service, issue.spec)
	failed := false
	issue.service.OnWriteSchemaCheckForTest(func() {
		if !failed {
			failed = true
			issue.service.failRoom(issue.spec, errors.New("test: the room fails between the upload's step and its record"))
		}
	})
	testcleanup.Add(t, func() { issue.service.OnWriteSchemaCheckForTest(nil) })
	ctx := context.Background()
	tx, err := issue.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := issue.service.Join(ctx, tx)
	defer ledger.Discard()
	agent := model.Actor{Kind: "session", ID: "session-record-refusal"}
	if _, err := issue.service.ReplaceText(joined, issue.spec, strings.Replace(head, "holds the corpus", "holds the whole corpus", 1), agent, base); err == nil || !failed {
		t.Fatalf("the upload whose room failed before its record answered %v (room failed %t), want it refused", err, failed)
	}
	if ledger.holdsRemoval(issue.spec, ask) {
		t.Errorf("the upload refused at its record holds the room's removal of %s, want none", ask)
	}
}
