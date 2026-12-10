package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PGToolsEnv names the command prefix Restore runs pg_dump and pg_restore through, split on
// spaces: `docker exec -i -e PGPASSWORD <container>` runs them inside a container, which works
// only where the server answers at the URL's host and port inside that container (Restore says
// where). Where it is unset, the tools are the ones PATH finds.
const PGToolsEnv = "DISPATCH_TEST_PG_TOOLS"

// Restore dumps the database db is open on and restores the dump into a new database, as an
// operator's backup and restore would, and returns a store on the restored database, closed and
// dropped after t ends as Open's clones are (closeThroughTheSharedWait, dropDatabase). A test of a
// rule that deletes or rewrites rows calls it to show that what the rule keeps reads the same on
// a restored database. The caller holds db still while Restore runs: Restore compares the restored
// rows with the source's after the dump.
//
// The dump is `pg_dump --format=custom --no-owner --no-privileges`. The new database is a file
// copy of template1 (strategy file_copy, docs/testing.md, "A database a Go test creates") with JIT
// off (testdb.WithoutJIT), and the dump goes into it through `pg_restore --exit-on-error
// --no-owner --no-privileges --no-comments`: --exit-on-error makes any statement the restore
// refuses fail the test rather than leave a part of the database out. --no-comments is there
// because a template1 may hold an extension another login owns, as the Legion pod's holds vector,
// owned by legion: its database's dump then carries `COMMENT ON EXTENSION vector`, which the test
// login, no superuser, may not run, while the dump's `CREATE EXTENSION IF NOT EXISTS vector` does
// nothing there. Restore then counts the rows of every table of the source, in every schema but
// the system's (pg_catalog, information_schema, pg_toast), and of the same table in the restored
// database, and fails t naming each table whose counts differ or that the restored database lacks.
//
// The tools run through PGToolsEnv's prefix, or from PATH where it is unset, and the dump goes
// from pg_dump's standard output into pg_restore's standard input, never through a file, so a
// prefix may run them in a container whose files the test cannot reach. The tools dial the host
// and port of DatabaseURLEnv's URL from wherever the prefix runs them, so a prefix into a
// container works only where the server answers at that address inside it. docs/testing.md, "A
// database a Go test creates", says which prefix CI's jobs set and why it does not reach the
// dispatch-pg development database.
//
// Before anything is dumped, Restore reads the server's server_version_num and each tool's
// `--version`, through the same prefix, and fails t, never skips it, when a tool does not run or
// its major is not the server's, naming the tool's version and the server's: a pg_dump of another
// major dumps another server's way or refuses the server, and a restore that a skip left out
// would read as a pass. The tools are given the URL without its password, since a process's
// arguments show to every user of its machine; the password pgx connected db with reaches them in
// PGPASSWORD, in the child's environment, which docker exec passes on only for the names its -e
// gives.
func Restore(t testing.TB, db *store.Store) *store.Store {
	t.Helper()
	return restoreThrough(t, db, strings.Fields(os.Getenv(PGToolsEnv)))
}

// restoreThrough is Restore with the tools run through the prefix tools ([] for PATH's), which a
// test names itself rather than setting PGToolsEnv, an environment every test of the process
// shares.
func restoreThrough(t testing.TB, db *store.Store, tools []string) *store.Store {
	t.Helper()
	ready(t)
	ctx, cancel := toolsContext(t)
	defer cancel()
	var serverVersion int
	if err := db.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil {
		t.Fatalf("storetest.Restore: read the server's server_version_num: %v", err)
	}
	for _, tool := range []string{"pg_dump", "pg_restore"} {
		if err := requireServerMajor(ctx, tools, tool, serverVersion); err != nil {
			t.Fatalf("storetest.Restore: %v", err)
		}
	}
	connection := db.Pool.Config().ConnConfig
	source := connection.Database
	name := randomName(t, "dispatch_test_")
	if err := adminExec(t, cloneStatement(name, "template1"), nil); err != nil {
		t.Fatalf("storetest.Restore: create the database %s to restore %s into: %v", name, source, err)
	}
	testcleanup.Add(t, func() { dropDatabase(name) })
	if err := adminExec(t, testdb.WithoutJIT(name), nil); err != nil {
		t.Fatalf("storetest.Restore: turn JIT off on %s: %v", name, err)
	}
	if err := dumpAndRestore(ctx, tools, toolsEnv(connection.Password), toolsURL(t, source), toolsURL(t, name)); err != nil {
		t.Fatalf("storetest.Restore: dump %s %s and restore it into %s: %v", source, toolsPlace(tools), name, err)
	}
	restored, err := store.Open(context.Background(), testdb.WithConnectDeadline(t, databaseURL(shared.server, name)))
	if err != nil {
		t.Fatalf("storetest.Restore: open the restored database %s: %v", name, err)
	}
	closeThroughTheSharedWait(t, "the restored database's pool", restored.Pool)
	before, err := rowCounts(ctx, db.Pool)
	if err != nil {
		t.Fatalf("storetest.Restore: count the rows of %s: %v", source, err)
	}
	after, err := rowCounts(ctx, restored.Pool)
	if err != nil {
		t.Fatalf("storetest.Restore: count the rows of the restored database %s: %v", name, err)
	}
	if differ := differingCounts(before, after); len(differ) > 0 {
		t.Fatalf("storetest.Restore: %d tables of %s hold other rows restored into %s:\n\t%s", len(differ), source, name, strings.Join(differ, "\n\t"))
	}
	return restored
}

// toolsWaitDelay is how long a tool's Wait waits, once the tool has exited or its context has
// ended, for the copy of its standard error, which a process the tool started (docker's) can
// hold open.
const toolsWaitDelay = 5 * time.Second

// toolsContext bounds every statement and tool Restore runs by the moment the binary's waits give
// up (testwait.GiveUpAt), so a tool that never answers fails t with testwait's margin left for the
// failure and the cleanups. It registers no cleanup: Restore cancels it before it returns.
func toolsContext(t testing.TB) (context.Context, context.CancelFunc) {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return context.WithDeadline(context.Background(), end)
	}
	return context.WithCancel(context.Background())
}

// toolCommand is tool run with args through the prefix tools, with env as its environment.
func toolCommand(ctx context.Context, tools, env []string, tool string, args ...string) *exec.Cmd {
	argv := append(append(slices.Clone(tools), tool), args...)
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Env = env
	command.WaitDelay = toolsWaitDelay
	return command
}

// toolsPlace says where the tools ran, for a failure: through the prefix, or from PATH.
func toolsPlace(tools []string) string {
	if len(tools) == 0 {
		return "with the tools on PATH (" + PGToolsEnv + " is unset)"
	}
	return fmt.Sprintf("through %s=%q", PGToolsEnv, strings.Join(tools, " "))
}

// toolVersion reads the version a PostgreSQL tool's --version prints, `pg_dump (PostgreSQL) 18.7`
// and whatever the packager adds after it.
var toolVersion = regexp.MustCompile(`\(PostgreSQL\) ([0-9]+)(\.[0-9]+)*`)

// requireServerMajor runs tool --version through tools and answers why it may not dump or restore
// the server whose server_version_num is serverVersion: it did not run, or its major is another
// (toolAgrees). nil where it runs and its major is the server's.
func requireServerMajor(ctx context.Context, tools []string, tool string, serverVersion int) error {
	var stdout, stderr bytes.Buffer
	command := toolCommand(ctx, tools, os.Environ(), tool, "--version")
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s --version %s did not run (%v; its standard error: %q), and the server runs PostgreSQL %s, so this test needs %s of major %d there",
			tool, toolsPlace(tools), err, strings.TrimSpace(stderr.String()), serverVersionName(serverVersion), tool, serverVersion/10000)
	}
	return toolAgrees(tool, toolsPlace(tools), strings.TrimSpace(stdout.String()), serverVersion)
}

// toolAgrees answers why tool, whose --version printed reported where place says it ran, cannot
// serve the server whose server_version_num is serverVersion, naming both versions: its version
// does not read, or its major is not the server's. Every server this package runs on is 15 or
// later (its databases are made with strategy file_copy), so a major is the version's first
// number, and the server's is server_version_num's ten-thousands.
func toolAgrees(tool, place, reported string, serverVersion int) error {
	match := toolVersion.FindStringSubmatch(reported)
	if match == nil {
		return fmt.Errorf("%s --version %s printed %q, which names no PostgreSQL version, and the server runs PostgreSQL %s",
			tool, place, reported, serverVersionName(serverVersion))
	}
	if major, err := strconv.Atoi(match[1]); err != nil || major != serverVersion/10000 {
		return fmt.Errorf("%s --version %s printed %q, major %s, and the server runs PostgreSQL %s, major %d: the tool's major must be the server's",
			tool, place, reported, match[1], serverVersionName(serverVersion), serverVersion/10000)
	}
	return nil
}

// serverVersionName is the version server_version_num names, with the number itself:
// `18.7 (server_version_num 180007)`.
func serverVersionName(serverVersion int) string {
	return fmt.Sprintf("%d.%d (server_version_num %d)", serverVersion/10000, serverVersion%10000, serverVersion)
}

// toolsURL is the URL the tools dial for database: DatabaseURLEnv's server naming database, with
// the connect bound of t's connects (testdb.WithConnectDeadline), and with no password, in its
// user part or as a password pair of its query (toolsEnv gives it).
func toolsURL(t testing.TB, database string) string {
	server := shared.server
	if server.User != nil {
		server.User = url.User(server.User.Username())
	}
	kept := []string{}
	for _, pair := range strings.Split(server.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if name, err := url.QueryUnescape(key); pair == "" || (err == nil && name == "password") {
			continue
		}
		kept = append(kept, pair)
	}
	server.RawQuery = strings.Join(kept, "&")
	return testdb.WithConnectDeadline(t, databaseURL(server, database))
}

// toolsEnv is the tools' environment: the test process's, with PGPASSWORD set to password where
// there is one, the password pgx connected with from the URL, its query or the environment.
func toolsEnv(password string) []string {
	env := os.Environ()
	if password != "" {
		// exec.Cmd keeps the last of two values of one name.
		env = append(env, "PGPASSWORD="+password)
	}
	return env
}

// dumpAndRestore dumps the database the URL from names into the one into names, pg_dump's
// standard output piped into pg_restore's standard input, and answers what failed, with each
// tool's standard error. A restore that stops early ends the dump on a broken pipe, and a dump
// that stops early ends the restore on a short archive, so both are reported, the restore first.
// A failed close of this process's copy of an end of the pipe is reported after the tools'
// outcomes, once every tool that started has been waited for.
func dumpAndRestore(ctx context.Context, tools, env []string, from, into string) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open the pipe from pg_dump to pg_restore: %w", err)
	}
	// closeEnd closes this process's copy of one end of the pipe and names that end in its failure.
	closeEnd := func(end *os.File, name string) error {
		if err := end.Close(); err != nil {
			return fmt.Errorf("close this process's %s end of the pipe from pg_dump to pg_restore: %w", name, err)
		}
		return nil
	}
	var dumpErr, restoreErr bytes.Buffer
	dump := toolCommand(ctx, tools, env, "pg_dump", "--format=custom", "--no-owner", "--no-privileges", from)
	dump.Stdout, dump.Stderr = writer, &dumpErr
	restore := toolCommand(ctx, tools, env, "pg_restore", "--exit-on-error", "--no-owner", "--no-privileges", "--no-comments", "--dbname="+into)
	restore.Stdin, restore.Stderr = reader, &restoreErr
	started := restore.Start()
	// Each started child holds its own end of the pipe, so this process closes its copies and the
	// restore reads the dump's end once pg_dump exits. A close that fails is kept and reported with
	// the tools' outcomes rather than returned at once, so a started tool is still waited for.
	readerClosed := closeEnd(reader, "read")
	if started != nil {
		return errors.Join(fmt.Errorf("start pg_restore: %w", started), readerClosed, closeEnd(writer, "write"))
	}
	dumped := dump.Start()
	writerClosed := closeEnd(writer, "write")
	if dumped == nil {
		dumped = dump.Wait()
	}
	restored := restore.Wait()
	var outcomes error
	if restored != nil || dumped != nil {
		outcomes = fmt.Errorf("pg_restore: %v (its standard error: %q); pg_dump: %v (its standard error: %q)",
			restored, strings.TrimSpace(restoreErr.String()), dumped, strings.TrimSpace(dumpErr.String()))
	}
	return errors.Join(outcomes, readerClosed, writerClosed)
}

// rowCountsSQL counts the rows of every table of the database, by its schema-qualified name, in
// one statement: every ordinary and partitioned table of every schema but the system's. The count
// of each runs as a statement of its own, which query_to_xml runs and xpath reads back.
const rowCountsSQL = `
select format('%I.%I', n.nspname, c.relname),
       (xpath('/row/rows/text()', counted.doc))[1]::text::bigint
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
 cross join lateral query_to_xml(format('select count(*) as rows from %I.%I', n.nspname, c.relname), false, true, '') as counted(doc)
 where c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname not like 'pg\_%'`

// rowCounts is the row count of every table of the database pool is on (rowCountsSQL).
func rowCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, rowCountsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var table string
		var count int64
		if err := rows.Scan(&table, &count); err != nil {
			return nil, err
		}
		counts[table] = count
	}
	return counts, rows.Err()
}

// differingCounts names, in order, each table of source whose count restored does not hold.
func differingCounts(source, restored map[string]int64) []string {
	var differ []string
	for table, count := range source {
		got, ok := restored[table]
		switch {
		case !ok:
			differ = append(differ, fmt.Sprintf("%s: %d rows in the source, and no such table restored", table, count))
		case got != count:
			differ = append(differ, fmt.Sprintf("%s: %d rows in the source, %d restored", table, count, got))
		}
	}
	slices.Sort(differ)
	return differ
}
