package dispatchstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The launcher's tests run it against stand-ins of every process it starts (testdata/standin), so
// none needs a real Dispatch, issuer, broker or bun: an in-process launch for the rows that read
// what a process was started with, and the built command for the rows of its exit status and its
// signals.

// captures are the listening lines captured from the real processes (testdata/README.md), each
// with the port its process reported there.
var captures = []struct {
	role, file string
	parse      func(string) (int, bool)
	port       int
}{
	{"dev-oidc-issuer", "dev-oidc-issuer-listening.txt", parseIssuerListening, 50434},
	{"cipherd", "cipherd-listening.json", parseBrokerListening, 21967},
	{"round-robin-proxy", "round-robin-proxy-listening.txt", parseRoundRobinListening, 64684},
	{"plain-http-proxy", "plain-http-proxy-listening.txt", parsePlainHTTPListening, 40254},
}

// standIns are one test's stand-ins: a bin directory holding the stand-in under each binary's
// name, a directory holding it as bun, first on the launcher's PATH, and the file every stand-in
// records its start in.
type standIns struct {
	program, binDir, pathDir, record string
}

func newStandIns(t *testing.T) standIns {
	t.Helper()
	program := cmdtest.BuildCommand(t, cmdtest.Command{Name: "standin", Dir: "testdata/standin"})
	dir := t.TempDir()
	s := standIns{program: program, binDir: filepath.Join(dir, "bin"), pathDir: filepath.Join(dir, "path"), record: filepath.Join(dir, "record")}
	for _, name := range []string{binaryDispatchdTest, binaryDevOIDCIssuer, binaryCipherd, binaryRequestseed} {
		s.link(t, filepath.Join(s.binDir, name))
	}
	s.link(t, filepath.Join(s.pathDir, "bun"))
	return s
}

// link makes path a link to the stand-in, so a process started from it plays path's name.
func (s standIns) link(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.program, path); err != nil {
		t.Fatal(err)
	}
}

// environ is a launcher's environment: PATH with the stand-in bun first, behind each of first, the
// stand-ins' own settings, and env.
func (s standIns) environ(t *testing.T, env map[string]string, first ...string) []string {
	t.Helper()
	testdata, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	var ports []string
	for _, capture := range captures {
		ports = append(ports, capture.role+"="+strconv.Itoa(capture.port))
	}
	environ := []string{
		"PATH=" + strings.Join(append(first, s.pathDir, os.Getenv("PATH")), string(os.PathListSeparator)),
		"STANDIN_RECORD=" + s.record,
		"STANDIN_CAPTURES=" + testdata,
		"STANDIN_CAPTURED_PORTS=" + strings.Join(ports, ","),
	}
	for name, value := range env {
		environ = append(environ, name+"="+value)
	}
	return environ
}

// records are the lines the stand-ins recorded, in the order they wrote them.
func (s standIns) records(t *testing.T) []string {
	t.Helper()
	recorded, err := os.ReadFile(s.record)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
}

// started is the roles, in order, whose processes recorded that they serve, each with its port.
func (s standIns) started(t *testing.T) []string {
	t.Helper()
	var roles []string
	for _, line := range s.records(t) {
		if fields := strings.Fields(line); len(fields) == 3 {
			roles = append(roles, fields[0]+" "+fields[2])
		}
	}
	return roles
}

// lines collects a writer's lines, the launcher's standard output.
type lines struct {
	mu      sync.Mutex
	open    []byte
	written []string
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = append(l.open, p...)
	for {
		end := bytes.IndexByte(l.open, '\n')
		if end < 0 {
			return len(p), nil
		}
		l.written = append(l.written, string(l.open[:end]))
		l.open = l.open[end+1:]
	}
}

func (l *lines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.written)
}

// stackLines are the stacks of the launcher's lines, and whether the ready line followed them.
func stackLines(t *testing.T, written []string) ([]manifestStack, bool) {
	t.Helper()
	var stacks []manifestStack
	for _, line := range written {
		var kind struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(line), &kind); err != nil {
			t.Fatalf("the launcher wrote %q, which is no JSON line: %v", line, err)
		}
		switch kind.Kind {
		case "ready":
			return stacks, true
		case "stack":
			var stack manifestStack
			if err := json.Unmarshal([]byte(line), &stack); err != nil {
				t.Fatal(err)
			}
			stacks = append(stacks, stack)
		}
	}
	return stacks, false
}

// pidOf is the pid of the process named name in stack.
func pidOf(t *testing.T, stack manifestStack, name string) int {
	t.Helper()
	for _, process := range stack.Processes {
		if process.Name == name {
			return process.PID
		}
	}
	t.Fatalf("stack %d runs no process %s: %+v", stack.Index, name, stack.Processes)
	return 0
}

// environOf is process pid's environment, as the kernel holds it.
func environOf(t *testing.T, pid int) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

// argvOf is process pid's arguments, its command line as every user of the machine reads it.
func argvOf(t *testing.T, pid int) []string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

// dispatchPackage is packages/dispatch of this checkout.
func dispatchPackage(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../dispatch")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// runDirRoom is the longest path a run's directory puts under its TMPDIR: stack 0's Postgres
// socket.
const runDirRoom = "dispatch-stack-0123456789/worker-0/.s.PGSQL.5432"

// launched is a launcher a test runs in its own process.
type launched struct {
	out     *lines
	stderr  *cmdtest.LockedBuffer
	done    chan error
	cancel  context.CancelFunc
	tempDir string
}

// launchOptions are what a row gives an in-process launch beyond its environment.
type launchOptions struct {
	opts    Options
	workDir string
	fakes   []fakeProduct
	numCPU  int
}

// launchInProcess runs the launcher in the test's process with the environment s and env give,
// stopped when the test ends.
func launchInProcess(t *testing.T, s standIns, env map[string]string, given launchOptions) *launched {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	l := &launched{out: &lines{}, stderr: &cmdtest.LockedBuffer{}, done: make(chan error, 1), cancel: cancel, tempDir: testtmp.Dir(t, runDirRoom)}
	opts := given.opts
	if opts.Stacks == 0 {
		opts.Stacks = 1
	}
	if opts.BinDir == "" {
		opts.BinDir = s.binDir
	}
	if opts.DispatchDir == "" {
		opts.DispatchDir = dispatchPackage(t)
	}
	h := host{environ: s.environ(t, env), workDir: given.workDir, tempDir: l.tempDir, goos: runtime.GOOS, numCPU: given.numCPU, fakes: given.fakes}
	if h.workDir == "" {
		h.workDir, _ = os.Getwd()
	}
	if h.numCPU == 0 {
		h.numCPU = runtime.NumCPU()
	}
	if h.fakes == nil {
		h.fakes = fakeProducts
	}
	go func() { l.done <- launch(ctx, h, opts, l.out, l.stderr) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the launcher to stop at the test's end", l.done)
	})
	return l
}

// ready waits for the launcher's ready line and returns its stacks, failing at once when the
// launcher returns first.
func (l *launched) ready(t *testing.T) []manifestStack {
	t.Helper()
	return testwait.Until(t, "the launcher's ready line", func() ([]manifestStack, bool) {
		select {
		case err := <-l.done:
			l.done <- err
			t.Fatalf("the launcher returned before its ready line: %v; it wrote:\n%s", err, l.stderr)
		default:
		}
		stacks, ready := stackLines(t, l.out.all())
		return stacks, ready
	})
}

// stop stops the launcher as its signal does and returns what it returned.
func (l *launched) stop(t *testing.T) error {
	t.Helper()
	l.cancel()
	err := testwait.Receive(t, "the launcher to stop", l.done)
	l.done <- err
	return err
}

// launcherCommand is cmd/dispatch-stack, built for the test.
func launcherCommand(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: binaryDispatchStack, Dir: "../../cmd/dispatch-stack"})
}

// running is a launcher the test started as a command.
type running struct {
	cmd    *exec.Cmd
	out    *lines
	stderr *cmdtest.LockedBuffer
	exited chan struct{}
}

// startCommand starts the launcher command binary with environ and args, and stops it with SIGTERM
// when the test ends if it still runs.
func startCommand(t *testing.T, binary string, environ []string, args ...string) *running {
	t.Helper()
	r := &running{cmd: exec.Command(binary, args...), out: &lines{}, stderr: &cmdtest.LockedBuffer{}, exited: make(chan struct{})}
	r.cmd.Env, r.cmd.Stdout, r.cmd.Stderr = environ, r.out, r.stderr
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = r.cmd.Wait()
		close(r.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-r.exited:
			return
		default:
		}
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the launcher to stop at the test's end", r.exited)
	})
	return r
}

// ready waits for the command's ready line and returns its stacks, failing at once when it exits
// first.
func (r *running) ready(t *testing.T) []manifestStack {
	t.Helper()
	return testwait.Until(t, "the launcher's ready line", func() ([]manifestStack, bool) {
		select {
		case <-r.exited:
			t.Fatalf("the launcher exited (%s) before its ready line; it wrote:\n%s", r.cmd.ProcessState, r.stderr)
		default:
		}
		return stackLines(t, r.out.all())
	})
}

// exitCode waits for the command to exit and returns its status.
func (r *running) exitCode(t *testing.T, after string) int {
	t.Helper()
	testwait.Receive(t, "the launcher to exit after "+after, r.exited)
	return r.cmd.ProcessState.ExitCode()
}

// commandEnviron is the launcher command's environment: the stand-ins' with a TMPDIR of the test's
// own for its run's directory, and the stand-ins' bin directory.
func commandEnviron(t *testing.T, s standIns, tempDir string, env map[string]string, first ...string) []string {
	t.Helper()
	all := map[string]string{"TMPDIR": tempDir, binDirVariable: s.binDir}
	for name, value := range env {
		all[name] = value
	}
	return s.environ(t, all, first...)
}

// gone is whether process pid has ended: no longer there, or a zombie no one has reaped yet.
func gone(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

// refuses is whether a dial to port on loopback is refused: nothing listens there.
func refuses(port string) bool {
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", port))
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// requireEmpty fails the test unless dir holds nothing: the run left no directory behind.
func requireEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("the run left %s behind in %s", strings.Join(names, ", "), dir)
	}
}

// A stack's start runs no psql: the launcher creates every database it makes through pgx, the
// stack's own (from the binaries provider's template, or on the server DATABASE_URL names with
// --own-database) and the real broker's beside it, with a psql first on its PATH that says it was
// called and fails. Each row runs the whole default stack, its Dispatch, issuer, broker and bun
// the stand-ins, and ends it with SIGTERM, after which --own-database's database and the broker's
// beside it are gone.
func TestTheLauncherStartsAStackWithNoPsqlOnItsPath(t *testing.T) {
	t.Parallel()
	pgBin, serverURL := os.Getenv(pgBinVariable), os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if pgBin == "" && serverURL == "" {
		t.Skip(pgBinVariable + " or DISPATCH_TEST_DATABASE_URL must name a Postgres the stack can run on")
	}
	binary := launcherCommand(t)
	s := newStandIns(t)
	psqlDir := t.TempDir()
	calls := filepath.Join(t.TempDir(), "psql-calls")
	psql := "#!/bin/sh\necho 'psql called' >> " + shellQuote(calls) + "\necho 'psql called' >&2\nexit 1\n"
	if err := testexec.WriteFile(filepath.Join(psqlDir, "psql"), []byte(psql), 0o755); err != nil {
		t.Fatal(err)
	}
	// Each row is the Postgres a stack starts on: its environment, its flags, the database its
	// Dispatch runs on, and for a database on a server the run did not start, a connection there
	// that reads whether the stop dropped it.
	type start struct {
		env      map[string]string
		args     []string
		database string
		admin    *pgx.Conn
	}
	rows := []struct {
		name  string
		needs string
		start func(t *testing.T) start
	}{
		{"the binaries provider's template", pgBin, func(*testing.T) start {
			return start{env: map[string]string{pgBinVariable: pgBin}, database: stackDatabaseName}
		}},
		{"a database of its own on DATABASE_URL's server", serverURL, func(t *testing.T) start {
			admin, adminURL := testServerAdmin(t)
			name := databaseNamed(t, admin, "dispatchstack", "Own")
			t.Cleanup(func() {
				_, _ = admin.Exec(context.Background(), "drop database if exists "+pgx.Identifier{name + "_broker"}.Sanitize()+" with (force)")
			})
			return start{env: map[string]string{databaseURLVariable: adminURL}, args: []string{"--own-database", name}, database: name, admin: admin}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.needs == "" {
				t.Skip("this row's Postgres is not named")
			}
			given := row.start(t)
			tempDir := testtmp.Dir(t, runDirRoom)
			logs := t.TempDir()
			manifest := filepath.Join(t.TempDir(), "m.json")
			launcher := startCommand(t, binary, commandEnviron(t, s, tempDir, given.env, psqlDir),
				append([]string{"--log-dir", logs, "--manifest-file", manifest, "--dispatch-dir", dispatchPackage(t)}, given.args...)...)
			stack := launcher.ready(t)[0]
			requireNoPsql := func(when string) {
				t.Helper()
				if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the %s called psql: %v", when, err)
				}
				said := []string{launcher.stderr.String()}
				logged, _ := filepath.Glob(filepath.Join(logs, "*.log"))
				for _, log := range logged {
					text, _ := os.ReadFile(log)
					said = append(said, string(text))
				}
				if strings.Contains(strings.Join(said, "\n"), "psql called") {
					t.Fatalf("the %s called psql:\n%s", when, strings.Join(said, "\n"))
				}
			}
			requireNoPsql("start")
			if _, err := os.Stat(manifest); err != nil {
				t.Fatalf("the manifest file is not in place once ready: %v", err)
			}
			for _, name := range []string{"dispatch", "dev-oidc-issuer", "real-broker", "plain-http-proxy"} {
				pidOf(t, stack, name)
			}
			for _, variable := range []string{realBrokerPortVariable, devIssuerPortVariable, requestseedBinVariable, fakeEnvoyPortVariable, fakeGitHubPortVariable, fakeBrokerPortVariable, plainHTTPPortVariable, dispatchPortVariable} {
				if stack.Env[variable] == "" {
					t.Errorf("the stack names no %s: %v", variable, stack.Env)
				}
			}
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, stack.Env[databaseURLVariable])
			if err != nil {
				t.Fatalf("connect to the stack's database: %v", err)
			}
			var current string
			if err := conn.QueryRow(ctx, "select current_database()").Scan(&current); err != nil || current != given.database {
				t.Errorf("the stack's database is %q (%v), not %q", current, err, given.database)
			}
			if extensions := extensionsOf(t, conn); !slices.Contains(extensions, "vector") {
				t.Errorf("the stack's database holds %v, not vector", extensions)
			}
			var broker int
			if err := conn.QueryRow(ctx, "select count(*) from pg_database where datname = $1", given.database+"_broker").Scan(&broker); err != nil || broker != 1 {
				t.Errorf("the real broker's database %s_broker is not beside the stack's (%d, %v)", given.database, broker, err)
			}
			_ = conn.Close(ctx)
			if err := launcher.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if code := launcher.exitCode(t, "SIGTERM"); code != 0 {
				t.Fatalf("the launcher exited %d after SIGTERM:\n%s", code, launcher.stderr)
			}
			requireNoPsql("stop")
			requireEmpty(t, tempDir)
			if given.admin != nil {
				var left int
				if err := given.admin.QueryRow(ctx, "select count(*) from pg_database where datname = any($1)", []string{given.database, given.database + "_broker"}).Scan(&left); err != nil || left != 0 {
					t.Errorf("%d of the run's databases outlived its stop (%v)", left, err)
				}
			}
		})
	}
}

// Once the stacks are ready, a process that ends by itself is named in an "exited" line, with how
// it ended, and the launcher stops every other service, its fakes and bus among them, removes its
// run's directory and exits 1.
func TestReadinessProcessExitAfterReadyStopsTheStack(t *testing.T) {
	t.Parallel()
	binary := launcherCommand(t)
	s := newStandIns(t)
	tempDir := testtmp.Dir(t, runDirRoom)
	env := map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:1/e2e?sslmode=disable", agentSecretsURLVariable: ""}
	launcher := startCommand(t, binary, commandEnviron(t, s, tempDir, env),
		"--components", "bus,envoy,github,dispatch", "--dispatch-dir", dispatchPackage(t))
	stack := launcher.ready(t)[0]
	pid := pidOf(t, stack, "dispatch")
	response, err := fixtureClient.Get("http://127.0.0.1:" + stack.Env[dispatchPortVariable] + "/exit?status=3")
	if err == nil {
		_ = response.Body.Close()
	}
	exited := testwait.Until(t, "the launcher's exited line", func() (string, bool) {
		written := launcher.out.all()
		last := written[len(written)-1]
		return last, strings.Contains(last, `"kind":"exited"`)
	})
	if want := `{"kind":"exited","name":"dispatch","status":"exit status 3"}`; exited != want {
		t.Errorf("the launcher wrote %s, not %s", exited, want)
	}
	if code := launcher.exitCode(t, "its Dispatch exited"); code != 1 {
		t.Fatalf("the launcher exited %d, not 1:\n%s", code, launcher.stderr)
	}
	if said := "stack 0's Dispatch ended by itself (exit status 3) after the stacks were ready"; !strings.Contains(launcher.stderr.String(), said) {
		t.Errorf("the launcher did not say %q:\n%s", said, launcher.stderr)
	}
	if !gone(pid) {
		t.Errorf("Dispatch, pid %d, still runs", pid)
	}
	for _, variable := range []string{fakeEnvoyPortVariable, fakeGitHubPortVariable} {
		if !refuses(stack.Env[variable]) {
			t.Errorf("the %s still serves after the stop", variable)
		}
	}
	requireEmpty(t, tempDir)
}

// Once the stacks are ready, SIGTERM stops every process's group, a process its process started
// included, and every service the launcher serves itself, removes the run's directory (the bus's
// store among it) and the manifest file, and the launcher exits 0.
func TestReadinessSIGTERMStopsEveryProcessAndRemovesRunDir(t *testing.T) {
	t.Parallel()
	binary := launcherCommand(t)
	s := newStandIns(t)
	tempDir := testtmp.Dir(t, runDirRoom)
	manifest := filepath.Join(t.TempDir(), "m.json")
	env := map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:1/e2e?sslmode=disable", agentSecretsURLVariable: "", "STANDIN_GRANDCHILD": "1"}
	launcher := startCommand(t, binary, commandEnviron(t, s, tempDir, env),
		"--components", "bus,envoy,github,dispatch", "--manifest-file", manifest, "--dispatch-dir", dispatchPackage(t))
	stack := launcher.ready(t)[0]
	pids := []int{pidOf(t, stack, "dispatch")}
	for _, line := range s.records(t) {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "sleep" {
			sleep, err := strconv.Atoi(fields[1])
			if err != nil {
				t.Fatal(err)
			}
			pids = append(pids, sleep)
		}
	}
	if len(pids) != 2 {
		t.Fatalf("the stand-in recorded no process it started: %v", s.records(t))
	}
	busPort, local := strings.CutPrefix(stack.Env[natsURLsVariable], "nats://127.0.0.1:")
	if !local || refuses(busPort) {
		t.Fatalf("the stack's bus %q does not serve", stack.Env[natsURLsVariable])
	}
	if err := launcher.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := launcher.exitCode(t, "SIGTERM"); code != 0 {
		t.Fatalf("the launcher exited %d after SIGTERM, not 0:\n%s", code, launcher.stderr)
	}
	if written := launcher.out.all(); strings.Contains(written[len(written)-1], "exited") {
		t.Errorf("a stop the launcher was asked for wrote %s", written[len(written)-1])
	}
	testwait.Eventually(t, "every process of the stack to end", func() bool { return gone(pids[0]) && gone(pids[1]) })
	for _, variable := range []string{fakeEnvoyPortVariable, fakeGitHubPortVariable, dispatchPortVariable} {
		if !refuses(stack.Env[variable]) {
			t.Errorf("the %s still serves after the stop", variable)
		}
	}
	if !refuses(busPort) {
		t.Errorf("the bus at %s still serves after the stop", stack.Env[natsURLsVariable])
	}
	if _, err := os.Stat(manifest); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the manifest file outlived the stacks: %v", err)
	}
	requireEmpty(t, tempDir)
}

// gatedFake is a fake whose /healthz answers 503 until the test opens it, counting each ask, in
// front of the real fake.
type gatedFake struct {
	fakeHandler
	open  atomic.Bool
	asked atomic.Int32
}

func (g *gatedFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && !g.open.Load() {
		g.asked.Add(1)
		http.Error(w, "still starting", http.StatusServiceUnavailable)
		return
	}
	g.fakeHandler.ServeHTTP(w, r)
}

// A fake that does not answer 200 yet holds every service that depends on it: no Dispatch starts
// and no ready line is written while it answers 503, and once it answers 200 both follow.
func TestReadinessOfAFakeHoldsEveryServiceThatDependsOnIt(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	gate := &gatedFake{}
	fakes := slices.Clone(fakeProducts)
	for i, fake := range fakes {
		if fake.product == componentEnvoy {
			build := fake.build
			fakes[i].build = func(in fakeInput) fakeHandler {
				gate.fakeHandler = build(in)
				return gate
			}
		}
	}
	env := map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:1/e2e?sslmode=disable", agentSecretsURLVariable: ""}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentEnvoy, componentGitHub, componentDispatch}}, fakes: fakes})
	testwait.Eventually(t, "the fake Envoy to be asked for its readiness twice", func() bool { return gate.asked.Load() >= 2 })
	if started := s.started(t); len(started) > 0 {
		t.Fatalf("%v started while the fake Envoy answered 503", started)
	}
	if written := launcher.out.all(); len(written) > 0 {
		t.Fatalf("the launcher wrote %v while the fake Envoy answered 503", written)
	}
	gate.open.Store(true)
	stack := launcher.ready(t)[0]
	if started := s.started(t); len(started) != 1 || started[0] != "dispatchd-test "+stack.Env[dispatchPortVariable] {
		t.Fatalf("once the fake Envoy answered, %v started, not Dispatch on %s", started, stack.Env[dispatchPortVariable])
	}
	if err := launcher.stop(t); err != nil {
		t.Fatalf("the stopped launcher returned %v", err)
	}
}

// probeBody is the body GET url answers with 200.
func probeBody(t *testing.T, url string) string {
	t.Helper()
	response, err := fixtureClient.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %s: %s (%v)", url, response.Status, body, err)
	}
	return string(body)
}
