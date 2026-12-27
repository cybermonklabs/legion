package processes

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	belowBuildFloor     = 0
	compatibleBaseFloor = 1
)

func storedBuildFloor(t *testing.T, database *store.Store, id string) int {
	t.Helper()
	var floor int
	if err := database.Pool.QueryRow(t.Context(),
		`select build_floor from server_processes where instance = $1`, id).Scan(&floor); err != nil {
		t.Fatalf("read process %s's stored build floor: %v", id, err)
	}
	return floor
}

func TestRegisterStoresTheBuildFloorBesideAnEarlierBuildsDefault(t *testing.T) {
	t.Parallel()
	for _, sc := range registrationSchemaCases() {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			database := sc.open(t)
			if sc.upgraded {
				if floor := storedBuildFloor(t, database, processestest.MainProcessID); floor != belowBuildFloor {
					t.Errorf("a process registered before the migration has build floor %d, want %d", floor, belowBuildFloor)
				}
			}
			head := mustRegister(t, database, "head", processestest.MainProcessSigningKey)
			earlier := insertEarlierBuildProcess(t, database, 0)
			if floor := storedBuildFloor(t, database, head.ID); floor != compatibleBaseFloor {
				t.Errorf("this build registered build floor %d, want %d", floor, compatibleBaseFloor)
			}
			if floor := storedBuildFloor(t, database, earlier); floor != belowBuildFloor {
				t.Errorf("an earlier build registered build floor %d, want %d", floor, belowBuildFloor)
			}
		})
	}
}

func TestAHeartbeatKeepsTheStoredBuildFloorAndARejoinStoresThisBuilds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	registration := mustRegisterHolding(t, database, "head", "K0", clocktest.New(time.Now()))
	const planted = 7
	if _, err := database.Pool.Exec(ctx,
		`update server_processes set build_floor = $2 where instance = $1`, registration.ID, planted); err != nil {
		t.Fatalf("plant a build floor: %v", err)
	}
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("heartbeat: refusal=%v error=%v", refusal, err)
	}
	if floor := storedBuildFloor(t, database, registration.ID); floor != planted {
		t.Errorf("a heartbeat left build floor %d, want the stored %d", floor, planted)
	}

	ageHeartbeat(t, database, registration.ID, PruneAge+time.Minute)
	if pruned, err := prune(ctx, database.Pool); err != nil || pruned != 1 {
		t.Fatalf("prune = %d, %v; want the one aged row", pruned, err)
	}
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("rejoin after the prune: refusal=%v error=%v", refusal, err)
	}
	if floor := storedBuildFloor(t, database, registration.ID); floor != compatibleBaseFloor {
		t.Errorf("a rejoined process stored build floor %d, want %d", floor, compatibleBaseFloor)
	}
}
