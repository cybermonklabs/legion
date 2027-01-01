//go:build testhooks

package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A meaning vector index build defers to the job while the job holds OwedIndexLockKey, as a search
// build does: the job's statement of a plain index, ib_t_k, queues behind H's SHARE UPDATE
// EXCLUSIVE on ib_t, holding its snapshot with no progress row, and with LABL's partition awaiting
// its graph, BuildMeaningVectorIndexes answers ErrIndexBuildDeferred naming OwedIndexLockKey and
// builds nothing; once H commits and the job has built ib_t_k, the next pass builds LABL's graph.
// The control is a pass that reads no owed key: its last wait waits for the queued statement's
// snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestAMeaningVectorIndexBuildDefersToTheJobsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	commit, answered := queueTheJobsBuild(t, ctx, db)
	built, err := boundedCopy(db, clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued job answered %v, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_issue_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	requireTheJobBuilt(t, commit, answered)
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_issue_hnsw") {
		t.Fatalf("the pass once the job ended built %v (%v), want LABL's graph", built, err)
	}
}
