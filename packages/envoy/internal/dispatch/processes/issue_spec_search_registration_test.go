package processes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A registered process of this build reads issue_search_effective (IssueSpecSearch), so
// IssueSpecSearchInFleet counts it while its heartbeat is within store.OwnerLockLegacyWindow of the
// database's now(), and issue-search-widen refuses to step while it does. A process of a build
// before 20261221032447 writes no issue spec registration and is not counted, so the widen steps
// once this build's process is silent past the window, an earlier build's still live.
func TestIssueSpecSearchInFleetCountsALiveProcessOfThisBuildAndTheWidenRefusesWhileItServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	registration := mustRegister(t, database, "c1", "K0")
	inFleet := func(what string) bool {
		t.Helper()
		found, err := IssueSpecSearchInFleet(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: read whether a process of this build is in the fleet: %v", what, err)
		}
		return found
	}
	if !inFleet("a live process of this build") {
		t.Error("a live registered process of this build is not in the fleet, want it counted")
	}
	if got, err := database.StepIssueSearchWiden(ctx, IssueSpecSearchInFleet); !errors.Is(err, store.ErrIssueSearchWidenServing) {
		t.Errorf("a widen step beside a live process of this build answered %+v, %v; want ErrIssueSearchWidenServing", got, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)`, fingerprints(t, "K0")); err != nil {
		t.Fatalf("insert a row as the build before this one writes it: %v", err)
	}
	ageHeartbeat(t, database, registration.ID, store.OwnerLockLegacyWindow-time.Minute)
	if !inFleet("a process of this build silent inside the window") {
		t.Errorf("a process of this build silent for %s is not in the fleet, want it counted until %s", store.OwnerLockLegacyWindow-time.Minute, store.OwnerLockLegacyWindow)
	}
	ageHeartbeat(t, database, registration.ID, store.OwnerLockLegacyWindow+time.Minute)
	if inFleet("a process of this build silent past the window beside a live earlier build") {
		t.Errorf("a process of this build silent for %s, or the live earlier build, is in the fleet, want neither", store.OwnerLockLegacyWindow+time.Minute)
	}
	if got, err := database.StepIssueSearchWiden(ctx, IssueSpecSearchInFleet); err != nil || !got.Started {
		t.Errorf("a widen step with no process of this build in the fleet answered %+v, %v; want the widen started", got, err)
	}
}
