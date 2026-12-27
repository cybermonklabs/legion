package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// OtherLogin connects to the database config names as a login of the test's own: a role it makes,
// through config's own login, with no privilege beyond connecting, as production's read-only login
// is beside the login that writes; the test grants it what else it needs. When the test ends it
// closes the connection, takes back every privilege the role holds in that database (drop owned)
// and drops the role, so no role of a finished test stays on a server that many tests share. A
// grant the test made in another database keeps the role; none of its callers makes one. config is
// the test's own login's, a store's pool config's ConnConfig among them, and is not changed.
func OtherLogin(t testing.TB, config *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("name another login: %v", err)
	}
	role := "test_other_" + hex.EncodeToString(suffix)
	ident := pgx.Identifier{role}.Sanitize()
	if err := asLogin(ctx, config, `create role `+ident+` login password 'other'`); err != nil {
		t.Fatalf("make another login: %v", err)
	}
	other := config.Copy()
	other.User, other.Password = role, "other"
	conn, err := pgx.ConnectConfig(ctx, other)
	if err != nil {
		_ = asLogin(ctx, config, `drop role if exists `+ident)
		t.Fatalf("connect as another login %s: %v", role, err)
	}
	testcleanup.Add(t, func() {
		_ = conn.Close(context.Background())
		_ = asLogin(context.Background(), config, `drop owned by `+ident, `drop role if exists `+ident)
	})
	return conn
}

// asLogin runs statements, each in a statement of its own, on a connection of config's login that
// it opens for them and closes, and answers the first error.
func asLogin(ctx context.Context, config *pgx.ConnConfig, statements ...string) error {
	conn, err := pgx.ConnectConfig(ctx, config.Copy())
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
