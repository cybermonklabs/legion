package storetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testservicetiming"
)

// PgmemEnv, where set, names a pgmem binary (github.com/shibukawa/pgmem's cmd/pgmem, built with
// pg_textsearch linked in) that every database this package hands out comes from, in place of the
// server DISPATCH_TEST_DATABASE_URL names, which no path of the package then reaches. Run starts
// it, migrates its template server's database as Open's template is migrated (openSet.migrate)
// and snapshots it (makePgmemOpen). Each other template, OpenFrom's, a Filled's or a Built's, is a
// fork of the snapshot it copies (Open's, another template's, or an empty server's where the real
// path copies template1), brought to its state by the same migrate, Fill or Build and snapshotted
// once per key (makePgmemTemplate). Open, OpenFrom, OpenFilled and OpenBuilt each fork the
// snapshot of their key, a PostgreSQL cluster of its own on a copy of the template's data, closed
// after the test ends (openPgmemFork). Empty and CopyOf make their database on the cluster of the
// test's first fork, as the real path makes them on the server the test's other databases are on
// (emptyOnPgmem, copyOnPgmem).
const PgmemEnv = "DISPATCH_TEST_PGMEM"

// PgmemLogEnv, where set, names a file that pgmem's server log is written to.
const PgmemLogEnv = "DISPATCH_TEST_PGMEM_LOG"

// pgmemParams are the server settings of the template and of each fork: pg_textsearch preloaded and
// its segment compression off, as on every server Dispatch runs on (the pgvector-textsearch image,
// legion-remote-test's Postgres service), and shared_buffers at PostgreSQL's default, 128MB, where
// pgmem's own default is 32MB, so a plan's buffer reads are those of the same cache size. A server
// pgmem starts later (start) takes them too.
const pgmemParams = "shared_preload_libraries=pg_textsearch,pg_textsearch.compress_segments=off,shared_buffers=128MB,log_checkpoints=off"

// pgmemDatabase is the database of each server pgmem starts, and so of each snapshot and fork.
const pgmemDatabase = "dispatch"

// pgmemTemplateServer is the id of the server pgmem starts with, whose database Open's snapshot is
// made of.
const pgmemTemplateServer = "template"

// pgmem is the binary's one pgmem process, started by the first that asks (startedPgmem), and the
// snapshot of an empty server (pgmemBareSnapshot). The snapshot of each template is in the entry of
// its key (templates), as the real path keeps the template's database there.
var pgmem struct {
	once   sync.Once
	server *pgmemServer
	err    error

	bareOnce sync.Once
	bare     string
	bareErr  error
}

// pgmemHomes is each running test's first fork, on whose cluster Empty and CopyOf make their
// databases (pgmemHome).
var pgmemHomes = struct {
	sync.Mutex
	byTest map[testing.TB]pgmemEndpoint
}{byTest: map[testing.TB]pgmemEndpoint{}}

func pgmemBinary() string { return os.Getenv(PgmemEnv) }

func startedPgmem() (*pgmemServer, error) {
	pgmem.once.Do(func() { pgmem.server, pgmem.err = startPgmem(pgmemBinary()) })
	return pgmem.server, pgmem.err
}

// runOnPgmem is runPackage where PgmemEnv is set: before run it makes Open's snapshot and the
// templates from, filled and built name, as makeEagerly makes them on the server, unless the
// command line names -test.list; then it runs run and shuts pgmem down. The real path's drops,
// clone summary and listing of the server's templates have nothing on pgmem to act on: every
// fork closes as its test ends, and each snapshot ends with the process.
func runOnPgmem(run func() int, from []From, filled []Filled, built []Built) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	if list := flag.Lookup("test.list"); list == nil || list.Value.String() == "" {
		makeEagerly("", from, filled, built)
	}
	code := run()
	if pgmem.server != nil {
		if err := pgmem.server.shutdown(); err != nil {
			fmt.Fprintf(os.Stderr, "storetest: shut pgmem down: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// makePgmemOpen is resolveOpen where PgmemEnv is set: it starts pgmem, turns JIT off on its
// template server's database, migrates it as a build of Open's template is migrated
// (openSet.migrate), snapshots it and closes the template server, and writes one line to stderr:
// `storetest: pgmem's snapshot <id> of Open's template made in <d>` or `storetest: pgmem's
// snapshot of Open's template could not be made after <d>: <error>`. The real path's build lock,
// hold and sweep are for a template other processes share; pgmem's belongs to this process alone.
func makePgmemOpen(end time.Time, bounded bool) (string, error) {
	began := time.Now()
	snapshot, err := snapshotOfOpen(end, bounded)
	elapsed := time.Since(began)
	if err != nil {
		fmt.Fprintf(os.Stderr, "storetest: pgmem's snapshot of Open's template could not be made after %s: %v\n", elapsed.Round(time.Millisecond), err)
		return "", err
	}
	fmt.Fprintf(os.Stderr, "storetest: pgmem's snapshot %s of Open's template made in %s\n", snapshot, elapsed.Round(time.Millisecond))
	return snapshot, testservicetiming.Template(elapsed, testdb.Endpoint(pgmem.server.dsn))
}

func snapshotOfOpen(end time.Time, bounded bool) (string, error) {
	server, err := startedPgmem()
	if err != nil {
		return "", err
	}
	connect, err := testdb.WithConnectEnd(server.dsn, end, bounded)
	if err != nil {
		return "", err
	}
	if err := execOnce(connect, testdb.WithoutJIT(pgmemDatabase)); err != nil {
		return "", fmt.Errorf("turn JIT off on pgmem's template database: %w", err)
	}
	if err := openSet.migrate(connect); err != nil {
		return "", fmt.Errorf("migrate pgmem's template database: %w", err)
	}
	snapshot, err := server.snapshotOf(pgmemTemplateServer, pgmemMaxForks())
	if err != nil {
		return "", err
	}
	return snapshot, server.closeServer(pgmemTemplateServer)
}

// pgmemBareSnapshot answers the snapshot of a server pgmem starts and nothing writes, made once:
// what OpenFrom's templates, a Built whose From is Template1, and the cluster of an Empty whose
// test holds no fork copy, where the real path copies template1.
func pgmemBareSnapshot() (string, error) {
	pgmem.bareOnce.Do(func() { pgmem.bare, pgmem.bareErr = snapshotOfBare() })
	return pgmem.bare, pgmem.bareErr
}

func snapshotOfBare() (string, error) {
	server, err := startedPgmem()
	if err != nil {
		return "", err
	}
	bare, err := server.start(pgmemDatabase)
	if err != nil {
		return "", fmt.Errorf("start an empty server: %w", err)
	}
	snapshot, err := server.snapshotOf(bare.ID, pgmemMaxForks())
	return snapshot, errors.Join(err, server.closeServer(bare.ID))
}

// makePgmemTemplate is makeTemplate where PgmemEnv is set: it answers the snapshot of key, made
// once per key in the binary through the entries makeTemplate shares (templates), where no caller
// has made it yet: a fork of from, the snapshot of the template it copies, or of an empty server
// where from is template1 (pgmemBareSnapshot), whose database runs with JIT off, is brought to
// what the template holds by fill, given the database's name and its connection string, and is
// then snapshotted, and the fork closed. A fork copies the snapshot's cluster, its database's
// settings with it, so each fork of the result keeps JIT off. The real path closes its template to
// connections, since Postgres refuses to copy a database a session is connected to; a fork copies
// the stopped cluster pgmem's snapshot made, and each fork's database must take connections, so
// nothing closes it. pgmem removes nothing a sweep could drop, so again has nothing to answer.
func makePgmemTemplate(key string, end time.Time, bounded bool, from, step string, fill func(name, databaseURL string) error) (string, error) {
	entry := templateEntry(key)
	entry.once.Do(func() {
		// Set first, and cleared only once fill returns, so a fill that ends its test
		// (t.Fatal) leaves a template no later test forks.
		entry.err = fmt.Errorf("the test that made it ended before its %s returned", step)
		began := time.Now()
		server, err := startedPgmem()
		if err != nil {
			entry.err = err
			return
		}
		if from == emptyTemplate {
			if from, err = pgmemBareSnapshot(); err != nil {
				entry.err = fmt.Errorf("make pgmem's snapshot of an empty server: %w", err)
				return
			}
		}
		fork, err := server.fork(from)
		if err != nil {
			entry.err = fmt.Errorf("create template database: fork pgmem's snapshot %s: %w", from, err)
			return
		}
		defer func() {
			if err := server.closeServer(fork.ID); err != nil {
				entry.err = errors.Join(entry.err, fmt.Errorf("close pgmem's fork %s of the template: %w", fork.ID, err))
			}
		}()
		connect, err := testdb.WithConnectEnd(fork.DSN, end, bounded)
		if err != nil {
			entry.err = err
			return
		}
		if err := execOnce(connect, testdb.WithoutJIT(pgmemDatabase)); err != nil {
			entry.err = fmt.Errorf("turn JIT off on the template database: %w", err)
			return
		}
		if err := fill(pgmemDatabase, connect); err != nil {
			entry.err = fmt.Errorf("%s template database: %w", step, err)
			return
		}
		snapshot, err := server.snapshotOf(fork.ID, pgmemMaxForks())
		if err != nil {
			entry.err = fmt.Errorf("snapshot the template database: %w", err)
			return
		}
		entry.name = snapshot
		entry.err = testservicetiming.Template(time.Since(began), testdb.Endpoint(fork.DSN))
	})
	return entry.name, entry.err
}

// noSessionLeftOpenOnPgmem is noSessionLeftOpen for a Filled's template on pgmem, the database
// template names on the fork connect names: it reads the sessions on a connection to that fork's
// postgres database, as noSessionLeftOpen reads them on the admin pool's, before the snapshot
// copies the template.
func noSessionLeftOpenOnPgmem(key, template, connect string, closed []int32) error {
	server, err := url.Parse(connect)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		return errors.New("the URL of pgmem's template fork does not parse")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL(*server, "postgres"))
	if err != nil {
		return fmt.Errorf("open a pool on the postgres database of the template's fork: %w", err)
	}
	defer pool.Close()
	connection, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("connect to the postgres database of the template's fork: %w", err)
	}
	defer connection.Release()
	return noSessionLeftOpenOn(connection, key, template, closed)
}

// openPgmemFork is openTemplate where PgmemEnv is set: maker answers the snapshot of key under t's
// connect end, and t gets a store on a fork of it, whose pool closes after t ends, and then the
// fork (forkFor).
func openPgmemFork(t testing.TB, key string, maker func(end time.Time, bounded bool) (string, error)) *store.Store {
	t.Helper()
	requireMain(t)
	end, bounded := testdb.ConnectEnd(t)
	snapshot, err := maker(end, bounded)
	if err != nil {
		t.Fatalf("prepare template database %q: %v", key, err)
	}
	fork := forkFor(t, snapshot)
	database, err := store.Open(context.Background(), testdb.WithConnectDeadline(t, fork.DSN))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	closeThroughTheSharedWait(t, "the test's database pool", database.Pool)
	return withTestDeadline(t, database)
}

// forkFor forks snapshot for t, closes the fork after t ends, and makes it t's home (pgmemHomes)
// where t has none yet. It logs `storetest: pgmem fork <id> of <snapshot> in <d>` through t.
func forkFor(t testing.TB, snapshot string) pgmemEndpoint {
	t.Helper()
	server, err := startedPgmem()
	if err != nil {
		t.Fatalf("start pgmem: %v", err)
	}
	began := time.Now()
	fork, err := server.fork(snapshot)
	if err != nil {
		t.Fatalf("fork pgmem's snapshot %s: %v", snapshot, err)
	}
	// Registered before the pool's close and every later cleanup of t, so it runs after them.
	testcleanup.Add(t, func() {
		pgmemHomes.Lock()
		if pgmemHomes.byTest[t] == fork {
			delete(pgmemHomes.byTest, t)
		}
		pgmemHomes.Unlock()
		if err := server.closeServer(fork.ID); err != nil {
			t.Errorf("close pgmem's fork %s: %v", fork.ID, err)
		}
	})
	pgmemHomes.Lock()
	if _, ok := pgmemHomes.byTest[t]; !ok {
		pgmemHomes.byTest[t] = fork
	}
	pgmemHomes.Unlock()
	t.Logf("storetest: pgmem fork %s of %s in %s", fork.ID, snapshot, time.Since(began).Round(time.Millisecond))
	return fork
}

// pgmemHome is t's home, its first fork, or, where t holds none, a fork of an empty server, which
// becomes its home. The real path makes every database of a test on the one server, so a test can
// check what a session in another database of the same instance does to its own: a transaction
// open in Empty's database holds a transaction id of the cluster (holdClusterTransactionID in
// internal/dispatch/api). On a fork of its own that transaction would be on another cluster.
func pgmemHome(t testing.TB) pgmemEndpoint {
	t.Helper()
	pgmemHomes.Lock()
	home, ok := pgmemHomes.byTest[t]
	pgmemHomes.Unlock()
	if ok {
		return home
	}
	bare, err := pgmemBareSnapshot()
	if err != nil {
		t.Fatalf("make pgmem's snapshot of an empty server: %v", err)
	}
	return forkFor(t, bare)
}

// emptyOnPgmem is Empty where PgmemEnv is set: a new database copied from template1 on t's home
// cluster (pgmemHome), with JIT off, which goes when that fork closes after t ends.
func emptyOnPgmem(t testing.TB) string {
	t.Helper()
	requireMain(t)
	server, err := url.Parse(pgmemHome(t).DSN)
	if err != nil {
		t.Fatal("the URL of pgmem's fork does not parse")
	}
	return createOnPgmem(t, *server, emptyTemplate)
}

// copyOnPgmem is CopyOf where PgmemEnv is set: a file copy of source made on the cluster source is
// on, as the real path makes it on the one server, with JIT off, which goes when that fork closes.
func copyOnPgmem(t testing.TB, source string) string {
	t.Helper()
	requireMain(t)
	parsed, err := url.Parse(source)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatalf("storetest.CopyOf: the source's URL does not parse")
	}
	return createOnPgmem(t, *parsed, strings.TrimPrefix(parsed.Path, "/"))
}

// createOnPgmem makes a new database on server, a pgmem fork, as a file copy of template, turns JIT
// off on it, and answers its connection string, as createTestDatabase does on the real server's
// admin pool.
func createOnPgmem(t testing.TB, server url.URL, template string) string {
	t.Helper()
	name := randomName(t, "dispatch_test_")
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("connect to the postgres database of pgmem's fork on %s: %v", server.Host, err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, cloneStatement(name, template)); err != nil {
		if template == emptyTemplate {
			t.Fatalf("create empty database: %v", err)
		}
		t.Fatalf("clone isolated database from template %s: %v", template, err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", name, err)
	}
	return testdb.WithConnectDeadline(t, databaseURL(server, name))
}

// execOnce runs statement on a connection of its own to the database databaseURL names.
func execOnce(databaseURL, statement string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, statement)
	return err
}

// pgmemMaxForks is how many forks of one snapshot can be alive at once; pgmem's fork waits for a
// free slot beyond it. A test can hold more than one fork of a snapshot, and its subtests their
// own beside it, and a template's making forks the snapshot it copies while the tests that wait
// for it hold theirs, so the bound is four times the tests that run at once (runtimeParallel)
// rather than one fork each.
func pgmemMaxForks() int { return 4 * runtimeParallel() }

// runtimeParallel is the test binary's -parallel, the most tests that run at once.
func runtimeParallel() int {
	if f := flag.Lookup("test.parallel"); f != nil {
		if n, err := strconv.Atoi(f.Value.String()); err == nil && n > 0 {
			return n
		}
	}
	return DefaultParallel
}

// pgmemServer is one pgmem process and the JSON-lines control protocol on its stdin and stdout
// (pgmem's docs/subprocess.md): requests carry an id, and answers, which can come in any order,
// are matched to them by it.
type pgmemServer struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	dsn   string

	mu      sync.Mutex
	next    int
	waiting map[int]chan pgmemAnswer
	ended   error
	done    chan struct{}
}

type pgmemEndpoint struct {
	ID  string `json:"id"`
	DSN string `json:"dsn"`
}

type pgmemAnswer struct {
	ID       *int           `json:"id"`
	OK       bool           `json:"ok"`
	Snapshot string         `json:"snapshot"`
	Server   *pgmemEndpoint `json:"server"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Event   string `json:"event"`
	Message string `json:"message"`
	DSN     string `json:"dsn"`
}

func startPgmem(binary string) (*pgmemServer, error) {
	args := []string{"-database", pgmemDatabase, "-params", pgmemParams}
	cmd := exec.Command(binary, args...)
	if path := os.Getenv(PgmemLogEnv); path != "" {
		log, err := os.Create(path)
		if err != nil {
			return nil, fmt.Errorf("create pgmem's log: %w", err)
		}
		cmd.Args = append(cmd.Args, "-log")
		cmd.Stderr = log
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start pgmem: %w", err)
	}
	s := &pgmemServer{cmd: cmd, stdin: stdin, waiting: map[int]chan pgmemAnswer{}, done: make(chan struct{})}
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 64<<10), 16<<20)
	if !lines.Scan() {
		_ = cmd.Wait()
		return nil, fmt.Errorf("pgmem exited before its ready line: %v (%v)", lines.Err(), cmd.ProcessState)
	}
	var ready pgmemAnswer
	if err := json.Unmarshal(lines.Bytes(), &ready); err != nil || ready.Event != "ready" || ready.DSN == "" {
		return nil, fmt.Errorf("pgmem's first line is not its ready line: %q", lines.Text())
	}
	s.dsn = ready.DSN
	go s.read(lines)
	return s, nil
}

// read hands each answer to the request that waits for it, until pgmem's stdout ends.
func (s *pgmemServer) read(lines *bufio.Scanner) {
	var ended error
	for lines.Scan() {
		var answer pgmemAnswer
		if err := json.Unmarshal(lines.Bytes(), &answer); err != nil {
			ended = fmt.Errorf("pgmem wrote a line that is not JSON: %q", lines.Text())
			break
		}
		if answer.ID == nil {
			if answer.Event == "fatal" {
				ended = fmt.Errorf("pgmem: %s", answer.Message)
				break
			}
			continue
		}
		s.mu.Lock()
		waiter := s.waiting[*answer.ID]
		delete(s.waiting, *answer.ID)
		s.mu.Unlock()
		if waiter != nil {
			waiter <- answer
		}
	}
	if ended == nil {
		ended = errors.Join(errors.New("pgmem's stdout ended"), lines.Err())
	}
	s.mu.Lock()
	s.ended = ended
	for id, waiter := range s.waiting {
		close(waiter)
		delete(s.waiting, id)
	}
	s.mu.Unlock()
	close(s.done)
}

// call sends request with an id of its own and waits for its answer.
func (s *pgmemServer) call(request map[string]any) (pgmemAnswer, error) {
	s.mu.Lock()
	if s.ended != nil {
		s.mu.Unlock()
		return pgmemAnswer{}, s.ended
	}
	s.next++
	id := s.next
	waiter := make(chan pgmemAnswer, 1)
	s.waiting[id] = waiter
	request["id"] = id
	line, err := json.Marshal(request)
	if err == nil {
		_, err = s.stdin.Write(append(line, '\n'))
	}
	s.mu.Unlock()
	if err != nil {
		return pgmemAnswer{}, fmt.Errorf("send %v to pgmem: %w", request["op"], err)
	}
	answer, ok := <-waiter
	if !ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		return pgmemAnswer{}, s.ended
	}
	if !answer.OK {
		if answer.Error != nil {
			return answer, fmt.Errorf("pgmem %v: %s: %s", request["op"], answer.Error.Code, answer.Error.Message)
		}
		return answer, fmt.Errorf("pgmem %v failed", request["op"])
	}
	return answer, nil
}

func (s *pgmemServer) snapshotOf(server string, maxForks int) (string, error) {
	answer, err := s.call(map[string]any{"op": "snapshot", "server": server, "max_forks": maxForks, "timeout_ms": 60000})
	return answer.Snapshot, err
}

func (s *pgmemServer) fork(snapshot string) (pgmemEndpoint, error) {
	return endpointOf(s.call(map[string]any{"op": "fork", "snapshot": snapshot, "timeout_ms": 300000}))
}

// start has pgmem start another server, with no data but the database it names, on the settings
// the process was started with (pgmemParams).
func (s *pgmemServer) start(database string) (pgmemEndpoint, error) {
	return endpointOf(s.call(map[string]any{"op": "start", "database": database}))
}

func endpointOf(answer pgmemAnswer, err error) (pgmemEndpoint, error) {
	if err != nil {
		return pgmemEndpoint{}, err
	}
	if answer.Server == nil || answer.Server.DSN == "" {
		return pgmemEndpoint{}, errors.New("pgmem's answer names no server")
	}
	return *answer.Server, nil
}

func (s *pgmemServer) closeServer(id string) error {
	_, err := s.call(map[string]any{"op": "close", "server": id})
	return err
}

// shutdown has pgmem close every server and exit, and waits for the process.
func (s *pgmemServer) shutdown() error {
	_, err := s.call(map[string]any{"op": "shutdown"})
	_ = s.stdin.Close()
	waited := make(chan error, 1)
	go func() { waited <- s.cmd.Wait() }()
	select {
	case werr := <-waited:
		return errors.Join(err, werr)
	case <-time.After(30 * time.Second):
		_ = s.cmd.Process.Kill()
		return errors.Join(err, errors.New("pgmem did not exit within 30 s of its shutdown; killed"))
	}
}
