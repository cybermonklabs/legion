package dispatchstack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/testpg/testpgimage"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// The binaries provider runs one initdb for the run, however many stacks start, and each stack's
// server serves its own copy of that template on a socket of its own, holding the stack database
// with vector and started with the harness's settings and connection limit. It runs where
// DISPATCH_E2E_PG_BIN names a Postgres installation: an issue pod, and the browser legs.
func TestTheBinariesProviderCopiesOneTemplatePerStack(t *testing.T) {
	t.Parallel()
	real := os.Getenv(pgBinVariable)
	if real == "" {
		t.Skip(pgBinVariable + " must name a Postgres installation's directory to start its servers")
	}
	// The provider's initdb and pg_ctl are the installation's own, behind stand-ins that record
	// each initdb the provider runs.
	bin := t.TempDir()
	calls := filepath.Join(t.TempDir(), "initdb-calls")
	for tool, script := range map[string]string{
		"initdb": "#!/bin/sh\necho initdb >> " + shellQuote(calls) + "\nexec " + shellQuote(filepath.Join(real, "initdb")) + " \"$@\"\n",
		"pg_ctl": "#!/bin/sh\nexec " + shellQuote(filepath.Join(real, "pg_ctl")) + " \"$@\"\n",
	} {
		if err := testexec.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runDir := testtmp.Dir(t, "worker-1/.s.PGSQL.5432")
	provider, err := newPostgresProvider(Settings{PostgresBin: bin}, runDir, "binaries-row", "linux", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stacks := make([]*stackPostgres, 2)
	failures := make([]error, 2)
	var started sync.WaitGroup
	for index := range stacks {
		started.Go(func() { stacks[index], failures[index] = provider.start(ctx, index) })
	}
	started.Wait()
	for index, stack := range stacks {
		if stack != nil {
			t.Cleanup(func() {
				if err := stack.stop(ctx, false); err != nil {
					t.Errorf("stop stack %d's Postgres: %v", index, err)
				}
			})
		}
	}
	if err := errors.Join(failures...); err != nil {
		t.Fatalf("the stacks did not start: %v", err)
	}
	recorded, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if runs := strings.Count(string(recorded), "initdb\n"); runs != 1 {
		t.Fatalf("two stacks ran initdb %d times, not once", runs)
	}
	connections := strconv.Itoa(testlimits.ServerConnections + superuserReserved)
	for index, stack := range stacks {
		stackDir := filepath.Join(runDir, fmt.Sprintf("worker-%d", index))
		if stack.socketDir != stackDir {
			t.Errorf("stack %d's socket is in %s, not %s", index, stack.socketDir, stackDir)
		}
		conn, err := pgx.Connect(ctx, stack.url)
		if err != nil {
			t.Fatalf("connect to stack %d's database: %v", index, err)
		}
		t.Cleanup(func() { _ = conn.Close(ctx) })
		for setting, want := range map[string]string{
			"data_directory":   filepath.Join(stackDir, "pgdata"),
			"max_connections":  connections,
			"listen_addresses": "",
			"fsync":            "off",
		} {
			var got string
			if err := conn.QueryRow(ctx, "select current_setting($1)", setting).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("stack %d's %s is %q, not %q", index, setting, got, want)
			}
		}
		var database string
		if err := conn.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
			t.Fatal(err)
		}
		if extensions := extensionsOf(t, conn); database != stackDatabaseName || !slices.Contains(extensions, "vector") {
			t.Errorf("stack %d's URL names the database %s, holding %v, not %s holding vector", index, database, extensions, stackDatabaseName)
		}
	}
	if _, err := os.Stat(filepath.Join(runDir, "template", "pgdata", "PG_VERSION")); err != nil {
		t.Errorf("the template is not where the stacks were copied from: %v", err)
	}
	for index, stack := range stacks {
		if err := stack.stop(ctx, false); err != nil {
			t.Fatalf("stop stack %d's Postgres: %v", index, err)
		}
		if _, err := os.Stat(filepath.Join(stack.socketDir, ".s.PGSQL.5432")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("stack %d's socket outlived its stop: %v", index, err)
		}
	}
}

// Each provider refuses a stack whose socket path would pass the 107 bytes a unix socket path
// holds, naming the path and its length, before it starts anything for that stack; a path of
// exactly 107 bytes is a URL naming its directory, and a directory with a comma is refused.
func TestAProviderRefusesASocketPathPastTheLimit(t *testing.T) {
	t.Parallel()
	// A directory whose socket file is 108 bytes, one past the limit, under a base of the test's.
	base := testtmp.Dir(t, "s/.s.PGSQL.5432")
	directoryOf := func(length int) string {
		return filepath.Join(base, strings.Repeat("s", length-len(base)-1))
	}
	tooLong := directoryOf(socketPathLimit + 1 - len("/.s.PGSQL.5432"))
	if _, err := socketURL("postgres", stackDatabaseName, tooLong); err == nil ||
		!strings.Contains(err.Error(), "the stack's socket "+filepath.Join(tooLong, ".s.PGSQL.5432")+" is 108 bytes, past the 107 a unix socket path holds") {
		t.Errorf("a 108-byte socket path is not refused as one: %v", err)
	}
	fits := directoryOf(socketPathLimit - len("/.s.PGSQL.5432"))
	if url, err := socketURL("postgres:dispatch", stackDatabaseName, fits); err != nil ||
		url != "postgres://postgres:dispatch@/dispatch_e2e?host="+componentEscape(fits)+"&port=5432&sslmode=disable" {
		t.Errorf("a 107-byte socket path gives %q, %v", url, err)
	}
	if _, err := socketURL("postgres", stackDatabaseName, filepath.Join(base, "a,b")); err == nil ||
		!strings.Contains(err.Error(), "holds a comma, which pgx and libpq read as a list of hosts") {
		t.Errorf("a socket directory with a comma is not refused as one: %v", err)
	}

	// A run directory under which stack 0's socket passes the limit. The binaries provider is
	// handed tools it would fail to run, so a start that ran one fails otherwise.
	runDir := filepath.Join(base, strings.Repeat("r", socketPathLimit))
	bin := t.TempDir()
	for _, tool := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, tool), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, settings := range []Settings{{PostgresBin: bin}, {PostgresImage: "example.invalid/postgres@sha256:0"}} {
		provider, err := newPostgresProvider(settings, runDir, "refusal-row", "linux", io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		_, err = provider.start(context.Background(), 0)
		if err == nil || !strings.Contains(err.Error(), "past the 107 a unix socket path holds, so no server could bind it") {
			t.Errorf("%s started stack 0 with a socket path past the limit: %v", provider.describe(), err)
		}
		if _, err := os.Stat(runDir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s made the run's directory before it refused: %v", provider.describe(), err)
		}
	}
}

// The image provider serves each stack on a socket in a directory docker mounts into its
// container, which no docker engine in a VM carries out of it, and every engine on macOS is one:
// on darwin it is refused, naming the variable that runs a local Postgres instead, before any
// container starts, whether the run named the image or takes the default; elsewhere it is made.
func TestTheImageProviderIsRefusedOnDarwin(t *testing.T) {
	t.Parallel()
	for _, settings := range []Settings{{PostgresImage: "example.invalid/postgres@sha256:0"}, {}} {
		_, err := newPostgresProvider(settings, "/nonexistent", "darwin-row", "darwin", io.Discard)
		if err == nil {
			t.Fatalf("the image provider of %+v was made on darwin", settings)
		}
		for _, said := range []string{"carries no unix socket out of that VM", "in " + pgBinVariable + " instead, and unset " + pgImageVariable} {
			if !strings.Contains(err.Error(), said) {
				t.Errorf("the refusal does not say %q: %v", said, err)
			}
		}
	}
	provider, err := newPostgresProvider(Settings{PostgresImage: "example.invalid/postgres@sha256:0"}, "/nonexistent", "linux-row", "linux", io.Discard)
	if err != nil {
		t.Fatalf("the image provider was refused on linux: %v", err)
	}
	if got := provider.describe(); got != "the Postgres image example.invalid/postgres@sha256:0" {
		t.Errorf("the image provider made on linux is %q", got)
	}
}

// DISPATCH_E2E_PG_STALL_DIR builds fsyncstall/fsync-stall.c into the directory, readable by every
// user, and the library it gives a server's environment holds that process's fsync for as long as
// the stall file exists, and lets it through once it is gone: coreutils' `sync` of /dev/null makes
// exactly that call, which the kernel then refuses with EINVAL, status 1.
func TestAStallDirectoryPreloadsTheLibrary(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "stall")
	stalled := &stall{dir: dir}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A stall file an earlier run left is removed by the build.
	if err := os.WriteFile(filepath.Join(dir, stallFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stalled.build(context.Background()); err != nil {
		t.Fatalf("build the stall library: %v", err)
	}
	library := filepath.Join(dir, stallLibrary)
	for path, mode := range map[string]fs.FileMode{dir: 0o755, library: 0o755} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s is %v, not %v", path, info.Mode().Perm(), mode)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, stallFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the build left the earlier stall file: %v", err)
	}
	binaries, err := newBinariesProvider(stallBinDir(t), t.TempDir(), stalled)
	if err != nil {
		t.Fatal(err)
	}
	for _, variable := range []string{"LD_PRELOAD=" + library, "PG_STALL_FILE=" + filepath.Join(dir, stallFile)} {
		if !slices.Contains(binaries.env, variable) {
			t.Errorf("the binaries provider's servers start without %s", variable)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, stallFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	flush := exec.Command("sync", "/dev/null")
	flush.Env = append(os.Environ(), stalled.environment()...)
	if err := flush.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- flush.Wait() }()
	// Held: the library is in its memory map and /dev/null is open, which sync does just before
	// its fsync, and the process has not ended.
	held := testwait.Until(t, "sync to hold in its fsync with the library loaded", func() (string, bool) {
		select {
		case err := <-exited:
			exited <- err
			return "ended: " + fmt.Sprint(err), true
		default:
		}
		maps, _ := os.ReadFile(fmt.Sprintf("/proc/%d/maps", flush.Process.Pid))
		return "loaded and holding /dev/null open", strings.Contains(string(maps), library) && opensDevNull(flush.Process.Pid)
	})
	if strings.HasPrefix(held, "ended") {
		t.Fatalf("sync of /dev/null returned while the stall file existed (%s)", held)
	}
	if err := os.Remove(filepath.Join(dir, stallFile)); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "sync to return once the stall file is gone", exited)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("sync of /dev/null ended with %v, not the kernel's refusal of its fsync (status 1)", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := buildStallLibrary(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "holds notes.txt") {
		t.Errorf("a stall directory holding a file of its own was not refused: %v", err)
	}
}

// stallBinDir is a directory holding the two tools a binaries provider is made with, which no row
// that uses it runs.
func stallBinDir(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	for _, tool := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, tool), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// opensDevNull is whether process pid holds /dev/null open beyond its standard streams.
func opensDevNull(pid int) bool {
	descriptors := fmt.Sprintf("/proc/%d/fd", pid)
	entries, _ := os.ReadDir(descriptors)
	for _, entry := range entries {
		if fd, err := strconv.Atoi(entry.Name()); err != nil || fd < 3 {
			continue
		}
		if target, _ := os.Readlink(filepath.Join(descriptors, entry.Name())); target == "/dev/null" {
			return true
		}
	}
	return false
}

// The image provider runs the image CI's Postgres service runs, serves the stack database with
// vector on a socket in the stack's directory from the container's own process 1, and removes the
// container at its stop. It needs Docker: outside CI a machine without it skips the row, and in
// CI, whose Go job has Docker, its absence fails it.
func TestTheImageProviderServesAStackDatabaseOnASocket(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("docker info: %v: %s", err, out)
		}
		t.Skipf("no Docker to run the image with: docker info: %v", err)
	}
	var id [4]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	run := "test-" + hex.EncodeToString(id[:])
	runDir := testtmp.Dir(t, "pg-0/.s.PGSQL.5432")
	provider, err := newPostgresProvider(Settings{PostgresImage: testpgimage.Image}, runDir, run, "linux", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stack, err := provider.start(ctx, 0)
	if err != nil {
		t.Fatalf("start stack 0's Postgres: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = stack.stop(ctx, true)
		}
	})
	if want := filepath.Join(runDir, "pg-0"); stack.socketDir != want {
		t.Errorf("the stack's socket is in %s, not %s", stack.socketDir, want)
	}
	conn, err := pgx.Connect(ctx, stack.url)
	if err != nil {
		t.Fatalf("connect to the stack's database: %v", err)
	}
	var database, pid string
	if err := conn.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, processOne).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	extensions := extensionsOf(t, conn)
	_ = conn.Close(ctx)
	if database != stackDatabaseName || pid != "1" || !slices.Contains(extensions, "vector") {
		t.Errorf("the stack's URL reaches %s, served by process %s, holding %v", database, pid, extensions)
	}
	stopped = true
	if err := stack.stop(ctx, false); err != nil {
		t.Fatalf("stop the stack's Postgres: %v", err)
	}
	container := fmt.Sprintf("dispatch-e2e-pg-%s-0", run)
	if out, err := exec.Command("docker", "inspect", container).CombinedOutput(); err == nil {
		t.Errorf("the container %s outlived its stop: %s", container, out)
	}
}
