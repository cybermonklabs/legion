package storetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// runName matches the name of a private database or a template of a binary's own: its kind, run_,
// its binary's 16-hex run and its own 16 hex (runDatabaseName). The run_ keeps these names out of
// dispatch_(test|template)_<16 hex>_<16 hex>, the names a sweep that reads a Postgres session's
// lock as its binary's life selects: such a sweep, run from another checkout against the same
// server, never drops one of these. The store package's single-segment databases and the shared
// Open templates do not match either. Postgres reads it as a regular expression too.
var runName = regexp.MustCompile(`^dispatch_(?:test|template)_run_([0-9a-f]{16})_[0-9a-f]{16}$`)

// runDatabases is the regular expression, Postgres's, of every name runName matches of run.
func runDatabases(run string) string {
	return `^dispatch_(?:test|template)_run_` + run + `_[0-9a-f]{16}$`
}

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

func sweepApplicationName(pid int) string {
	return "storetest sweep " + strconv.Itoa(pid)
}

// startSweep starts a sweep of the databases that ended runs left (sweepOrphans), of the records
// in runRecords, on a connection of its own to server's postgres database whose connect end is
// the opener's, so a drop that waits holds no admin connection and no test. Nothing waits for it:
// Run says whether it had ended once the drops' wait is over (shared.sweeping), and a database it
// did not reach is the next sweep's. It writes what it does to stderr as it does it, as the
// template sweep does (templateConn.sweepEach), and none of it changes the tests' exit code: the
// databases it drops are other binaries', and a sweep that ends before the tests return or after
// says the same.
func startSweep(server url.URL, ownRun string, end time.Time, bounded bool) {
	dir := runRecords()
	if why := untrustedRecords(dir); why != "" {
		fmt.Fprintf(os.Stderr, "storetest: this binary drops no database of another run, since %s\n", why)
		return
	}
	shared.sweeping.Add(1)
	go func() {
		defer shared.sweeping.Add(-1)
		conn, err := connectPostgres(server, sweepApplicationName(os.Getpid()), "sweep", end, bounded)
		if err != nil {
			fmt.Fprintf(os.Stderr, "storetest: could not sweep the databases that ended runs left: %v\n", err)
			return
		}
		defer closeWithin(conn)
		sweepOrphans(context.Background(), conn, dir, ownRun, os.Stderr)
	}()
}

// sweepCounts are what a sweep did: the databases it dropped, those it kept, whose binary it could
// not tell had ended or which a session still used, and those whose drop failed.
type sweepCounts struct{ dropped, kept, failed int }

// sweepOrphans drops, one at a time on conn, each database that runName matches, that conn's login
// owns and whose run is not ownRun, where the run's record in dir shows that every process that
// held it has ended (takeEndedRun): its binary, and each process that binary started, ended
// without dropping it, killed or past its teardown's bound (Run). It holds that record's lock
// through each drop of the run (sweepRun). A run whose record a process holds is kept. So is a run
// whose record does not show that its processes ended, which it names with why: the run is one it
// cannot tell has ended, and a lost Postgres session tells nothing of a process. It writes to w
// each database it drops and each it keeps, without credentials, and last how many of each.
func sweepOrphans(ctx context.Context, conn *pgx.Conn, dir, ownRun string, w io.Writer) {
	var counts sweepCounts
	defer func() {
		fmt.Fprintf(w, "storetest: the sweep of the databases that ended runs left ended (run %s, pid %d): %d dropped, %d kept, %d failed\n", ownRun, os.Getpid(), counts.dropped, counts.kept, counts.failed)
	}()
	boot, err := bootID()
	if err != nil {
		fmt.Fprintf(w, "storetest: could not sweep the databases that ended runs left: %v\n", err)
		counts.failed++
		return
	}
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
		fd, live, why := takeEndedRun(dir, run, boot)
		if live {
			continue
		}
		if why != "" {
			fmt.Fprintf(w, "storetest: kept %s, of run %s, whose binary this sweep cannot tell has ended: %s\n", strings.Join(byRun[run], ", "), run, why)
			counts.kept += len(byRun[run])
			continue
		}
		releaseEndedRun(dir, run, fd, sweepRun(ctx, conn, ownRun, run, byRun[run], w, &counts))
	}
}

// sweepRun drops names, the databases of run, one at a time on conn, while the sweep holds run's
// record, which shows that its processes ended (sweepOrphans), and answers whether no database of
// run is left on the server, of any login. Each drop is plain: a database a session still uses
// stays, named, for a later sweep, and so does one whose drop failed. A database already gone,
// whose drop the server finished after its binary ended, is passed over: this sweep dropped
// nothing.
func sweepRun(ctx context.Context, conn *pgx.Conn, ownRun, run string, names []string, w io.Writer, counts *sweepCounts) bool {
	clean := true
	for _, name := range names {
		_, err := conn.Exec(ctx, "drop database "+pgx.Identifier{name}.Sanitize())
		var pgError *pgconn.PgError
		switch {
		case err == nil:
			fmt.Fprintf(w, "storetest: swept %s, of run %s, whose record no process holds any longer (this binary's run is %s, pid %d)\n", name, run, ownRun, os.Getpid())
			counts.dropped++
		case errors.As(err, &pgError) && pgError.Code == "3D000":
		case errors.As(err, &pgError) && pgError.Code == "55006":
			fmt.Fprintf(w, "storetest: kept %s, of run %s, whose record no process holds, since a session still uses it (%s): a later sweep drops it\n", name, run, pgError.Message)
			counts.kept++
			clean = false
		default:
			fmt.Fprintf(w, "storetest: could not sweep %s, of run %s: %v\n", name, run, err)
			counts.failed++
			clean = false
		}
	}
	if !clean {
		return false
	}
	var left bool
	if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname ~ $1)", runDatabases(run)).Scan(&left); err != nil {
		fmt.Fprintf(w, "storetest: could not read whether a database of run %s is left, so its record stays: %v\n", run, err)
		counts.failed++
		return false
	}
	return !left
}
