package textversionstest

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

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
// version whole in any case. It registers a process with processes.RegisterStatement, the
// statement processes.Register's admission runs, with this build's document schema numbers
// (pmdoc.SchemaVersion, pmdoc.SchemaCreatable), owner lock protocol (store.OwnerLockProtocol),
// Legion state intake (processes.LegionStateIntake), version forms (processes.VersionForms) and
// rank lock order (processes.RankLockOrder), and so with its excerpt and block spans registration
// rows: it reads the excerpts a document owes from the document's row
// (processes.Process.ExcerptsOwedByDocument), with no embedder, no bucket and no command-bar run
// shape. Its keyword
// registration is 0, the one fact that differs from this build's registration, so its keyword
// reading is 0. Its document schema numbers remain this build's: a row at 0 in those fleet
// columns would hold every document read-only (processes.Process.PredatesFleetColumns). The row's
// heartbeat is its insert's now(), which the fleet read counts for store.OwnerLockLegacyWindow,
// longer than any test.
//
// It answers release, which deletes its rows at once with processes.DeregisterStatement, as
// Deregister does, so the pass writes again; the test's cleanup deletes them otherwise, and a
// second delete does nothing.
func HoldSpecVectors(t testing.TB, database *store.Store) (release func()) {
	t.Helper()
	instance := uuid.NewString()
	if _, err := database.Pool.Exec(t.Context(), processes.RegisterStatement,
		instance, "", "", []string{holdSigningKey}, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), "", false,
		store.OwnerLockProtocol, processes.LegionStateIntake, 0, processes.VersionForms, nil, processes.RankLockOrder, 0); err != nil {
		t.Fatalf("write a server process that holds the keyword spec vector pass: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if _, err := database.Pool.Exec(context.Background(), processes.DeregisterStatement, instance); err != nil {
				t.Errorf("delete the server process that holds the keyword spec vector pass: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}
