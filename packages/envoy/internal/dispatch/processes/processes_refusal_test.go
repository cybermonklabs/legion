package processes

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARegistrationAtOwnerLockProtocolZeroIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	current := mustRegister(t, database, "current", "K0")

	const refusal = "server_processes refuses owner-lock protocol 0; use legion-envoy-v51.5.9 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)"
	const insert = `
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`
	for _, row := range []struct {
		name, instance, sql string
	}{
		{"new row", uuid.NewString(), insert},
		{"existing row", current.ID, insert + ` on conflict (instance) do update set heartbeat_at = now()`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), row.sql, row.instance, "earlier", "build-earlier",
				fingerprints(t, "K0"), 1, 1, "", false)
			if err == nil {
				t.Fatalf("registration without owner_lock_protocol succeeded; want SQLSTATE %s and %q", pgerrcode.CheckViolation, refusal)
			}
			if state := store.ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().Message != refusal {
				t.Fatalf("registration without owner_lock_protocol: %v; want SQLSTATE %s and the message %q", err, pgerrcode.CheckViolation, refusal)
			}
		})
	}
}
