package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OpenBeforeExplicitMergeUpgrade clones a current Dispatch store with the explicit merge migration pending.
func OpenBeforeExplicitMergeUpgrade(t testing.TB) *store.Store {
	t.Helper()
	return OpenWithout(t, 20261231080953)
}

// ActivateNamedMergeFixture certifies an isolated database whose only reader is the in-process test server.
func ActivateNamedMergeFixture(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var instance string
	if err := tx.QueryRow(ctx, `insert into public.server_processes
		(instance, commit, dashboard_build, signing_keys, schema_version, owner_lock_protocol, named_merge_reader)
		values (gen_random_uuid(), 'named-merge-fixture', '', '{fingerprint}', $1, $2, true)
		returning instance::text`, pmdoc.BuiltSchemaVersion(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register the isolated fixture's reader: %v", err)
	}
	var fence string
	var known []string
	if err := tx.QueryRow(ctx, `select token::text, public.begin_named_merge_activation(token)::text[]
		from (select gen_random_uuid() as token) as fixture`).Scan(&fence, &known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the fixture's database with no predecessor registrations: %v, %v", known, err)
	}
	var activated bool
	if err := tx.QueryRow(ctx, `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate the fixture's reader: %t, %v", activated, err)
	}
	if _, err := tx.Exec(ctx, `delete from public.server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("remove the isolated fixture's reader: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
