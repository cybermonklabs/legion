//go:build farm

package legionfacts

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestTheKeptInputsOfTheSeedsLargestTree measures, on the database cmd/dispatch-seed --scale 1
// wrote, what the process keeps after one cold pass over the seed's largest tree by stored rows:
// the rows and issues it holds (metrics.Kept) and the heap they take once the pass's population is
// gone, which the pull request records beside the production-shaped measurement of
// metrics' TestTheKeptInputsCostWhatTheBudgetSays.
//
//nolint:paralleltest // it reads the process's heap, and mutates one disposable seed.
func TestTheKeptInputsOfTheSeedsLargestTree(t *testing.T) {
	m := openFarmMeasurementOn(t, os.Getenv(benchtime.DatabaseURLEnv), nil)
	pool := m.run.database.Pool
	m.measuredPass(t, "untimed seed settling pass", 0)
	m.catchUp(t)
	var issue string
	if err := pool.QueryRow(t.Context(), `
		with trees as (select root_key from issue_facts where project_key = $1 group by root_key order by count(*) desc, root_key limit 1)
		select observation.issue_key
		from trees join issue_facts fact on fact.project_key = $1 and fact.root_key = trees.root_key
		join legion_observations observation on observation.project = $1 and observation.issue_key = fact.issue_key
		group by 1 order by count(*) desc, 1 limit 1`, m.run.fixture.Project).Scan(&issue); err != nil {
		t.Fatalf("choose the seed's largest tree: %v", err)
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	m.run.at = m.run.at.Add(time.Second)
	m.observe(t, issue, legion.ClaimFieldPrefix+"implementer", []byte(`"working"`))
	m.measuredPass(t, "the cold pass", 0)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	kept := m.run.deps.kept.inputs
	held := float64(after.HeapAlloc) - float64(before.HeapAlloc)
	t.Logf("after the cold pass over the tree of %s the process keeps %d issues and %d rows; heap grew %.1f MiB, %.1f bytes a kept row",
		issue, kept.Issues(), kept.Rows(), held/(1<<20), held/float64(max(kept.Rows(), 1)))
	if kept.Rows() == 0 {
		t.Error("the cold pass kept no row, so it measured nothing")
	}
}
