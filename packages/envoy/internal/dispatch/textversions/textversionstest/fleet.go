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

const holdSigningKey = "spec-vector-hold"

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
