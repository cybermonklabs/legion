package dashboard

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	belowBuildFloor     = 0
	compatibleBaseFloor = 1
)

func storedBuildFloor(t *testing.T, pool *store.Pool, build string) int {
	t.Helper()
	return count(t, pool, `select build_floor from dashboard_builds where build = $1`, build)
}

func TestPublishRaisesTheBuildFloorOfARowAnEarlierBuildPublished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{
		"index.html":            page("/assets/index-floor.js", "floor"),
		"assets/index-floor.js": []byte("export {}"),
	})
	build, entry, err := BuildID(dist)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)`,
		build, entry, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish as the earlier build: %v", err)
	}
	if floor := storedBuildFloor(t, pool, build); floor != belowBuildFloor {
		t.Fatalf("the earlier build published build floor %d, want %d", floor, belowBuildFloor)
	}
	published, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	if published.Written != 1 {
		t.Fatalf("Publish wrote %d assets, want the 1 the earlier row had not stored", published.Written)
	}
	if floor := storedBuildFloor(t, pool, build); floor != compatibleBaseFloor {
		t.Errorf("Publish left the shared row at build floor %d, want %d", floor, compatibleBaseFloor)
	}
}

func TestPublishOfAStoredBuildRaisesItsBuildFloorAndNeverLowersIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{
		"index.html":            page("/assets/index-floor.js", "floor"),
		"assets/index-floor.js": []byte("export {}"),
	})
	first, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	if floor := storedBuildFloor(t, pool, first.Build); floor != compatibleBaseFloor {
		t.Errorf("a new build was published at build floor %d, want %d", floor, compatibleBaseFloor)
	}
	for _, row := range []struct {
		name          string
		stored, after int
	}{
		{"below", belowBuildFloor, compatibleBaseFloor},
		{"equal", compatibleBaseFloor, compatibleBaseFloor},
		{"above", 7, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `update dashboard_builds set build_floor = $2 where build = $1`, first.Build, row.stored); err != nil {
				t.Fatalf("plant build floor %d: %v", row.stored, err)
			}
			again, err := Publish(ctx, pool, dist)
			if err != nil {
				t.Fatal(err)
			}
			if again.Written != 0 {
				t.Fatalf("the second publish wrote %d assets, want none: every asset is stored", again.Written)
			}
			if floor := storedBuildFloor(t, pool, first.Build); floor != row.after {
				t.Errorf("publishing over build floor %d left %d, want %d", row.stored, floor, row.after)
			}
		})
	}
}
