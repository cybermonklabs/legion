package processes

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes/processestest"
)

// Live and the fleet reads use only registration rows on fresh schemas and both upgraded main
// schemas. Main's old column value does not make it a head process, and a missing registration
// holds the pass only while its server_processes row is in the fleet.
func TestKeywordRegistrationLiveAndFleetReadOnFreshAndUpgradedSchemas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			assertSchemaInvariants(t, database, sc)
			requireEarlier := func(what string, want bool) {
				t.Helper()
				got, err := EarlierKeywordSpecVectors(ctx, database.Pool)
				if err != nil {
					t.Fatalf("EarlierKeywordSpecVectors (%s): %v", what, err)
				}
				if got != want {
					t.Errorf("EarlierKeywordSpecVectors (%s) = %t, want %t", what, got, want)
				}
			}
			if sc.upgraded {
				processestest.SetMainProcessHeartbeat(t, database, time.Hour)
			}
			head1 := mustRegister(t, database, "head-1", processestest.MainProcessSigningKey)
			head2 := mustRegister(t, database, "head-2", processestest.MainProcessSigningKey)
			requireLive := func(withMain bool) {
				t.Helper()
				live, err := Live(ctx, database.Pool)
				if err != nil {
					t.Fatalf("Live: %v", err)
				}
				want := map[string]int{head1.ID: KeywordSpecVectors, head2.ID: KeywordSpecVectors}
				if withMain {
					want[processestest.MainProcessID] = 0
				}
				if len(live) != len(want) {
					t.Errorf("Live = %+v, want exactly %v", live, want)
				}
				for _, p := range live {
					vectors, ok := want[p.ID]
					if !ok || p.KeywordSpecVectors != vectors {
						t.Errorf("Live process %s KeywordSpecVectors = %d, want %d (expected process: %t)", p.ID, p.KeywordSpecVectors, vectors, ok)
					}
				}
			}
			if sc.upgraded {
				requireLive(true)
				requireEarlier("head processes beside live main process", true)
				processestest.DeregisterMainProcess(t, database)
			}
			requireEarlier("head processes alone", false)
			requireLive(false)
			for _, id := range []string{head1.ID, head2.ID} {
				if exists, vectors := processestest.KeywordRegistration(t, database, id); !exists || vectors != KeywordSpecVectors {
					t.Errorf("head processes alone: %s keyword registration = (%t, %d), want (true, %d)", id, exists, vectors, KeywordSpecVectors)
				}
			}
			narrowing, err := NarrowingKeywordVersions(ctx, database.Pool)
			if err != nil {
				t.Fatalf("NarrowingKeywordVersions with head processes alone: %v", err)
			}
			var ids []string
			for _, p := range narrowing {
				ids = append(ids, p.ID)
			}
			slices.Sort(ids)
			wantIDs := []string{head1.ID, head2.ID}
			slices.Sort(wantIDs)
			if !slices.Equal(ids, wantIDs) {
				t.Errorf("NarrowingKeywordVersions with head processes alone = %v, want %v", ids, wantIDs)
			}

			earlier := insertEarlierBuildProcess(t, database, 0)
			if exists, _ := processestest.KeywordRegistration(t, database, earlier); exists {
				t.Fatal("earlier process has a keyword registration, want none")
			}
			if got := liveProcess(t, database, earlier).KeywordSpecVectors; got != 0 {
				t.Errorf("earlier process KeywordSpecVectors = %d, want 0", got)
			}
			requireEarlier("live earlier process beside head processes", true)
			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
				t.Fatalf("delete earlier process: %v", err)
			}
			requireEarlier("earlier process removed", false)
		})
	}
}
