package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// LoginWithNoRights connects to database as a new login that nobody granted anything, which can
// still LISTEN on every channel. The connection closes, and the login is dropped, when t ends. The
// test server's login must be allowed to create roles.
func LoginWithNoRights(t testing.TB, database *store.Store) *pgx.Conn {
	t.Helper()
	ctx := testwait.Context(t)
	role, password := "listener_"+strings.ReplaceAll(uuid.NewString(), "-", ""), uuid.NewString()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create the listening login (this test needs a role that may create roles): %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the listening login: %v", err)
		}
	})
	config := database.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = role, password
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the listening login: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}
