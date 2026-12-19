package storetest

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// runName matches the name of a private database or a template of a binary's own: its kind, run_,
// its binary's 16-hex run and its own 16 hex (runDatabaseName). The run_ keeps these names out of
// dispatch_(test|template)_<16 hex>_<16 hex>, the names of a sweep that drops a database a session
// still uses, with force: such a sweep, run from another checkout against the same server, never
// drops one of these. The store package's single-segment databases and the shared Open templates
// do not match either. Postgres reads it as a regular expression too.
var runName = regexp.MustCompile(`^dispatch_(?:test|template)_run_([0-9a-f]{16})_[0-9a-f]{16}$`)

// runDatabaseName is a name for a private database or a template of this binary's own: prefix,
// run_, this binary's run (claimRun), "_" and 16 random hex (runName).
func runDatabaseName(prefix string) (string, error) {
	if shared.run == "" {
		return "", errors.New("storetest: this binary's run has not been claimed")
	}
	suffix, err := randomSuffix()
	if err != nil {
		return "", err
	}
	return prefix + "run_" + shared.run + "_" + suffix, nil
}

// newPrivateDatabaseName is runDatabaseName for a caller with t.
func newPrivateDatabaseName(t testing.TB, prefix string) string {
	t.Helper()
	name, err := runDatabaseName(prefix)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return name
}

// ownerApplicationName is the application_name of the owner connection (claimRun) of the test
// binary whose pid is pid.
func ownerApplicationName(pid int) string {
	return "storetest owner " + strconv.Itoa(pid)
}

func sweepApplicationName(pid int) string {
	return "storetest sweep " + strconv.Itoa(pid)
}

// runKey is the key of run's lock (claimRun): its 16 hex read as the 8 bytes of one int64, every
// bit kept.
func runKey(run string) int64 {
	var key [8]byte
	_, _ = hex.Decode(key[:], []byte(run))
	return int64(binary.BigEndian.Uint64(key[:]))
}

// claimRun opens this binary's owner connection to server's postgres database, its connect bounded
// by end as connectPostgres bounds one, and takes on it the session advisory lock of a new run
// (takeRunLock), before any private database of the run exists (openAdmin). The binary holds the
// connection, and with it the lock, for as long as it runs: a sweep drops a run's databases only
// while it holds the run's lock itself (sweepOrphans), and the server lets the lock go only once the
// session ends, which a killed binary's does with its socket. An advisory lock is a lock of one
// database, so the owner and every sweep take it in the postgres database, whatever database the
// URL names. The session sets its own idle_session_timeout and
// idle_in_transaction_session_timeout to 0 as it opens, over whatever the server, the login or the
// database sets, so no idle timeout ends it however long the binary leaves it idle. A server that
// restarts, or a network that drops the session, ends it all the same, with every other session of
// the binary, whose run then fails whatever a sweep does.
func claimRun(server url.URL, end time.Time, bounded bool) (*pgx.Conn, string, error) {
	config, err := postgresConfig(server, ownerApplicationName(os.Getpid()), "owner", end, bounded)
	if err != nil {
		return nil, "", err
	}
	config.RuntimeParams["idle_session_timeout"] = "0"
	config.RuntimeParams["idle_in_transaction_session_timeout"] = "0"
	owner, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		return nil, "", fmt.Errorf("open the owner connection: %w", err)
	}
	run, err := takeRunLock(owner)
	if err != nil {
		closeWithin(owner)
		return nil, "", err
	}
	return owner, run, nil
}

// takeRunLock draws up to three random runs and takes, on owner, the lock of the first whose lock
// no session holds.
func takeRunLock(owner *pgx.Conn) (string, error) {
	for range 3 {
		run, err := randomSuffix()
		if err != nil {
			return "", err
		}
		var took bool
		if err := owner.QueryRow(context.Background(), "select pg_try_advisory_lock($1)", runKey(run)).Scan(&took); err != nil {
			return "", fmt.Errorf("take the lock of run %s: %w", run, err)
		}
		if took {
			return run, nil
		}
	}
	return "", errors.New("take the lock of a run: the locks of three random runs were all held")
}

// startSweep starts a sweep of the databases that ended runs left (sweepOrphans) on a connection
// of its own to server's postgres database whose connect end is the opener's, so a drop that waits
// holds no admin connection and no test. Nothing waits for it: Run says whether it had ended once
// the drops' wait is over (shared.sweeping), and a database it did not reach is the next sweep's.
// It writes what it does to stderr as it does it, as the template sweep does
// (templateConn.sweepEach), and none of it changes the tests' exit code: the databases it drops
// are other binaries', and a sweep that ends before the tests return or after says the same.
func startSweep(server url.URL, ownRun string, end time.Time, bounded bool) {
	shared.sweeping.Add(1)
	go func() {
		defer shared.sweeping.Add(-1)
		conn, err := connectPostgres(server, sweepApplicationName(os.Getpid()), "sweep", end, bounded)
		if err != nil {
			fmt.Fprintf(os.Stderr, "storetest: could not sweep the databases that ended runs left: %v\n", err)
			return
		}
		defer closeWithin(conn)
		sweepOrphans(context.Background(), conn, ownRun, os.Stderr)
	}()
}

// sweepCounts are what a sweep did: the databases it dropped, those it kept, which a session still
// used, and those whose drop failed.
type sweepCounts struct{ dropped, kept, failed int }

// sweepOrphans drops, one at a time on conn, each database that runName matches, that conn's login
// owns and whose run is not ownRun, where conn takes the run's lock without waiting: no session
// holds it, so the owner connection of the run's binary has ended (claimRun), killed or past its
// teardown's bound (Run). It holds the lock through each drop of the run (sweepRun), so no other
// sweep decides on the run beside it, then lets it go. A run whose lock a session holds is kept,
// without a word. It writes to w each database it drops and each it keeps, without credentials,
// and last how many of each.
func sweepOrphans(ctx context.Context, conn *pgx.Conn, ownRun string, w io.Writer) {
	var counts sweepCounts
	defer func() {
		fmt.Fprintf(w, "storetest: the sweep of the databases that ended runs left ended (run %s, pid %d): %d dropped, %d kept, %d failed\n", ownRun, os.Getpid(), counts.dropped, counts.kept, counts.failed)
	}()
	rows, err := conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and datname ~ $1
		order by datname`, runName.String())
	var names []string
	if err == nil {
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		fmt.Fprintf(w, "storetest: could not list the databases to sweep: %v\n", err)
		counts.failed++
		return
	}
	var runs []string
	byRun := map[string][]string{}
	for _, name := range names {
		match := runName.FindStringSubmatch(name)
		if match == nil || match[1] == ownRun {
			continue
		}
		run := match[1]
		if byRun[run] == nil {
			runs = append(runs, run)
		}
		byRun[run] = append(byRun[run], name)
	}
	for _, run := range runs {
		var took bool
		if err := conn.QueryRow(ctx, "select pg_try_advisory_lock($1)", runKey(run)).Scan(&took); err != nil {
			fmt.Fprintf(w, "storetest: could not take the lock of run %s, so this sweep ends here: %v\n", run, err)
			counts.failed++
			return
		}
		if !took {
			continue
		}
		sweepRun(ctx, conn, ownRun, run, byRun[run], w, &counts)
		if _, err := conn.Exec(ctx, "select pg_advisory_unlock($1)", runKey(run)); err != nil {
			fmt.Fprintf(w, "storetest: could not let go of the lock of run %s, so this sweep ends here: %v\n", run, err)
			counts.failed++
			return
		}
	}
}

// sweepRun drops names, the databases of run, one at a time on conn, while the sweep holds run's
// lock, which no owner session held (sweepOrphans). Each drop is plain: a database a session still
// uses stays, named, for a later sweep, and so does one whose drop failed. A database already gone,
// whose drop the server finished after its binary ended, is passed over: this sweep dropped
// nothing.
func sweepRun(ctx context.Context, conn *pgx.Conn, ownRun, run string, names []string, w io.Writer, counts *sweepCounts) {
	for _, name := range names {
		_, err := conn.Exec(ctx, "drop database "+pgx.Identifier{name}.Sanitize())
		var pgError *pgconn.PgError
		switch {
		case err == nil:
			fmt.Fprintf(w, "storetest: swept %s, of run %s, whose lock no session holds any longer (this binary's run is %s, pid %d)\n", name, run, ownRun, os.Getpid())
			counts.dropped++
		case errors.As(err, &pgError) && pgError.Code == pgerrcode.InvalidCatalogName:
		case errors.As(err, &pgError) && pgError.Code == pgerrcode.ObjectInUse:
			fmt.Fprintf(w, "storetest: kept %s, of run %s, whose lock no session holds, since a session still uses it (%s): a later sweep drops it\n", name, run, pgError.Message)
			counts.kept++
		default:
			fmt.Fprintf(w, "storetest: could not sweep %s, of run %s: %v\n", name, run, err)
			counts.failed++
		}
	}
}
