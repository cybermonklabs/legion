//go:build testhooks

package delivery_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestZZHowSoonAReopenSettles(t *testing.T) {
	const limit = 20 * time.Second
	for _, name := range []string{"unchanged", "deleted-while-open", "deleted-while-closed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, 200*time.Millisecond)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reopen that leaves work "+name, leavingDecisionSpec)
			spec := issue.PrimaryArtifactID
			settled := func(what string) (time.Duration, bool) {
				from := time.Now()
				for time.Since(from) < limit {
					if !apitest.DocumentOwesSettlement(t, database, spec) {
						return time.Since(from), true
					}
					time.Sleep(20 * time.Millisecond)
				}
				return time.Since(from), false
			}
			if took, ok := settled("the first text"); !ok {
				t.Fatalf("the first text was not settled after %s", took)
			}
			apitest.AwaitIndexedAskBlock(t, handler, spec, "leaving-decision", "Will it stay?")
			ask := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "leaving-decision")
			peer := apitest.ConnectBrowserPeer(t, documents, spec)
			remove := func() {
				stored := apitest.StoredUpdateCount(t, database, spec)
				peer.Edit(t, func(tree *pmdoc.Node) error {
					tree.Children = slices.DeleteFunc(tree.Children, func(child *pmdoc.Node) bool { return child.ID() == "leaving-decision" })
					return nil
				})
				peer.Barrier(t)
				apitest.AwaitStoredUpdates(t, database, spec, stored+1)
			}
			if name == "deleted-while-open" {
				remove()
				took, ok := settled("the edit")
				t.Logf("ZZREOPEN %s edit settled=%t after=%.2fs ask=%s", name, ok, took.Seconds(), testserver.ReadBlockAsk(t, handler, ask).State)
			}
			apitest.CloseArtifactIssue(t, handler, issue.Key)
			took, ok := settled("the close")
			t.Logf("ZZREOPEN %s close settled=%t after=%.2fs ask=%s", name, ok, took.Seconds(), testserver.ReadBlockAsk(t, handler, ask).State)
			if name == "deleted-while-closed" {
				remove()
				if err := documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
					t.Fatal(err)
				}
				took, ok := settled("the edit of the closed issue")
				t.Logf("ZZREOPEN %s edit settled=%t after=%.2fs", name, ok, took.Seconds())
			}
			apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
			owes := apitest.DocumentOwesSettlement(t, database, spec)
			took, ok = settled("the reopen")
			t.Logf("ZZREOPEN %s reopen owed=%t settled=%t after=%.2fs ask=%s open_lists=%d", name, owes, ok, took.Seconds(),
				testserver.ReadBlockAsk(t, handler, ask).State, len(openAskListsHolding(t, handler, issue.Key, ask)))
			if !ok {
				if err := documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
					t.Fatal(err)
				}
				took, ok = settled("the pass that catches up")
				t.Logf("ZZREOPEN %s catch-up settled=%t after=%.2fs ask=%s open_lists=%d", name, ok, took.Seconds(),
					testserver.ReadBlockAsk(t, handler, ask).State, len(openAskListsHolding(t, handler, issue.Key, ask)))
			}
		})
	}
}
