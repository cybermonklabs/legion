package processes

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARegistrationAtOwnerLockProtocolZeroIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	current := mustRegister(t, database, "current", "K0")

	const refusal = "server_processes refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in packages/envoy/cmd/dispatch/README.md)"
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
				t.Fatalf("registration without owner_lock_protocol succeeded; want SQLSTATE 23514 and %q", refusal)
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" ||
				!strings.Contains(pgErr.Message, "server_processes") ||
				!strings.Contains(pgErr.Message, "owner-lock protocol 0") ||
				!strings.Contains(pgErr.Message, "use a build that carries 91be99d7ce57 or later") {
				t.Fatalf("registration without owner_lock_protocol: %v; want SQLSTATE 23514 and a message like %q", err, refusal)
			}
		})
	}
}
