package processes

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A registered process of this build reads a document from its chunk state (DocumentSearchChunks),
// so it holds the document search cutover off for no one; a process of a build before 20261220224510
// writes no registration and holds it off while it heartbeats within store.OwnerLockLegacyWindow.
func TestTheDocumentSearchCutoverWaitsForAnEarlierBuildAndNotForThisBuildsProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	mustRegister(t, database, "c1", "K0")
	var earlier string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1) returning instance::text`, fingerprints(t, "K0")).Scan(&earlier); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	step := func(what string) store.DocumentSearchChunksStep {
		t.Helper()
		got, err := database.StepDocumentSearchChunks(ctx, EarlierDocumentSearchChunks)
		if err != nil {
			t.Fatalf("%s: step the document search passes: %v", what, err)
		}
		return got
	}
	for range 5 {
		if got := step("beside an earlier build"); got.Cut {
			t.Fatalf("a step beside a live process of an earlier build answered %+v; want no cutover", got)
		}
	}
	ageHeartbeat(t, database, earlier, store.OwnerLockLegacyWindow+time.Minute)
	if got := step("with this build's process alone"); !got.Cut {
		t.Fatalf("a step with only this build's registered process in the fleet answered %+v; want the cutover set", got)
	}
}
