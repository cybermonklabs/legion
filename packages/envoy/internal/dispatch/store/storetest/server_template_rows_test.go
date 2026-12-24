package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rowScheme(t *testing.T) scheme {
	t.Helper()
	tag := randomHex(t, 4)
	return scheme{
		prefix:     "storetest_row_" + tag + "_",
		buildClass: "storetest row build " + tag,
		holdClass:  "storetest row hold " + tag,
	}
}

func rowDigest(t *testing.T) string {
	t.Helper()
	return randomHex(t, 32)
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("random bytes: %v", err)
	}
	return hex.EncodeToString(random)
}

func rowMigrate(databaseURL string) error {
	return migrateRowSet(databaseURL, "")
}

func rowAdmin(t *testing.T, s scheme) *pgx.Conn {
	t.Helper()
	ready(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
	if err != nil {
		t.Fatalf("open the row's own connection to the server: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	testcleanup.Add(t, func() {
		names, err := databasesUnder(conn, s.prefix)
		if err != nil {
			t.Errorf("list the row's databases to drop them: %v", err)
			return
		}
		dropDatabases(t, conn, names...)
	})
	return conn
}

func databasesUnder(conn *pgx.Conn, prefix string) ([]string, error) {
	rows, err := conn.Query(context.Background(), "select datname from pg_database where starts_with(datname, $1) order by datname", prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func rowDatabases(t *testing.T, conn *pgx.Conn, prefix string) []string {
	t.Helper()
	names, err := databasesUnder(conn, prefix)
	if err != nil {
		t.Fatalf("list the databases under %s: %v", prefix, err)
	}
	return names
}

func dropDatabases(t *testing.T, conn *pgx.Conn, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := conn.Exec(context.Background(), "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			t.Errorf("drop the row's database %s: %v", name, err)
		}
	}
}

func databaseExists(t *testing.T, conn *pgx.Conn, name string) bool {
	t.Helper()
	var found bool
	if err := conn.QueryRow(context.Background(), "select exists (select from pg_database where datname = $1)", name).Scan(&found); err != nil {
		t.Fatalf("look for the database %s: %v", name, err)
	}
	return found
}

func currentLogin(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var login string
	if err := conn.QueryRow(context.Background(), "select current_user::text").Scan(&login); err != nil {
		t.Fatalf("read the row's login: %v", err)
	}
	return login
}

func rowTemplateConn(t *testing.T, server url.URL) *templateConn {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	c, err := openTemplateConn(server, end, bounded)
	if err != nil {
		t.Fatalf("open a template connection: %v", err)
	}
	testcleanup.Add(t, func() { closeTemplateConn(c) })
	return c
}

func closeTemplateConn(c *templateConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.Close(context.Background())
}

func awaitBackendEnd(t *testing.T, conn *pgx.Conn, pid int, what string) {
	t.Helper()
	testwait.Until(t, "the backend "+fmt.Sprint(pid)+" of "+what+" to end and let its locks go", func() (string, bool) {
		var listed bool
		if err := conn.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)
			or exists (select from pg_locks where pid = $1)`, pid).Scan(&listed); err != nil {
			t.Fatalf("read whether the backend %d is listed: %v", pid, err)
		}
		return fmt.Sprintf("listed: %t", listed), !listed
	})
}

func askRowTemplate(t *testing.T, c *templateConn, s scheme, digest string) (name string, made bool, swept []string) {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	name, made, swept, err := serverTemplate(c, s, digest, rowMigrate, end, bounded)
	if err != nil {
		t.Fatalf("find or make the template of the set %s under %s: %v", digest[:16], s.prefix, err)
	}
	return name, made, swept
}

type buildLockState struct {
	granted, queued, inPostgres bool
}

func (b buildLockState) String() string {
	switch {
	case b.granted:
		return fmt.Sprintf("granted, in postgres: %t", b.inPostgres)
	case b.queued:
		return fmt.Sprintf("queued, in postgres: %t", b.inPostgres)
	}
	return "no request"
}

func buildLockOf(t *testing.T, conn *pgx.Conn, s scheme, pid int) buildLockState {
	t.Helper()
	var granted, inPostgres bool
	err := conn.QueryRow(context.Background(), `select granted, database = (select oid from pg_database where datname = 'postgres')
		from pg_locks
		where pid = $1 and locktype = 'advisory' and classid = hashtext($2)::oid and objid = 0 and objsubid = 2`, pid, s.buildClass).Scan(&granted, &inPostgres)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return buildLockState{}
	case err != nil:
		t.Fatalf("read the build lock's request of the backend %d from pg_locks: %v", pid, err)
	}
	return buildLockState{granted: granted, queued: !granted, inPostgres: inPostgres}
}
