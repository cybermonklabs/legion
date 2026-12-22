package testlimits

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPostgresServiceAllowsAFullSizeServer(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" && os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("set LEGION_TEST_PG_DSN to a full-size PostgreSQL test server")
	}
	if dsn == "" {
		t.Fatal("Bazel did not supply LEGION_TEST_PG_DSN")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatalf("connect to test PostgreSQL: %v", err)
	}
	defer conn.Close(t.Context())

	var allowed, reserved int
	if err := conn.QueryRow(t.Context(), `select current_setting('max_connections')::int,
		current_setting('superuser_reserved_connections')::int`).Scan(&allowed, &reserved); err != nil {
		t.Fatalf("read PostgreSQL connection limit and reserve: %v", err)
	}
	if available := allowed - reserved; available < FullSizeServerConnections {
		t.Fatalf("PostgreSQL allows %d connections minus %d reserved = %d; Dispatch needs %d",
			allowed, reserved, available, FullSizeServerConnections)
	}
}
