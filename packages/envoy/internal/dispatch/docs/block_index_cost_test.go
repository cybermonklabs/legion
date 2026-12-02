package docs

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// blockIndexBudgetOver is TestTheInRequestBlockIndexKeepsItsBudget's negative control: it holds
// the measured cost to a bound of 10,000 blocks in place of deferBlockIndexBlocks, which the
// in-request budget does not fit, so the test must fail, naming each path and the bound.
var blockIndexBudgetOver = flag.Bool("block-index-budget-over", false,
	"hold TestTheInRequestBlockIndexKeepsItsBudget to a bound of 10,000 blocks, which it must fail")

// measuredBlockMicros is the in-request index's cost a block on a two-core pod that
// deferBlockIndexBlocks was set from, and inRequestIndexBudget the budget it holds that index to
// (reference_excerpts.go).
const (
	measuredBlockMicros  = 46
	inRequestIndexBudget = 100 * time.Millisecond
)

// The in-request block index keeps the budget deferBlockIndexBlocks was set by under the
// block-text rule. A list one block under the bound, a list and deferBlockIndexBlocks - 2 items,
// as the bound's measurement wrote one of 1,999 blocks at its old bound of 2,000
// (reference_excerpts.go), is indexed from the plan of refs.BlockIndexing to its commit, the
// part of a write the rule changes, on three paths: a new version that changes one item, a new
// version that rewrites every item, and a same-version re-index, which reads the version's rows the
// history holds and holds them again, here of the version rewritten whole with one item respelled
// in place. Each path runs five times with the rule and five times with the writer in main's shape
// (refs.WriteBlockTextsAsMain), each on a document of its own, the two shapes taking turns, and
// the medians are logged in µs a block. For each path, the rule's median over main's, times the 46
// µs a block the bound was measured at, times deferBlockIndexBlocks, must stay within the 100 ms
// budget.
func TestTheInRequestBlockIndexKeepsItsBudget(t *testing.T) {
	// Not parallel: it times writes, which other tests' load would move.
	database := storetest.Open(t)
	bound := deferBlockIndexBlocks
	if *blockIndexBudgetOver {
		bound = 10000
	}
	const runs = 5
	items := deferBlockIndexBlocks - 2
	blocks := items + 1
	ctx := context.Background()
	shapes := []struct {
		name string
		ctx  context.Context
	}{{"the rule", ctx}, {"main's shape", refs.WriteBlockTextsAsMain(ctx)}}
	created := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, path := range []struct {
		name string
		// run times run r of the path on document d, indexing through ctx.
		run func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) time.Duration
	}{{
		name: "a new version that changes one item",
		run: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) time.Duration {
			if r == 0 {
				indexTimed(ctx, t, database, d, d.WriteUnindexed(t, costList(items, "x", -1, "")))
			}
			return indexTimed(ctx, t, database, d, d.WriteUnindexed(t, costList(items, "x", r+1, fmt.Sprintf("changed in run %d", r))))
		},
	}, {
		name: "a new version that rewrites every item",
		run: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) time.Duration {
			return indexTimed(ctx, t, database, d, d.WriteUnindexed(t, costList(items, fmt.Sprintf("y%d", r), -1, "")))
		},
	}, {
		name: "a same-version re-index",
		run: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) time.Duration {
			word := fmt.Sprintf("z%d", r)
			version := d.WriteUnindexed(t, costList(items, word, -1, ""))
			indexTimed(ctx, t, database, d, version)
			if err := oweDocumentIndex(ctx, database.Pool, d.ID, refs.BlockIndexMarkingRule); err != nil {
				t.Fatalf("owe %s a re-index of version %d: %v", d.Slug, version.Number, err)
			}
			// The last item respelled in place, so every block keeps its id and its offsets.
			last := strings.LastIndex(version.Markdown, "- "+word+"\n")
			version.Markdown = version.Markdown[:last] + "- " + strings.Replace(word, "z", "w", 1) + version.Markdown[last+len(word)+2:]
			return indexTimed(ctx, t, database, d, version)
		},
	}} {
		medians := make([]time.Duration, len(shapes))
		timings := make([][]time.Duration, len(shapes))
		documents := make([]*blocktexttest.Document, len(shapes))
		for index, shape := range shapes {
			slug := strings.NewReplacer(" ", "-", "'", "").Replace("cost " + path.name + " " + shape.name)
			documents[index] = blocktexttest.NewDocument(t, database, slug, created)
		}
		for r := range runs {
			for index, shape := range shapes {
				timings[index] = append(timings[index], path.run(shape.ctx, t, documents[index], r))
			}
		}
		for index, shape := range shapes {
			slices.Sort(timings[index])
			medians[index] = timings[index][runs/2]
			t.Logf("%s, %s: median %.1f µs a block of %d blocks (runs %v)", path.name, shape.name,
				float64(medians[index].Microseconds())/float64(blocks), blocks, timings[index])
		}
		ratio := float64(medians[0]) / float64(medians[1])
		projected := time.Duration(ratio * measuredBlockMicros * float64(bound) * float64(time.Microsecond))
		t.Logf("%s: the rule takes %.3f times main's shape, so %d µs a block takes %s at a bound of %d blocks",
			path.name, ratio, measuredBlockMicros, projected.Round(time.Millisecond), bound)
		if projected > inRequestIndexBudget {
			t.Errorf("%s: the rule takes %.3f times main's shape, and %d µs a block times that at a bound of %d blocks is %s, past the in-request budget of %s",
				path.name, ratio, measuredBlockMicros, bound, projected.Round(time.Millisecond), inRequestIndexBudget)
		}
	}
}

// costList is a bullet list of items items, each the paragraph word, but item changed (counted
// from 1), which reads replacement where changed is not -1.
func costList(items int, word string, changed int, replacement string) string {
	var list strings.Builder
	for item := 1; item <= items; item++ {
		if item == changed {
			fmt.Fprintf(&list, "- %s\n", replacement)
			continue
		}
		fmt.Fprintf(&list, "- %s\n", word)
	}
	return list.String()
}

// indexTimed indexes version of d through ctx as a write indexes it in its own request, and
// answers the time from the plan of its block index (planBlockIndex, refs.BlockIndexing) to its
// commit, with what the index states appended under no event before the commit.
func indexTimed(ctx context.Context, t *testing.T, database *store.Store, d *blocktexttest.Document, version blocktexttest.Version) time.Duration {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version %d of %s: %v", version.Number, d.Slug, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	record, err := refs.ReadIndexedVersion(ctx, tx, d.ID, version.Number)
	if err != nil {
		t.Fatalf("read version %d of %s: %v", version.Number, d.Slug, err)
	}
	start := time.Now()
	_, step, stated, won, err := planBlockIndex(ctx, tx, refs.BlockIndexMarkingRule, refs.VersionBlocks{
		ArtifactID: d.ID, Record: record, Number: version.Number, At: version.At, Markdown: version.Markdown, Blocks: version.Blocks,
	})
	if err != nil {
		t.Fatalf("plan the index of version %d of %s: %v", version.Number, d.Slug, err)
	}
	if !won {
		t.Fatalf("the index of version %d of %s lost the revision fence", version.Number, d.Slug)
	}
	if err := write(ctx, tx, step); err != nil {
		t.Fatalf("write the index of version %d of %s: %v", version.Number, d.Slug, err)
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		t.Fatalf("append what version %d of %s stated: %v", version.Number, d.Slug, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version %d of %s: %v", version.Number, d.Slug, err)
	}
	return time.Since(start)
}
