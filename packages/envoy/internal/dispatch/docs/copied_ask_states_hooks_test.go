//go:build testhooks

package docs

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestACopyAndItsSourcesAnswerTakingTheCopyLockInEitherOrderBothFinish(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"answer first", "settlement first"} {
		t.Run(order, func(t *testing.T) {
			service, _ := newTestService(t)
			service.settle, service.settlementLimits.giveWay = time.Hour, time.Millisecond
			ctx := testwait.Context(t)
			shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			original := createProjectDocument(t, service.store, "# Original")
			seedServiceText(t, service, original, "Context\n\n"+shared)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "shared")
			copied := createProjectDocument(t, service.store, "# Copy")
			seedServiceText(t, service, copied, "Kept\n\n"+shared)
			settleCurrentGeneration(t, service, copied)
			requireCopiedStates(t, service, copied, `state="open" `+copiedFrom(t, service, source.ID, original))
			answeredCopy := `state="answered" answered_by="alice" answered_at="2026-10-09T09:00:00Z" selected=[] answer="eu-west-1" ` +
				copiedFrom(t, service, source.ID, original)
			keptCopy := ":::ask{#shared urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-10-09T09:00:00Z\" " +
				copiedFrom(t, service, source.ID, original) + "}\nWhich region?\n:::\n"
			editLiveTree(t, service, copied, replaceRun("Kept", "Kept again"))
			generation := roomGeneration(t, service, copied)

			settled := make(chan error, 1)
			settle := func() {
				service.settleRoom(copied, generation)
				settled <- nil
			}
			switch order {
			case "answer first":
				if err := answerSource(ctx, service, original, source, func() {
					go settle()
					waitForLockWait(t, ctx, service.store, settlementCopyLockWait, settled)
				}); err != nil {
					t.Fatal(err)
				}
				awaitDone(t, ctx, "the copy's settlement", settled)
				settleCurrentGeneration(t, service, copied)
			case "settlement first":
				reconciled, proceed := make(chan struct{}), make(chan struct{})
				notifyReconciled := sync.OnceFunc(func() { close(reconciled) })
				release := sync.OnceFunc(func() { close(proceed) })
				testcleanup.Add(t, release)
				service.afterSettleReconcile = func(room string) {
					if room == copied {
						notifyReconciled()
						<-proceed
					}
				}
				go settle()
				select {
				case <-reconciled:
				case <-ctx.Done():
					t.Fatal("the copy's settlement never reconciled")
				}
				answered := make(chan error, 1)
				go func() { answered <- answerSource(ctx, service, original, source, nil) }()
				waitForLockWait(t, ctx, service.store, copyLockWait, answered)
				release()
				awaitDone(t, ctx, "the copy's settlement", settled)
				awaitDone(t, ctx, "the answer", answered)
				requireCopiedStates(t, service, copied, answeredCopy)
				if owed := copyOwed(t, service, copied); owed != 1 {
					t.Fatalf("the copy owes %d settlements after the answer, want the one it marked", owed)
				}
				settleCurrentGeneration(t, service, copied)
			}
			state := service.room(copied)
			state.mu.Lock()
			failures := state.settleFailures
			state.mu.Unlock()
			if failures != 0 {
				t.Fatalf("the copy's settlement failed %d time(s) beside the answer, want none", failures)
			}
			var markdown string
			if err := service.store.Pool.QueryRow(ctx, `
				select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, copied).Scan(&markdown); err != nil {
				t.Fatalf("read the copy's latest version: %v", err)
			}
			if !strings.Contains(markdown, "\n"+keptCopy) {
				t.Fatalf("the copy's latest version reads:\n%s\nwant its block whole, holding its source's kept state from the source's node and none of the answer's words:\n%s", markdown, keptCopy)
			}
			requireCopiedStates(t, service, copied, answeredCopy)
			if count, owed := asksOn(t, service, copied), copyOwed(t, service, copied); count != 0 || owed != 0 {
				t.Fatalf("the copy holds %d asks and owes %d settlements, want none of either", count, owed)
			}
		})
	}
}
