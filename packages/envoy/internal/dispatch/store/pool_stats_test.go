//go:build testhooks

package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestStatsNamesEveryPoolOfTheStore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)

	initial := database.Pool.Stats()
	if len(initial) != 1 || initial[0].Name != "requests" || initial[0].Stat == nil || initial[0].Stat.MaxConns() != allRolesSharedPoolSize {
		t.Fatalf("initial Stats = %+v, want only requests (MaxConns=%d)", initial, allRolesSharedPoolSize)
	}
	if _, err := openRequestPoolAtItsShare(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	requests, _ := SharedPartsFor(roles.All, PoolSizes{})

	openEveryPool(t, database.Pool)

	want := []struct {
		name     string
		maxConns int32
	}{
		{"request-role", int32(requests)},
		{"requests", allRolesSharedPoolSize},
		{"live", LivePoolSize},
		{"rooms", RoomsPoolSize},
		{"document-checks", DocumentChecksPoolSize},
		{"room-appends", roomAppendsPoolSize},
		{"health", healthPoolSize},
		{"listen", listenerPoolSize},
		{"leases", LeasePoolSize},
		{"outbox", outboxPoolSize},
		{"relay", relayPoolSize},
		{"compaction", compactionPoolSize},
		{"horizon", horizonPoolSize},
		{"event-wakes", eventWakesPoolSize},
		{"text-trees", textTreePoolSize},
		{"index-builds", IndexBuildConnections},
		{"github-graphql-bulk", githubGraphQLLanePoolSize},
		{"github-graphql-targeted", githubGraphQLLanePoolSize},
	}

	got := database.Pool.Stats()
	if len(got) != len(want) {
		names := make([]string, len(got))
		for i, ps := range got {
			names[i] = ps.Name
		}
		t.Fatalf("Stats returned %d pools %v, want %d", len(got), names, len(want))
	}
	for i, w := range want {
		if got[i].Name != w.name {
			t.Errorf("Stats[%d].Name = %q, want %q", i, got[i].Name, w.name)
		}
		if got[i].Stat == nil {
			t.Errorf("Stats[%d] (%s).Stat is nil", i, w.name)
			continue
		}
		if maxConns := got[i].Stat.MaxConns(); maxConns != w.maxConns {
			t.Errorf("Stats[%d] (%s).Stat.MaxConns() = %d, want %d", i, w.name, maxConns, w.maxConns)
		}
	}
}
