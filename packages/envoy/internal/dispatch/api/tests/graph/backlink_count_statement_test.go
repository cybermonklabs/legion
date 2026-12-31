//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestBacklinkCountEqualsTodaysStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	issues := writeLinkSeedIssues(t, tx, "SEED")
	seed := apitest.WriteLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	mainIssueCounts := map[string]int{}
	atMain := refs.WithCountStatement(ctx, refstest.Main16d6d3e2Statement(t))
	twice := refs.WithCountStatement(ctx, refstest.BlockTuplesTwice(t))
	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, count := range []struct {
			kind             string
			ids              []string
			excluded         []string
			blockTupleSource bool
		}{
			{kind: "issue", ids: []string{issues.Issue}, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitedAsk, issues.CitingAsk}, excluded: refs.AskBacklinkExclusions, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitedAsk}, excluded: refs.AskBacklinkExclusions, blockTupleSource: true},
			{kind: "ask", ids: []string{issues.CitingAsk}, excluded: refs.AskBacklinkExclusions},
		} {
			subject := fmt.Sprintf("%s's count of %s %v", reader.ID, count.kind, count.ids)
			counted := func(ctx context.Context) map[string]int {
				t.Helper()
				counts, err := refs.BacklinkCounts(ctx, database.Pool, reader, count.kind, count.ids, count.excluded)
				if err != nil {
					t.Fatalf("%s: %v", subject, err)
				}
				return counts
			}
			got, oracle, control := counted(ctx), counted(atMain), counted(twice)
			if !maps.Equal(got, oracle) {
				t.Errorf("%s = %v; main's statement at 16d6d3e2 counts %v", subject, got, oracle)
			}
			if count.kind == "issue" {
				mainIssueCounts[reader.ID] = oracle[issues.Issue]
			}
			if count.blockTupleSource && maps.Equal(control, oracle) {
				t.Errorf("%s with the block-tuples arm read twice = %v, main's count at 16d6d3e2, so the seed fills no block-tuples arm the comparison can tell", subject, control)
			}
		}
	}
	if mainIssueCounts[seed.Author.ID] == mainIssueCounts[seed.Reader.ID] {
		t.Errorf("main's statement at 16d6d3e2 counts the issue %d for its author and for the other reader alike, so the seed shows no source one of them may not see",
			mainIssueCounts[seed.Author.ID])
	}
	t.Logf("main's statement at 16d6d3e2 counts the issue %d for its author and %d for the other reader",
		mainIssueCounts[seed.Author.ID], mainIssueCounts[seed.Reader.ID])
}
