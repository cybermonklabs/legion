package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A store Open hands a test with WithCapabilities carries the one fixture identity on every
// session it opens: FixtureInstance and the keys it was given, sorted and comma-separated, on a
// pooled connection, on a separate pool the store opens on demand (the rooms'), on a pool opened
// from Pool.Config (as the server process registry's is), and after reset all. A store Open hands
// a test without it carries no dispatch. setting at all, as before.
func TestOpenWithCapabilitiesCarriesTheFixtureIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const readIdentity = `select current_setting('dispatch.instance', true), current_setting('dispatch.capabilities', true)`
	read := func(what string, row pgx.Row) (instance, capabilities *string) {
		t.Helper()
		if err := row.Scan(&instance, &capabilities); err != nil {
			t.Fatalf("%s: read the identity: %v", what, err)
		}
		return instance, capabilities
	}
	declared := Open(t, WithCapabilities("fixture-b", "fixture-a"))
	requireFixture := func(what string, row pgx.Row) {
		t.Helper()
		instance, capabilities := read(what, row)
		if instance == nil || *instance != FixtureInstance || capabilities == nil || *capabilities != "fixture-a,fixture-b" {
			t.Errorf("%s reads dispatch.instance %v and dispatch.capabilities %v, want %q and %q",
				what, deref(instance), deref(capabilities), FixtureInstance, "fixture-a,fixture-b")
		}
	}
	requireFixture("a pooled connection", declared.Pool.QueryRow(ctx, readIdentity))
	rooms, err := declared.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	requireFixture("a connection of the rooms pool", rooms.QueryRow(ctx, readIdentity))
	copied, err := pgxpool.NewWithConfig(ctx, declared.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool from Pool.Config: %v", err)
	}
	t.Cleanup(copied.Close)
	requireFixture("a pool opened from Pool.Config", copied.QueryRow(ctx, readIdentity))
	conn, err := declared.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a pooled connection: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "reset all"); err != nil {
		t.Fatalf("reset all: %v", err)
	}
	requireFixture("a pooled connection after reset all", conn.QueryRow(ctx, readIdentity))

	plain := Open(t)
	if instance, capabilities := read("a store Open hands without WithCapabilities", plain.Pool.QueryRow(ctx, readIdentity)); instance != nil || capabilities != nil {
		t.Errorf("a store Open hands without WithCapabilities reads dispatch.instance %v and dispatch.capabilities %v, want null for both",
			deref(instance), deref(capabilities))
	}
}

// deref prints a setting a read may answer null for.
func deref(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}
