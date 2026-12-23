package textversionstest

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const holdSigningKey = "spec-vector-hold"

func HoldSpecVectors(t testing.TB, database *store.Store) (release func()) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(t.Context(), `
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version,
				schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake,
				native_removal_protocol)
			values (gen_random_uuid(), '', '', $1, $2, $3, '', false, $4, $5, $6)
			returning instance
		), registration as (
			insert into server_process_excerpts_owed_by_document (instance)
			select instance from registered
		)
		select instance::text from registered`,
		[]string{holdSigningKey}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
		processes.LegionStateIntake, processes.NativeRemovalProtocol).Scan(&instance); err != nil {
		t.Fatalf("write a server process that holds the keyword spec vector pass: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if _, err := database.Pool.Exec(context.Background(), `
				with removed as (
					delete from server_processes where instance = $1::uuid
					returning instance
				)
				delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`,
				instance); err != nil {
				t.Errorf("delete the server process that holds the keyword spec vector pass: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}
