package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testservicetiming"
)

// bazelFilledEnv, where it is 1, says the server was restored from an archive that a Bazel action
// made after it filled each Snapshot Filled's template on it (BuildSnapshotFilled), so the server
// holds those templates: makeFilled finds each one (findSnapshotFilled) and fills none.
// bazel/go/services.bzl gives it to the services of such servers, beside DISPATCH_TEST_BAZEL_TEMPLATE.
const bazelFilledEnv = "DISPATCH_TEST_BAZEL_FILLED"

// snapshotPrefix begins the name of each Snapshot Filled's template. No sweep of this package
// selects it: the sweeps take dispatch_test_run_, dispatch_template_run_ and Open's scheme's
// dispatch_shared_v1_ alone.
const snapshotPrefix = "dispatch_snapshot_"

// snapshotTemplate is the name and the digest of key's Snapshot template. The digest, which the
// template carries as its comment, is of key and of Open's template's digest (templateDigest), so a
// server restored from an archive made for another Key, or on another set of migrations, holds no
// template of this name and digest. The Fill's code is in neither: the program that ran the Fill
// is an input of the archive's action, so Bazel builds the archive again whenever that code
// changes, and only Bazel's service of the archive sets bazelFilledEnv.
func snapshotTemplate(key string) (name, digest string, err error) {
	open, err := openSet.digest()
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(key + "\x00" + open))
	digest = hex.EncodeToString(sum[:])
	return snapshotPrefix + digest[:16], digest, nil
}

// errSnapshotFrom refuses a Snapshot Filled that sets From: the action copies Open's template
// alone.
var errSnapshotFrom = errors.New("a Snapshot Filled copies Open's template, so it sets no From")

// snapshotLeftOpenWait bounds how long BuildSnapshotFilled waits for the backends of the Fill's
// closed connections to end before it reads a session still on the template as one the Fill left.
const snapshotLeftOpenWait = 30 * time.Second

// snapshotFillBound bounds a Snapshot Filled's Fill in BuildSnapshotFilled, which no test deadline
// bounds: the Fill's context ends then, and a wait in it that reads that context fails with its
// last reading.
const snapshotFillBound = 15 * time.Minute

// BuildSnapshotFilled makes filled's template under its Snapshot name (snapshotTemplate) on the
// snapshot action's private PostgreSQL server, whose socket directory is socketDir, as makeFilled
// makes a filled template: a file copy of open, Open's template, which BuildBazelTemplate made on
// the same server, with JIT off and the role's statement timeout, filled by filled.Fill through a
// store of its own (fillThroughStore) and closed to connections. It then gives the template its
// digest as its comment, which findSnapshotFilled requires, and answers its name. It is for the
// program the Bazel action runs before it archives the server's data directory
// (bazel/postgres/pg_snapshot.sh); a server that already holds the template fails it.
func BuildSnapshotFilled(socketDir, open string, filled Filled) (string, error) {
	if !filled.Snapshot {
		return "", fmt.Errorf("Filled %q does not set Snapshot, so no server would look for its template", filled.Key)
	}
	if filled.From != nil {
		return "", fmt.Errorf("Filled %q copies Filled %q: %w", filled.Key, filled.From.Key, errSnapshotFrom)
	}
	ctx := context.Background()
	server := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		RawQuery: url.Values{"host": {socketDir}, "sslmode": {"disable"}}.Encode(),
	}
	conn, err := connectTemplate(server, time.Time{}, false)
	if err != nil {
		return "", err
	}
	defer conn.Close(ctx)
	name, digest, err := snapshotTemplate(filled.Key)
	if err != nil {
		return "", fmt.Errorf("name the Snapshot template of Filled %q: %w", filled.Key, err)
	}
	for _, statement := range []string{
		cloneStatement(name, open),
		testdb.WithoutJIT(name),
		testdb.WithRoleStatementTimeout(name, store.RoleStatementTimeout),
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return "", fmt.Errorf("make the Snapshot template %s of Filled %q (%s): %w", name, filled.Key, statement, err)
		}
	}
	fill := func(ctx context.Context, database *store.Store) error {
		ctx, cancel := context.WithTimeout(ctx, snapshotFillBound)
		defer cancel()
		if err := filled.Fill(ctx, database); err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("the Fill did not end within %s: %w", snapshotFillBound, err)
			}
			return err
		}
		return nil
	}
	closed, err := fillThroughStore(filled.Key, databaseURL(server, name), fill)
	if err != nil {
		return "", fmt.Errorf("fill the Snapshot template %s: %w", name, err)
	}
	if err := noSnapshotSessionLeft(ctx, conn, name, closed); err != nil {
		return "", fmt.Errorf("the Fill of Filled %q: %w", filled.Key, err)
	}
	for _, statement := range []string{
		"alter database " + pgx.Identifier{name}.Sanitize() + " with allow_connections false",
		"comment on database " + pgx.Identifier{name}.Sanitize() + " is '" + digest + "'",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return "", fmt.Errorf("close the Snapshot template %s of Filled %q and give it its digest: %w", name, filled.Key, err)
		}
	}
	return name, nil
}

// noSnapshotSessionLeft is noSessionLeftOpen for the snapshot action, which has no test deadline:
// it waits up to snapshotLeftOpenWait for Postgres to end the backends closed names, those of the
// connections the Fill's pools closed or the Fill took out of them and closed (fillThroughStore),
// and then fails on any client session still on template, which is one the Fill left open. A
// session that is not among closed fails it however soon it would have ended.
func noSnapshotSessionLeft(ctx context.Context, conn *pgx.Conn, template string, closed []int32) error {
	end := time.Now().Add(snapshotLeftOpenWait)
	for {
		rows, err := conn.Query(ctx, `
			select pid, format('pid %s, application_name %L, state %L', pid, application_name, state)
			from pg_stat_activity
			where datname = $1 and backend_type = 'client backend'
			order by backend_start, pid`, template)
		if err != nil {
			return fmt.Errorf("read the sessions on %s: %w", template, err)
		}
		type session struct {
			PID  int32
			Line string
		}
		sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[session])
		if err != nil {
			return fmt.Errorf("read the sessions on %s: %w", template, err)
		}
		ending := slices.ContainsFunc(sessions, func(s session) bool { return slices.Contains(closed, s.PID) })
		if !ending {
			if len(sessions) == 0 {
				return nil
			}
			lines := make([]string, len(sessions))
			for i, s := range sessions {
				lines[i] = s.Line
			}
			return fmt.Errorf("%d session(s) the Fill did not close are still on %s after it returned: %v", len(sessions), template, lines)
		}
		if time.Now().After(end) {
			return fmt.Errorf("Postgres did not end the backends of the Fill's %d closed connections on %s in %s: %d session(s) still there", len(closed), template, snapshotLeftOpenWait, len(sessions))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// heldSnapshot answers key's Snapshot template (snapshotTemplate) and whether the server holds it:
// a database of that name, closed to connections, whose comment is that digest.
func heldSnapshot(key string, end time.Time, bounded bool) (name, digest string, held bool, err error) {
	name, digest, err = snapshotTemplate(key)
	if err != nil {
		return "", "", false, err
	}
	connection, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return "", "", false, err
	}
	defer connection.Release()
	err = connection.QueryRow(context.Background(), `select exists (
		select from pg_database
		where datname = $1 and not datallowconn and datconnlimit <> -2
			and shobj_description(oid, 'pg_database') = $2
	)`, name, digest).Scan(&held)
	if err != nil {
		return "", "", false, fmt.Errorf("read the Bazel snapshot's template %s: %w", name, err)
	}
	return name, digest, held, nil
}

// findSnapshotFilled answers filled's template on a server that holds it (bazelFilledEnv): the
// database of its Snapshot name, closed to connections, whose comment is its digest
// (heldSnapshot), as serverTemplate requires Open's on a server restored from a snapshot. It
// makes nothing and fills nothing, so where the server holds no such database its error fails every
// test that asks: a service that declares the archive never fills a replacement. Its entry is kept,
// so Run leaves the template on the server. It writes the template's timing line
// (testservicetiming.Template), the time of the look.
func findSnapshotFilled(filled Filled, end time.Time, bounded bool) (string, error) {
	entry := templateEntry(filled.Key)
	entry.once.Do(func() {
		entry.kept = true
		began := time.Now()
		if filled.From != nil {
			entry.err = fmt.Errorf("Filled %q copies Filled %q: %w", filled.Key, filled.From.Key, errSnapshotFrom)
			return
		}
		name, digest, held, err := heldSnapshot(filled.Key, end, bounded)
		if err != nil {
			entry.err = err
			return
		}
		if !held {
			entry.err = fmt.Errorf("the Bazel snapshot holds no template %s, closed to connections with the digest %s of this Key and these migrations as its comment", name, digest)
			return
		}
		entry.name = name
		entry.err = testservicetiming.Template(time.Since(began), testdb.Endpoint(shared.server.String()))
	})
	return entry.name, entry.err
}
