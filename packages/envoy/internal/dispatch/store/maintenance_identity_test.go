package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMaintenanceIdentitiesShareThePrefixAndFit: every maintenance backend's application_name
// starts with the prefix the repair gate reads, names a kind of its own after it, and
// fits in the 63 bytes PostgreSQL keeps of an application_name (NAMEDATALEN − 1), so the server
// never truncates one into another; and the condition over pg_stat_activity holds the login and the
// database.
func TestMaintenanceIdentitiesShareThePrefixAndFit(t *testing.T) {
	t.Parallel()
	if MaintenanceApplicationPrefix != "dispatch-maintenance:" {
		t.Fatalf("MaintenanceApplicationPrefix = %q, want %q, the identity the repair gate matches", MaintenanceApplicationPrefix, "dispatch-maintenance:")
	}
	seen := map[string]bool{}
	for _, name := range []string{
		MaintenanceIndexBuildApplication,
		MeaningVectorPassApplicationName,
	} {
		kind, found := strings.CutPrefix(name, MaintenanceApplicationPrefix)
		if !found || kind == "" {
			t.Errorf("%q does not start with %q and name a kind after it", name, MaintenanceApplicationPrefix)
		}
		if len(name) > 63 {
			t.Errorf("%q is %d bytes, more than the 63 PostgreSQL keeps", name, len(name))
		}
		if seen[name] {
			t.Errorf("%q names two kinds of maintenance backend", name)
		}
		seen[name] = true
	}
	for _, clause := range []string{"a.datname = pg_catalog.current_database()", "a.usename = current_user"} {
		if !strings.Contains(MaintenanceBackend, clause) {
			t.Errorf("MaintenanceBackend = %q, want it to hold %q", MaintenanceBackend, clause)
		}
	}
}

// TestAServerIndexBuildCarriesTheMaintenanceIdentity: while a search index build runs, its backend's
// application_name is dispatch-maintenance:index-build, so a repair gate leaves it out
// (MaintenanceBackend). Its connection never goes back to the pool: once the build has ended, every
// connection the pool of two can give, the one that ran the build's reads among them, carries the
// pool's own name, read before the build. A connection that went back would carry the build's.
func TestAServerIndexBuildCarriesTheMaintenanceIdentity(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, poolOf(2))
	var own string
	if err := s.Pool.QueryRow(ctx, `select current_setting('application_name')`).Scan(&own); err != nil {
		t.Fatal(err)
	}
	if own == MaintenanceIndexBuildApplication {
		t.Fatalf("the pool's own name is %q, the build's, so the test cannot tell the two apart", own)
	}
	slow := slowSearchIndex(t, s, false)
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := s.buildSearchIndexes(ctx, []SearchIndex{slow})
		answered <- answer{built, err}
	}()
	pid := awaitIndexBuildPhase(t, s, slow.Name, "building index")
	var name string
	var maintenance bool
	if err := connectForTest(t, ctx, s).QueryRow(ctx, `select a.application_name, `+MaintenanceBackend+`
		from pg_stat_activity a where a.pid = $1`, pid).Scan(&name, &maintenance); err != nil {
		t.Fatal(err)
	}
	if name != MaintenanceIndexBuildApplication || !maintenance {
		t.Errorf("the building backend %d is named %q (a maintenance backend: %t), want %q", pid, name, maintenance, MaintenanceIndexBuildApplication)
	}
	got := testwait.Receive(t, "the build's answer", answered)
	if got.err != nil || !slices.Equal(got.built, []SearchIndexBuildResult{{Name: slow.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the build returned %+v, %v, want %s built", got.built, got.err, slow.Name)
	}
	var held []*pgxpool.Conn
	t.Cleanup(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	for range 2 {
		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		var after string
		if err := conn.QueryRow(ctx, `select current_setting('application_name')`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != own {
			t.Errorf("after the build a connection of the pool is named %q, want the pool's own %q", after, own)
		}
	}
}
