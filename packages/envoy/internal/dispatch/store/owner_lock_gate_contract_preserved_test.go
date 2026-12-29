package store

import (
	"context"
	"strings"
	"testing"
)

func TestTheOwnerLockGateContractPreservesSupportedCallsAndRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	preserved := func() string {
		t.Helper()
		var objects string
		if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
			'functions', (select jsonb_agg(jsonb_build_array(p.oid, pg_get_functiondef(p.oid)) order by p.oid)
				from pg_proc p where p.oid in (
					'public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure,
					'public.owner_lock_legacy_arrival()'::regprocedure,
					'public.owner_lock_legacy_registration()'::regprocedure)),
			'triggers', (select jsonb_agg(jsonb_build_array(t.oid, pg_get_triggerdef(t.oid)) order by t.oid)
				from pg_trigger t where t.tgname in ('dashboard_builds_owner_lock_legacy_arrival', 'server_processes_owner_lock_legacy_arrival')))::text`).Scan(&objects); err != nil {
			t.Fatal(err)
		}
		return objects
	}
	before := preserved()
	if err := database.MigrateThrough(ctx, ownerLockGateContractVersion); err != nil {
		t.Fatal(err)
	}
	if after := preserved(); after != before {
		t.Fatal("the contraction changed the supported owner_lock or the permanent refusal objects")
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := callStagedOwnerLock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select * from public.owner_lock('invalid', $1, array['issue:CONTRACT-1'], 600, 3600)`, OwnerLockNamespace)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	if err == nil || !strings.Contains(err.Error(), "owner_lock: no lock mode invalid") {
		t.Fatalf("invalid owner-lock mode answered %v, want its existing refusal", err)
	}
	for _, statement := range []string{
		`insert into dashboard_builds (build, entry, owner_lock_protocol) values ('contract-protocol-zero', '/assets/zero.js', 0)`,
		`insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'contract-protocol-zero', 0)`,
	} {
		_, err := database.Pool.Exec(ctx, statement)
		if !ReadSQLState(err).Is("23514") || !strings.Contains(err.Error(), "use legion-envoy-v51.5.9 or later") {
			t.Fatalf("permanent protocol-zero refusal answered %v", err)
		}
	}
}
