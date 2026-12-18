package storetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PgmemEnv, where set, names a pgmem binary (github.com/shibukawa/pgmem's cmd/pgmem, built with
// pg_textsearch linked in) that Open's databases come from in place of the server
// DISPATCH_TEST_DATABASE_URL names: Run starts it, migrates its template server's database as
// Open's template is migrated (migrateWithThisTree) and snapshots it, and each Open forks the
// snapshot, a PostgreSQL cluster of its own on a copy of the template's data, closed after its
// test ends. Only Open takes a fork; OpenFrom, OpenFilled, OpenBuilt and Empty still use the
// server.
const PgmemEnv = "DISPATCH_TEST_PGMEM"

// PgmemLogEnv, where set, names a file that pgmem's server log is written to.
const PgmemLogEnv = "DISPATCH_TEST_PGMEM_LOG"

// pgmemParams are the server settings of the template and of each fork: pg_textsearch preloaded and
// its segment compression off, as on every server Dispatch runs on (the pgvector-textsearch image,
// legion-remote-test's Postgres service), and shared_buffers at PostgreSQL's default, 128MB, where
// pgmem's own default is 32MB, so a plan's buffer reads are those of the same cache size.
const pgmemParams = "shared_preload_libraries=pg_textsearch,pg_textsearch.compress_segments=off,shared_buffers=128MB,log_checkpoints=off"

// pgmemDatabase is the template server's database, and so each fork's.
const pgmemDatabase = "dispatch"

var pgmem struct {
	once     sync.Once
	server   *pgmemServer
	snapshot string
	err      error
}

func pgmemBinary() string { return os.Getenv(PgmemEnv) }

// runOnPgmem is runPackage where PgmemEnv is set: it makes the snapshot of Open's template before
// run, writes one line for it to stderr, runs run and then shuts pgmem down.
func runOnPgmem(run func() int) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	if list := flag.Lookup("test.list"); list == nil || list.Value.String() == "" {
		began := time.Now()
		pgmem.once.Do(makePgmemSnapshot)
		if pgmem.err != nil {
			fmt.Fprintf(os.Stderr, "storetest: pgmem's snapshot of Open's template could not be made after %s: %v\n", time.Since(began).Round(time.Millisecond), pgmem.err)
		} else {
			fmt.Fprintf(os.Stderr, "storetest: pgmem's snapshot %s of Open's template made in %s\n", pgmem.snapshot, time.Since(began).Round(time.Millisecond))
		}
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

// makePgmemSnapshot starts pgmem, turns JIT off on its template database, migrates it with this
// tree's runner and builds its search indexes (migrateWithThisTree), and snapshots it.
func makePgmemSnapshot() {
	end, bounded := testwait.MainGiveUpAt()
	server, err := startPgmem(pgmemBinary())
	if err != nil {
		pgmem.err = err
		return
	}
	pgmem.server = server
	connect, err := testdb.WithConnectEnd(server.dsn, end, bounded)
	if err != nil {
		pgmem.err = err
		return
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connect)
	if err != nil {
		pgmem.err = fmt.Errorf("connect to pgmem's template server: %w", err)
		return
	}
	_, err = conn.Exec(ctx, testdb.WithoutJIT(pgmemDatabase))
	conn.Close(ctx)
	if err != nil {
		pgmem.err = fmt.Errorf("turn JIT off on pgmem's template database: %w", err)
		return
	}
	if err := migrateWithThisTree(connect); err != nil {
		pgmem.err = fmt.Errorf("migrate pgmem's template database: %w", err)
		return
	}
	forks := 2 * runtimeParallel()
	pgmem.snapshot, pgmem.err = server.snapshotOf("template", forks)
}

// runtimeParallel is the test binary's -parallel, the most tests that hold a fork at once.
func runtimeParallel() int {
	if f := flag.Lookup("test.parallel"); f != nil {
		if n, err := strconv.Atoi(f.Value.String()); err == nil && n > 0 {
			return n
		}
	}
	return DefaultParallel
}

// openFork is Open where PgmemEnv is set: a store on a fork of pgmem's snapshot of Open's template,
// whose pool closes after t ends, and then the fork.
func openFork(t testing.TB) *store.Store {
	t.Helper()
	if !shared.main {
		t.Fatal("storetest.Open needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }, or storetest.Run around another harness's Main")
	}
	if pgmem.server == nil && pgmem.err == nil {
		t.Fatal("storetest: Run made no pgmem snapshot (go test -list)")
	}
	if pgmem.err != nil {
		t.Fatalf("prepare pgmem's snapshot of Open's template: %v", pgmem.err)
	}
	began := time.Now()
	fork, err := pgmem.server.fork(pgmem.snapshot)
	if err != nil {
		t.Fatalf("fork pgmem's snapshot %s: %v", pgmem.snapshot, err)
	}
	// Registered before the pool's close, so it runs after it (cleanups run last first).
	t.Cleanup(func() {
		if err := pgmem.server.closeServer(fork.ID); err != nil {
			t.Errorf("close pgmem's fork %s: %v", fork.ID, err)
		}
	})
	t.Logf("storetest: pgmem fork %s of %s in %s", fork.ID, pgmem.snapshot, time.Since(began).Round(time.Millisecond))
	database, err := store.Open(context.Background(), testdb.WithConnectDeadline(t, fork.DSN))
	if err != nil {
		t.Fatalf("open the fork's database: %v", err)
	}
	closeThroughTheSharedWait(t, "the test's database pool", database.Pool)
	return withTestDeadline(t, database)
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
	answer, err := s.call(map[string]any{"op": "fork", "snapshot": snapshot, "timeout_ms": 300000})
	if err != nil {
		return pgmemEndpoint{}, err
	}
	if answer.Server == nil || answer.Server.DSN == "" {
		return pgmemEndpoint{}, errors.New("pgmem's fork answer names no server")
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
