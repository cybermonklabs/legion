package processes

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes/processestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Live reads each process's version forms: VersionForms for a registered process of this build,
// and 0 for a row with no registration in server_process_version_forms. LackingVersionForms names
// the live process with no such row alone: neither the registered process nor a row with no
// registration whose heartbeat is older than LiveWindow.
func TestLackingVersionFormsNamesEachLiveProcessOfAnEarlierBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	registration := mustRegister(t, database, "c1", "K0")
	insert := func(what string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, legion_state_intake)
			values (gen_random_uuid(), 'c0', 'build-c0', $1, 1, 1)
			returning instance::text`, fingerprints(t, "K0")).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", what, err)
		}
		return id
	}
	earlier := insert("a live row of a build before this one, with no version forms row")
	lapsed := insert("a row with no version forms row, silent past LiveWindow")
	processestest.AgeHeartbeat(t, database, lapsed, LiveWindow+time.Second)

	if got := liveProcess(t, database, registration.ID).VersionForms; got != VersionForms {
		t.Errorf("the registered process reads version_forms %d, want this build's %d", got, VersionForms)
	}
	if got := liveProcess(t, database, earlier).VersionForms; got != 0 {
		t.Errorf("the row with no version forms row reads version_forms %d, want 0", got)
	}
	lacking, err := LackingVersionForms(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the live processes that lack the version forms: %v", err)
	}
	var ids []string
	for _, process := range lacking {
		ids = append(ids, process.ID)
	}
	if !slices.Equal(ids, []string{earlier}) {
		t.Errorf("LackingVersionForms = %v, want only the earlier build's %s: not the registered process %s, nor %s, silent past LiveWindow",
			ids, earlier, registration.ID, lapsed)
	}
}
