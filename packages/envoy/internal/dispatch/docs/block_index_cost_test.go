//go:build testhooks

package docs

import (
	"context"
	"flag"
	"fmt"
	"runtime"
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

// blockIndexBudgetSlow is TestTheInRequestBlockIndexKeepsItsBudget's other negative control: it
// slows the rule's index by slowedBlockMicros a block, slept inside the span indexTimed times
// (indexDelay), and the test must fail, naming each path and its ratio.
var blockIndexBudgetSlow = flag.Bool("block-index-budget-slow", false,
	"slow the rule's index in TestTheInRequestBlockIndexKeepsItsBudget by 500 µs a block, which it must fail")

// slowedBlockMicros is the delay a block blockIndexBudgetSlow adds to the rule's index. It is
// about what main's shape takes a block on the costliest path, a new version that rewrites every
// item, 475 to 549 µs a block in a pod of two CPUs with no load, so the rule takes about twice
// main's there and many times it on the other two paths. 46 µs a block, a tenth of it, would
// leave the rewrite at about 1.16 times main's, inside the line.
const slowedBlockMicros = 500

// measuredBlockMicros is the in-request index's cost a block on a two-core pod that
// deferBlockIndexBlocks was set from, and inRequestIndexBudget the budget it holds that index to
// (reference_excerpts.go).
const (
	measuredBlockMicros  = 46
	inRequestIndexBudget = 100 * time.Millisecond
)

// The in-request block index keeps the budget deferBlockIndexBlocks was set by under the
// block-text rule. A list one block under the bound, a list and deferBlockIndexBlocks - 2 items,
// is indexed from the plan of refs.BlockIndexing to its commit, the part of a write the rule
// changes, on three paths: a new version that changes one item, a new version that rewrites every
// item, and a same-version re-index, which reads the version's rows the history holds and holds
// them again, here of the version rewritten whole with one item respelled in place. Each path runs
// 21 times. A run writes what it indexes for the rule and for the writer in main's shape
// (refs.WriteBlockTextsAsMain), each on a document of its own, then times the two indexes back to
// back, each from a collected heap: the rule first on even runs and main's shape first on odd
// ones, so neither always meets a warm or a cold cache. Each shape's cost is the mean of its
// faster half of the runs, its 10 fastest of 21 (fasterHalfMean), and for each path the rule's
// over main's, times the 46 µs a block the bound was measured at, times deferBlockIndexBlocks,
// must stay within the 100 ms budget: a ratio of at most 100 ms ÷ (46 µs × 1,600), 1.3587. The
// test logs each shape's times, the two means and their ratio.
//
// Why the faster half: a load on the machine only adds time to a run, and in a pod of two CPUs
// beside three busy loops it adds it to one shape's index of a run and not the other's: an index
// there took either about twice its time with no load or about three times it, so a run's ratio
// came out near 0.7 or near 1.5 and rarely between, and the median of the runs' ratios sat at the
// line. Over three runs of the test under that load, 29 of the re-index's 63 run ratios were past
// it; resampling those runs 20,000 times put a median of 21 run ratios past the line in 35 % of
// them, and the ratio of the faster halves' means in 1.1 % (re-index), 0.3 % (one item) and 0 %
// (rewrite). The mean of a half, not the fastest run alone, since under that load a rare run of
// one shape took its time with no load (about 50 ms beside its other runs' 100 ms), which put the
// ratio of the fastest runs at 2.05 in one of them.
//
// Over five runs of the test beside the three busy loops, the faster halves' ratios were 0.92 to
// 1.06 (one item), 1.06 to 1.10 (rewrite) and 1.05 to 1.44 (re-index), and with no load, in two
// runs, 1.00 and 1.01, 1.06 and 1.08, and 1.17 and 1.23. The re-index's 1.44, past the line, is a
// run in which the rule's index took 118 to 261 ms, 19 of its 21 runs over 150 ms, and main's 101
// to 193 ms, 17 of them under 125 ms: under that load the rule's re-index, which reads the
// version's rows before it holds them again, can be slower than main's for a whole run, and no
// statistic of the run's times reads the cost it has with no load then. So a run of the test
// beside three busy loops on two CPUs can still fail on the re-index, one in those five; with no
// load none came near the line.
//
// Why 21 runs: each half then holds 10, and 15 runs put the re-index past the line in 2.6 % of
// the resamples above, against 1.1 % for 21. 21 runs take 83 to 101 s in that pod with no load,
// and 167 to 239 s beside the three busy loops.
func TestTheInRequestBlockIndexKeepsItsBudget(t *testing.T) {
	// Not parallel: it times writes, which other tests' load would move.
	database := storetest.Open(t)
	bound := deferBlockIndexBlocks
	if *blockIndexBudgetOver {
		bound = 10000
	}
	const runs = 21
	items := deferBlockIndexBlocks - 2
	blocks := items + 1
	ctx := context.Background()
	rule := ctx
	if *blockIndexBudgetSlow {
		rule = context.WithValue(ctx, indexDelay{}, slowedBlockMicros*time.Duration(blocks)*time.Microsecond)
	}
	shapes := []struct {
		name string
		ctx  context.Context
	}{{"the rule", rule}, {"main's shape", refs.WriteBlockTextsAsMain(ctx)}}
	created := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, path := range []struct {
		name string
		// next writes, on document d through ctx, the version run r of the path indexes, and
		// answers it.
		next func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) blocktexttest.Version
	}{{
		name: "a new version that changes one item",
		next: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) blocktexttest.Version {
			if r == 0 {
				indexTimed(ctx, t, database, d, d.WriteUnindexed(t, costList(items, "x", -1, "")))
			}
			return d.WriteUnindexed(t, costList(items, "x", r+1, fmt.Sprintf("changed in run %d", r)))
		},
	}, {
		name: "a new version that rewrites every item",
		next: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) blocktexttest.Version {
			return d.WriteUnindexed(t, costList(items, fmt.Sprintf("y%d", r), -1, ""))
		},
	}, {
		name: "a same-version re-index",
		next: func(ctx context.Context, t *testing.T, d *blocktexttest.Document, r int) blocktexttest.Version {
			word := fmt.Sprintf("z%d", r)
			version := d.WriteUnindexed(t, costList(items, word, -1, ""))
			indexTimed(ctx, t, database, d, version)
			if err := oweDocumentIndex(ctx, database.Pool, d.ID, refs.BlockIndexMarkingRule); err != nil {
				t.Fatalf("owe %s a re-index of version %d: %v", d.Slug, version.Number, err)
			}
			// The last item respelled in place, so every block keeps its id and its offsets.
			last := strings.LastIndex(version.Markdown, "- "+word+"\n")
			version.Markdown = version.Markdown[:last] + "- " + strings.Replace(word, "z", "w", 1) + version.Markdown[last+len(word)+2:]
			return version
		},
	}} {
		timings := make([][]time.Duration, len(shapes))
		documents := make([]*blocktexttest.Document, len(shapes))
		for index, shape := range shapes {
			slug := strings.NewReplacer(" ", "-", "'", "").Replace("cost " + path.name + " " + shape.name)
			documents[index] = blocktexttest.NewDocument(t, database, slug, created)
		}
		versions := make([]blocktexttest.Version, len(shapes))
		for r := range runs {
			// The rule's turn is first on even runs and main's shape's on odd ones, both to write
			// what the run indexes and then to index it, so the two indexes are timed back to back.
			// Each index starts on a collected heap, so neither pays for collecting what the run's
			// writes or the other index left.
			order := []int{r % 2, (r + 1) % 2}
			for _, index := range order {
				versions[index] = path.next(shapes[index].ctx, t, documents[index], r)
			}
			for _, index := range order {
				runtime.GC()
				timings[index] = append(timings[index], indexTimed(shapes[index].ctx, t, database, documents[index], versions[index]))
			}
		}
		means := make([]time.Duration, len(shapes))
		for index, shape := range shapes {
			means[index] = fasterHalfMean(timings[index])
			t.Logf("%s, %s: the mean of the faster half %.1f µs a block of %d blocks (runs %v)", path.name, shape.name,
				float64(means[index].Microseconds())/float64(blocks), blocks, timings[index])
		}
		ratio := float64(means[0]) / float64(means[1])
		projected := time.Duration(ratio * measuredBlockMicros * float64(bound) * float64(time.Microsecond))
		t.Logf("%s: the rule's faster half takes %.3f times main's, so %d µs a block takes %s at a bound of %d blocks",
			path.name, ratio, measuredBlockMicros, projected.Round(time.Millisecond), bound)
		if projected > inRequestIndexBudget {
			t.Errorf("%s: the rule's faster half of %d runs takes %.3f times main's, and %d µs a block times that at a bound of %d blocks is %s, past the in-request budget of %s",
				path.name, runs, ratio, measuredBlockMicros, bound, projected.Round(time.Millisecond), inRequestIndexBudget)
		}
	}
}

// fasterHalfMean is the mean of the faster half of times, len(times)/2 of them.
func fasterHalfMean(times []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(times))
	var sum time.Duration
	for _, took := range sorted[:len(sorted)/2] {
		sum += took
	}
	return sum / time.Duration(len(sorted)/2)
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
// commit, with what the index states appended under no event before the commit, and with the
// delay ctx holds under indexDelay, if any, slept inside that span.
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
	if delay, ok := ctx.Value(indexDelay{}).(time.Duration); ok {
		time.Sleep(delay)
	}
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

// indexDelay is the key of the delay a context hands indexTimed to sleep inside the span it
// times: blockIndexBudgetSlow's, on the rule's context only.
type indexDelay struct{}
