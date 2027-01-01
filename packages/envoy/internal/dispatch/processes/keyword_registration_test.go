package processes

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes/processestest"
)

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
				want := []string{head1.ID, head2.ID}
				if withMain {
					want = append(want, processestest.MainProcessID)
				}
				var got []string
				for _, p := range live {
					got = append(got, p.ID)
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("Live = %v, want %v", got, want)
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

			earlier := insertEarlierBuildProcess(t, database, 0)
			if exists, _ := processestest.KeywordRegistration(t, database, earlier); exists {
				t.Fatal("earlier process has a keyword registration, want none")
			}
			requireEarlier("live earlier process beside head processes", true)
			if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
				t.Fatalf("delete earlier process: %v", err)
			}
			requireEarlier("earlier process removed", false)
		})
	}
}
