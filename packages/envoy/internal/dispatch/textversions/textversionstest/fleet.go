package textversionstest

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// holdSigningKey is the signing key fingerprint of the row HoldSpecVectors writes. Register needs
// one. Within processes.LiveWindow of the row's insert, admit refuses a process whose key set does
// not share it (processes.ErrKeySetMismatch), since it compares only live peers and the row's
// heartbeat is never renewed; Register waits on that refusal until the row lapses, so a process
// that registers meanwhile starts only once LiveWindow has passed since the insert. A test that
// holds the pass registers no process of its own meanwhile.
const holdSigningKey = "spec-vector-hold"

// HoldSpecVectors holds the keyword table's pass in database, the switch a test turns the rule off
// with: the pass narrows no issue version while a process of a build that reads no narrowed
// version is in the fleet (processes.EarlierKeywordSpecVectors), and the fill writes every
// version whole in any case. It writes a server_processes row as this build registers one, with
// the columns processes.Register writes, this build's document schema numbers
// (pmdoc.SchemaVersion, pmdoc.SchemaCreatable), owner lock protocol (store.OwnerLockProtocol) and
// Legion state intake (processes.LegionStateIntake), and its row in
// server_process_excerpts_owed_by_document, so that it reads the excerpts a document owes from the
// document's row (processes.Process.ExcerptsOwedByDocument), no embedder and no bucket, but with
// keyword_spec_vectors 0, the one column that may differ: a row at 0 in the fleet columns reads
// as a build before them, which holds every document read-only
// (processes.Process.PredatesFleetColumns). The row's heartbeat is its insert's now(), which the
// fleet read counts for store.OwnerLockLegacyWindow, longer than any test.
//
// It answers release, which deletes both rows at once so the pass writes again; the test's
// cleanup deletes them otherwise, and a second delete does nothing.
func HoldSpecVectors(t testing.TB, database *store.Store) (release func()) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(t.Context(), `
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys, schema_version,
				schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake,
				keyword_spec_vectors)
			values (gen_random_uuid(), '', '', $1, $2, $3, '', false, $4, $5, 0)
			returning instance
		), registration as (
			insert into server_process_excerpts_owed_by_document (instance)
			select instance from registered
		)
		select instance::text from registered`,
		[]string{holdSigningKey}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol,
		processes.LegionStateIntake).Scan(&instance); err != nil {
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
