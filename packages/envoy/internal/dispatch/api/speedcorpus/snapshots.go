package speedcorpus

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Snapshots are the corpora //bazel/postgres:speed_corpus_snapshot holds, each written at the
// time now answers. A test of a server restored from it (DISPATCH_TEST_BAZEL_FILLED) clones each
// one; anywhere else the first test that asks fills it.
func Snapshots(now func() time.Time) []storetest.Filled {
	// The snapshot action's fill context bounds this wait through holds.
	wait := func(_, _ string, holds func() bool) error {
		for !holds() {
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}
	return []storetest.Filled{ListFilled(now, wait)}
}
