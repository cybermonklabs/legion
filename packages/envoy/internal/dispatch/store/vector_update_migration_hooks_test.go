//go:build testhooks

package store

import (
	"context"
	"testing"
)

func TestABaselineMovesAnOlderVectorItsLoginOwns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	newest := newestBaseline(t, migrations)
	s := openEmptyTestStore(t)
	requireSuperuser(t, s)
	requireVectorTarget(t, s)
	if _, err := s.Pool.Exec(ctx, `create extension vector`); err != nil {
		t.Fatalf("create vector: %v", err)
	}
	created := readVectorState(t, s)
	if created.Version != vectorUpdateTarget || created.Commented == 0 {
		t.Fatalf("the server created vector %+v; want %s, its objects commented", created, vectorUpdateTarget)
	}
	recordVectorAt(t, s, "0.8.5")
	runs := countBaselineRuns(s)
	if err := s.MigrateThrough(ctx, newest.Version); err != nil {
		t.Fatalf("migrate through %s: %v", newest.Name, err)
	}
	if *runs != 1 {
		t.Fatalf("the migration through %s ran a baseline %d times, want once: without it this test shows only what the ordinary files do", newest.Name, *runs)
	}
	requireVectorRecorded(t, s)
	if after := readVectorState(t, s); after != created {
		t.Fatalf("an empty database that held vector 0.8.5 holds %+v after %s; want %+v, as the whole set leaves it", after, newest.Name, created)
	}
}
