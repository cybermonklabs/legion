package store

import (
	"context"
	"testing"
)

func TestStatsNamesEveryPoolOfTheStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)

	initial := database.Pool.Stats()
	if len(initial) != 1 || initial[0].Name != "shared" || initial[0].Stat == nil || initial[0].Stat.MaxConns() != sharedPoolSize {
		t.Fatalf("initial Stats = %+v, want only shared (MaxConns=%d)", initial, sharedPoolSize)
	}

	if _, err := database.Pool.TextTrees(); err != nil {
		t.Fatalf("open text-trees pool: %v", err)
	}
	if _, err := database.Pool.Horizon(); err != nil {
		t.Fatalf("open horizon pool: %v", err)
	}
	if _, err := database.Pool.Compaction(); err != nil {
		t.Fatalf("open compaction pool: %v", err)
	}
	if _, err := database.Pool.Outbox(); err != nil {
		t.Fatalf("open outbox pool: %v", err)
	}
	if err := database.Pool.OpenRelay(); err != nil {
		t.Fatalf("open relay pool: %v", err)
	}
	if _, err := database.Pool.Leases(); err != nil {
		t.Fatalf("open leases pool: %v", err)
	}
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open listener pool: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := database.Pool.healthPool(); err != nil {
		t.Fatalf("open health pool: %v", err)
	}
	if _, err := database.Pool.RoomAppends(); err != nil {
		t.Fatalf("open room-appends pool: %v", err)
	}
	if _, err := database.Pool.Rooms(); err != nil {
		t.Fatalf("open rooms pool: %v", err)
	}
	if _, err := database.Pool.githubGraphQLPool(false); err != nil {
		t.Fatalf("open the targeted GitHub GraphQL pool: %v", err)
	}
	if _, err := database.Pool.githubGraphQLPool(true); err != nil {
		t.Fatalf("open the bulk GitHub GraphQL pool: %v", err)
	}

	want := []struct {
		name     string
		maxConns int32
	}{
		{"shared", sharedPoolSize},
		{"document rooms", RoomsPoolSize},
		{"document room appends", roomAppendsPoolSize},
		{"health probe", healthPoolSize},
		{"listener", listenerPoolSize},
		{"loop leases", LeasePoolSize},
		{"events outbox", outboxPoolSize},
		{"delivery relay", relayPoolSize},
		{"document compaction", compactionPoolSize},
		{"event horizon", horizonPoolSize},
		{"display tree fill", textTreePoolSize},
		{"GitHub bulk GraphQL", githubGraphQLLanePoolSize},
		{"GitHub targeted GraphQL", githubGraphQLLanePoolSize},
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
