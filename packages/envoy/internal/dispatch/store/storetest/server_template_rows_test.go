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

// Shared support for server_template_children_test.go. A row that calls serverTemplate in this
// process (askRowTemplate) does so on connections of its own: a connection is a session to
// Postgres, as a process's template connection is, and Postgres never makes a session wait on an
// advisory lock it holds itself, so a row's "other process" is another connection. Each row makes
// its templates under a scheme of its own (rowScheme), with a fake migrate that creates one table
// (rowMigrate), so it never holds, waits on or sweeps a real template, and no real build or listing
// meets one of its own; and it drops every database it made once it ends (rowAdmin).

// rowScheme is a scheme of the row's own: the prefix storetest_row_ and 8 random hex, and a build
// lock class and a hold class that carry the same hex, so the row's templates, builds, build lock
// and holds meet no real template's and no other row's, and a sweep of the row's drops only the
// row's own.
func rowScheme(t *testing.T) scheme {
	t.Helper()
	tag := randomHex(t, 4)
	return scheme{
		prefix:     "storetest_row_" + tag + "_",
		buildClass: "storetest row build " + tag,
		holdClass:  "storetest row hold " + tag,
	}
}

// rowDigest is the digest of a fake migration set of the row's own: 64 random hex, whose first 16
// name its template (templateName).
func rowDigest(t *testing.T) string {
	t.Helper()
	return randomHex(t, 32)
}

// randomHex is n random bytes in hex.
func randomHex(t *testing.T, n int) string {
	t.Helper()
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("random bytes: %v", err)
	}
	return hex.EncodeToString(random)
}

// rowMigrate is the rows' fake migrate: it creates the one table storetest_row_set in the build
// (migrateRowSet), with no gate.
func rowMigrate(databaseURL string) error {
	return migrateRowSet(databaseURL, "")
}

// rowAdmin opens the row's own connection to the server's postgres database, beside the
// connections it hands serverTemplate, for what the row reads and makes by hand. When t ends it
// drops on it every database whose name begins with s's prefix, the row's templates, builds and
// clones, then closes it. It skips t where DISPATCH_TEST_DATABASE_URL is unset (ready).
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

// databasesUnder lists, in order, every database on conn's server whose name begins with prefix.
func databasesUnder(conn *pgx.Conn, prefix string) ([]string, error) {
	rows, err := conn.Query(context.Background(), "select datname from pg_database where starts_with(datname, $1) order by datname", prefix)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// rowDatabases is databasesUnder for a row, which fails t where the read does.
func rowDatabases(t *testing.T, conn *pgx.Conn, prefix string) []string {
	t.Helper()
	names, err := databasesUnder(conn, prefix)
	if err != nil {
		t.Fatalf("list the databases under %s: %v", prefix, err)
	}
	return names
}

// dropDatabases drops each of names that exists, on conn, ending any session still on it, as a
// sweep does: a row drops what it made whatever state it failed in. A drop that fails fails t and
// leaves the rest to be tried.
func dropDatabases(t *testing.T, conn *pgx.Conn, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := conn.Exec(context.Background(), "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
			t.Errorf("drop the row's database %s: %v", name, err)
		}
	}
}

// databaseExists reports whether a database named name is on conn's server.
func databaseExists(t *testing.T, conn *pgx.Conn, name string) bool {
	t.Helper()
	var found bool
	if err := conn.QueryRow(context.Background(), "select exists (select from pg_database where datname = $1)", name).Scan(&found); err != nil {
		t.Fatalf("look for the database %s: %v", name, err)
	}
	return found
}

// currentLogin is conn's login, current_user, whose key names its templates (loginKey).
func currentLogin(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var login string
	if err := conn.QueryRow(context.Background(), "select current_user::text").Scan(&login); err != nil {
		t.Fatalf("read the row's login: %v", err)
	}
	return login
}

// rowTemplateConn opens a template connection on server (openTemplateConn), its connect bounded by
// t's connect end, and closes it when t ends: one process's, to Postgres.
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

// closeTemplateConn closes c, and with it every hold it took, once no call of serverTemplate has
// c's mutex.
func closeTemplateConn(c *templateConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.Close(context.Background())
}

// awaitBackendEnd waits, reading conn, until Postgres lists neither the backend pid, which what
// names, nor a lock of it.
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

// askRowTemplate has c find or make s's template of digest, as serverTemplate does for a process,
// with the rows' fake migrate and t's connect end, and fails t where it errs.
func askRowTemplate(t *testing.T, c *templateConn, s scheme, digest string) (name string, made bool, swept []string) {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	name, made, swept, err := serverTemplate(c, s, digest, rowMigrate, end, bounded)
	if err != nil {
		t.Fatalf("find or make the template of the set %s under %s: %v", digest[:16], s.prefix, err)
	}
	return name, made, swept
}

// buildLockState is how one backend stands on a scheme's build lock, as pg_locks lists its one
// request for it: granted the lock, or queued behind it, and whether the request is in the
// server's postgres database. Neither is true where the backend asked for none.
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

// buildLockOf reads, on conn, how the backend pid stands on s's build lock. Postgres lists
// pg_advisory_lock(hashtext(<class>), 0) as an advisory lock of classid hashtext(<class>), objid 0
// and objsubid 2, the two-key form. It reads the backend's own request, never the wait event
// (docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md, "A test reads a lock wait from pg_locks").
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
