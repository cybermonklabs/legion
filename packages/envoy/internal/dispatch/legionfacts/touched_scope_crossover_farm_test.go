//go:build farm

package legionfacts

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// crossoverSeeds is how many open issues, each in a tree of its own, the crossover measurement
// computes at once: from one, an observation's computation, to every open issue of the rig, a move
// of the admission block's.
var crossoverSeeds = []int{1, 8, 32, 64, 128, 192, 256, 384, 512, 768, 1024, 1532}

// crossoverReps is how many times each read runs at each size; the cost of one is the mean.
const crossoverReps = 3

// TestTheScopeWalkCrossesMainsWholeReads (INFRA-3663, D-3) measures where the walk of the keys'
// trees (metrics.ReadIssues: the walk of the issues and the daemon's report of the issues it
// holds) costs as much as main's whole reads (metrics.ReadIssuesWhole: the project's issues and
// the daemon's report of the whole project), on INFRA's size (legiontest.Seed, 1,532 trees of six,
// 9,192 issues), by the execution time pg_stat_statements counts for each class of factsReads. At
// each size of crossoverSeeds it computes that many open issues, each in a tree of its own,
// crossoverReps times by each read, and logs the two costs, the buffers, the size as a share of the
// project's rows and the choice the consumer makes there (projectSize.readsWhole); the first size
// at which the walk costs as much as the whole reads is the crossover, which the PR records.
//
// It fails unless the choice is the cheaper read wherever the two differ by a margin the timing
// cannot blur: the whole reads at every size whose walk costs more than one and a half times them,
// and the walk at every size whose walk costs less than half of them. Between the two, either read
// costs about what the other does.
//
// A server that does not preload pg_stat_statements has no cost to read: the test fails saying
// UNKNOWN (runWorkload's reset).
func TestTheScopeWalkCrossesMainsWholeReads(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	pool := database.Pool
	if _, err := pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("UNKNOWN: pg_stat_statements is not available on this server (preload it), so no statement's cost can be read: %v", err)
	}
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	fixture := legiontest.Seed(t, pool, legiontest.Spec{Project: "INFRA", Trees: workloadTrees, Now: now, Queued: true})
	if len(fixture.Open) < crossoverSeeds[len(crossoverSeeds)-1] {
		t.Fatalf("the rig holds %d open issues, and the measurement computes up to %d", len(fixture.Open), crossoverSeeds[len(crossoverSeeds)-1])
	}
	if _, err := pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the rig: %v", err)
	}
	rows, _, err := ComputeProject(ctx, pool, fixture.Project, now)
	if err != nil {
		t.Fatalf("compute %s whole: %v", fixture.Project, err)
	}
	size := projectSize{project: fixture.Project, rows: int64(len(rows)), read: true}

	walkClasses := []string{"the walk of the touched trees (readScopeIssues, metrics.TreeLinksOf)", "the daemon's report of the held issues (legion.ReadCurrentOf)"}
	wholeClasses := []string{"the project's issues (main's readIssues and metrics.TreeLinks)", "the daemon's report of the whole project (main's legion.ReadCurrent)"}
	measure := func(read issuesRead, keys []string, classes []string) workloadCost {
		t.Helper()
		if _, err := pool.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
			t.Fatalf("UNKNOWN: pg_stat_statements cannot reset on this server (preload it), so no statement's cost can be read: %v", err)
		}
		for range crossoverReps {
			if _, err := read(ctx, pool, fixture.Project, keys, nil, now, nil); err != nil {
				t.Fatalf("read %d keys of %s: %v", len(keys), fixture.Project, err)
			}
		}
		costs, _ := workloadCosts(t, pool)
		var sum workloadCost
		for _, class := range classes {
			sum = sum.add(costs[class])
		}
		if sum.calls == 0 {
			t.Fatalf("UNKNOWN: pg_stat_statements counted no statement of %v for %d keys, so their cost cannot be read", classes, len(keys))
		}
		return sum
	}

	crossover := 0
	for _, seeds := range crossoverSeeds {
		keys := fixture.Open[:seeds]
		walk := measure(metrics.ReadIssues, keys, walkClasses)
		whole := measure(metrics.ReadIssuesWhole, keys, wholeClasses)
		walkMS, wholeMS := walk.ms/crossoverReps, whole.ms/crossoverReps
		chosen, err := size.readsWhole(ctx, pool, seeds)
		if err != nil {
			t.Fatal(err)
		}
		choice := map[bool]string{false: "walk", true: "whole"}[chosen]
		t.Logf("crossover | seeds=%d share of the project's %d rows=1/%.0f | walk exec_ms=%.2f buffers=%d | whole exec_ms=%.2f buffers=%d | walk/whole=%.2f | choice=%s",
			seeds, size.rows, float64(size.rows)/float64(seeds), walkMS, walk.buffers/crossoverReps, wholeMS, whole.buffers/crossoverReps,
			walkMS/wholeMS, choice)
		if crossover == 0 && walkMS >= wholeMS {
			crossover = seeds
		}
		switch {
		case walkMS > 1.5*wholeMS && !chosen:
			t.Errorf("at %d seeds the walk costs %.2f ms, over one and a half times the whole reads' %.2f ms, and the consumer walks", seeds, walkMS, wholeMS)
		case walkMS < 0.5*wholeMS && chosen:
			t.Errorf("at %d seeds the walk costs %.2f ms, under half the whole reads' %.2f ms, and the consumer reads the project whole", seeds, walkMS, wholeMS)
		}
	}
	at := "beyond every size measured"
	if crossover > 0 {
		at = fmt.Sprintf("at %d seeds, 1/%.0f of the project's %d rows", crossover, float64(size.rows)/float64(crossover), size.rows)
	}
	t.Logf("crossover | the walk first costs as much as the whole reads %s; the consumer reads whole from max(%d, rows/%d) = %d keys",
		at, wholeReadFloor, wholeReadShare, max(int64(wholeReadFloor), (size.rows+wholeReadShare-1)/wholeReadShare))
}
