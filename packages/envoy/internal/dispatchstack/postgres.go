package dispatchstack

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/testpg/testpgimage"
)

// Each stack's Postgres comes from one of four providers, which the run's settings and flags
// choose (newPostgresProvider, ownDatabaseProvider):
//
//   - DATABASE_URL given: the caller's database, for a run of one stack. The launcher starts no
//     server and creates nothing; the caller's database holds the vector extension already.
//   - DATABASE_URL given with --own-database <name>: a database of that name the launcher creates
//     on DATABASE_URL's server at the start (createStackDatabase) and drops at the stop, for a run
//     of one stack that must not share the caller's database.
//   - DISPATCH_E2E_PG_BIN: that installation's initdb and pg_ctl. The run's one initdb makes a
//     template holding the stack database (createStackDatabase), and each stack's server starts
//     on a copy of it, because initdb is the cost that grows with the stacks: measured in an issue
//     pod, from nothing to every stack answering select 1, an initdb per stack took 3.7-4.1 s at
//     2 stacks and 7.1-8.3 s at 4, against 4.5-6.0 s and 5.9-6.2 s for one initdb and a copy per
//     stack. The template holds no migrations: the server applies them at boot, and a template
//     with them applied cost more than it saved, since the 1.0 s of migrations it takes out of a
//     boot runs in every stack at once. This is the path of a machine with Postgres binaries and
//     no Docker: CI's shard and alone legs, and an issue pod.
//   - DISPATCH_E2E_PG_IMAGE, or neither: a docker run of that image per stack, or of
//     testpgimage.Image, the image CI's Postgres service runs, when nothing names a Postgres.
//     That is dispatch:local's path on a machine with Docker, and the path of every CI job that
//     runs the suite on the runner rather than in the browser image.
//
// The binaries and image providers keep a stack's data under the run's own directory, and serve
// on a unix socket in a directory of the stack's own there and on no TCP port: a TCP port found
// free and handed to a server by number is any other process's to take before it binds.

// postgresProvider starts each stack's Postgres from one of the four providers above.
type postgresProvider interface {
	// describe is what a log line and a refusal call the provider.
	describe() string
	// start starts stack index's server and returns it once the stack's database answers. A start
	// that fails leaves no server of its running.
	start(ctx context.Context, index int) (*stackPostgres, error)
}

// stackPostgres is one stack's Postgres.
type stackPostgres struct {
	// url is the DATABASE_URL the stack's Dispatch servers use.
	url string
	// socketDir is the directory of the unix socket the stack's own server serves on, which no
	// other stack shares; empty for a database the caller gave.
	socketDir string
	// stop stops the server and removes what holds it. keepLog asks the image provider to write
	// the container's whole log first, since it is the only record of what that server said (the
	// binaries provider's log is postgres.log in the stack's directory, which the run keeps or
	// loses with the rest).
	stop func(ctx context.Context, keepLog bool) error
}

// The server each stack's Postgres starts as.
const (
	// socketPort names the server's socket file, .s.PGSQL.5432, in the stack's own socket
	// directory, and binds nothing: the server listens on no TCP address.
	socketPort = 5432
	// socketPathLimit is the longest unix socket path a server can bind: sun_path holds 108 bytes
	// with its terminating zero (docs/testing.md, "Unix sockets in Go tests").
	socketPathLimit = 107
	// superuserReserved is Postgres's default superuser_reserved_connections, which the launcher
	// does not set: each server keeps that many slots for superusers beyond the suite's.
	superuserReserved = 3
)

// serverTuning are the settings each stack's server starts with beside its connection limit. A
// stack's data dies with its run and its database is 46 MB with a working set of one scenario's
// rows, so each gives up something only a database that outlives its run can use. Measured in an
// issue pod over two stacks and 58 rows of inbox and search, none moved the reset's median (51.5
// ms before, 52.0 ms after): they take work off a stack's server that the pod's two cores were not
// short of, and a runner's four are.
var serverTuning = []string{
	// Crash safety: nothing here survives the run, and with these off no commit waits for the
	// disk, which keeps a runner's disk that stalls for a few seconds out of the reset (a read
	// mark held user_document_reads past the reset's 5 s in merge-group run 44456291758, whose
	// database kept them on; e2e/read-marker-disk-stall.multiprocess.e2e.ts reproduces it).
	"fsync=off",
	"full_page_writes=off",
	"synchronous_commit=off",
	// The buffer pool, against the image's 128MB: 64MB holds the whole stack database.
	"shared_buffers=64MB",
	// Expression JIT, which costs a tenth of a second of CPU per compiled expression and earns it
	// back only over scans longer than any table here.
	"jit=off",
	// Parallel query: no plan at this size takes a worker, and this makes that certain.
	"max_parallel_workers_per_gather=0",
	// WAL: the least that still recovers the cluster's own crash, which rules out replication.
	"wal_level=minimal",
	"max_wal_senders=0",
	// Checkpoints: a stack writes too little WAL to reach max_wal_size, so its only checkpoints are
	// timed ones, and a timer longer than any run leaves none.
	"checkpoint_timeout=60min",
	"max_wal_size=4GB",
}

// serverSettings is every setting a stack's server starts with: its connection limit, which is
// testlimits.ServerConnections beyond its superuser reserve, then serverTuning. A server that
// allows fewer fails later, as a 53300 refusal inside a room, a lease or a socket that names no
// cause.
func serverSettings() []string {
	return append([]string{"max_connections=" + strconv.Itoa(testlimits.ServerConnections+superuserReserved)}, serverTuning...)
}

// socketURL is the URL of database on the server whose socket is in socketDir, signed in as
// userinfo: no host in its authority, and the directory as host in its query, the form libpq and
// pgx both read as a unix socket there, percent-encoded whole so neither reads a space, a + or a /
// in it as anything else. A directory holding a comma is refused, since both read host as a list
// of hosts however the comma is encoded; so is one whose socket file would pass socketPathLimit,
// naming the path and its length, before any server is started there: the image provider's server
// binds the path inside its container, where nothing the launcher reads says why it cannot.
func socketURL(userinfo, database, socketDir string) (string, error) {
	if strings.Contains(socketDir, ",") {
		return "", fmt.Errorf("the stack's socket directory %s holds a comma, which pgx and libpq read as a list of hosts: run the launcher with a TMPDIR whose path holds none", socketDir)
	}
	socket := filepath.Join(socketDir, ".s.PGSQL."+strconv.Itoa(socketPort))
	if len(socket) > socketPathLimit {
		return "", fmt.Errorf("the stack's socket %s is %d bytes, past the %d a unix socket path holds, so no server could bind it: run the launcher with a shorter TMPDIR", socket, len(socket), socketPathLimit)
	}
	return "postgres://" + userinfo + "@/" + database + "?host=" + componentEscape(socketDir) + "&port=" + strconv.Itoa(socketPort) + "&sslmode=disable", nil
}

// componentEscape is JavaScript's encodeURIComponent: every byte but A-Z, a-z, 0-9 and -_.!~*'()
// percent-encoded.
func componentEscape(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// newPostgresProvider is the provider s names, one of the three a run without --own-database
// takes: the given database, the binaries or the image. runDir is the run's own directory, which
// the run removes; run names this run's containers apart from another run's on one machine; goos
// is the operating system the launcher runs on (runtime.GOOS); log is where the image provider
// writes a container's log at a stop that keeps it.
func newPostgresProvider(s Settings, runDir, run, goos string, log io.Writer) (postgresProvider, error) {
	var stalled *stall
	if s.StallDir != "" {
		stalled = &stall{dir: s.StallDir}
	}
	switch {
	case s.DatabaseURL != "":
		return givenPostgres{url: s.DatabaseURL}, nil
	case s.PostgresBin != "":
		return newBinariesProvider(s.PostgresBin, runDir, stalled)
	case s.PostgresImage != "":
		return newImageProvider(s.PostgresImage, "", runDir, run, goos, stalled, log)
	default:
		return newImageProvider(testpgimage.Image, "testpgimage.Image, as none of "+databaseURLVariable+", "+pgBinVariable+" and "+pgImageVariable+" names a Postgres", runDir, run, goos, stalled, log)
	}
}

// givenPostgres is the database DATABASE_URL names, which a run of one stack runs against.
type givenPostgres struct{ url string }

func (givenPostgres) describe() string { return "the database " + databaseURLVariable + " names" }

func (g givenPostgres) start(context.Context, int) (*stackPostgres, error) {
	return &stackPostgres{url: g.url, stop: func(context.Context, bool) error { return nil }}, nil
}

// ownDatabaseProvider is --own-database's: the database name, made on the server the URL server
// names when the stack starts and dropped when it stops.
type ownDatabaseProvider struct{ server, name string }

func (p ownDatabaseProvider) describe() string {
	return "the database " + p.name + " the launcher creates on the server " + databaseURLVariable + " names"
}

func (p ownDatabaseProvider) start(ctx context.Context, index int) (*stackPostgres, error) {
	what := fmt.Sprintf("stack %d's database %s", index, pgx.Identifier{p.name}.Sanitize())
	url, err := withDatabase(p.server, p.name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := createOn(ctx, p.server, p.name); err != nil {
		return nil, fmt.Errorf("%s on the server %s names: %w", what, databaseURLVariable, err)
	}
	stop := stopOnce(func(ctx context.Context, _ bool) error { return dropDatabase(ctx, p.server, p.name) })
	return &stackPostgres{url: url, stop: stop}, nil
}

// binariesProvider runs each stack's server from the initdb and pg_ctl of one installation.
type binariesProvider struct {
	bin    string
	runDir string
	stall  *stall
	// env is what pg_ctl, and so each postmaster, runs with.
	env []string

	// The run's one template, made by the first stack to ask for it, which every other stack
	// waits for.
	mu           sync.Mutex
	templateMade bool
	templateData string
	templateErr  error
}

func newBinariesProvider(bin, runDir string, stalled *stall) (*binariesProvider, error) {
	for _, tool := range []string{"initdb", "pg_ctl"} {
		if _, err := os.Stat(filepath.Join(bin, tool)); err != nil {
			return nil, fmt.Errorf("%s=%s holds no %s: it must name the directory of a Postgres installation, the one holding initdb and pg_ctl", pgBinVariable, bin, tool)
		}
	}
	return &binariesProvider{bin: bin, runDir: runDir, stall: stalled, env: append(os.Environ(), stalled.environment()...)}, nil
}

func (p *binariesProvider) describe() string { return "the Postgres binaries in " + p.bin }

func (p *binariesProvider) start(ctx context.Context, index int) (*stackPostgres, error) {
	what := fmt.Sprintf("stack %d's Postgres", index)
	stackDir := filepath.Join(p.runDir, fmt.Sprintf("worker-%d", index))
	url, err := socketURL("postgres", stackDatabaseName, stackDir)
	if err != nil {
		return nil, err
	}
	template, err := p.template(ctx)
	if err != nil {
		return nil, err
	}
	data := filepath.Join(stackDir, "pgdata")
	if err := os.MkdirAll(stackDir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	// cp -a keeps the 0700 a data directory's server refuses to start without.
	if out, err := exec.CommandContext(ctx, "cp", "-a", template, data).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s: copy the template %s to %s: %w: %s", what, template, data, err, bytes.TrimSpace(out))
	}
	if err := p.startCluster(ctx, data, stackDir, what); err != nil {
		return nil, err
	}
	stop := stopOnce(func(ctx context.Context, _ bool) error { return p.stopCluster(ctx, data, "immediate") })
	ready := postgresReadiness(what, queryAt(url), false)
	ready.lastLines = func() string { return fileTail(filepath.Join(stackDir, "postgres.log")) }
	if err := awaitReady(ctx, ready); err != nil {
		// A stop that fails is a server that is gone already, so the failure is the wait's.
		_ = stop(context.WithoutCancel(ctx), false)
		return nil, err
	}
	return &stackPostgres{url: url, socketDir: stackDir, stop: stop}, nil
}

// template is the run's one data directory with the stack database in it, made by the first
// stack that asks.
func (p *binariesProvider) template(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.templateMade {
		p.templateMade = true
		p.templateData, p.templateErr = p.makeTemplate(ctx)
	}
	return p.templateData, p.templateErr
}

// makeTemplate runs the run's one initdb, starts its cluster, creates the stack database in it
// with createStackDatabase and stops it again, so each stack starts on a copy that holds the
// database and its vector extension.
func (p *binariesProvider) makeTemplate(ctx context.Context) (string, error) {
	const what = "the stacks' Postgres template"
	dir := filepath.Join(p.runDir, "template")
	data := filepath.Join(dir, "pgdata")
	admin, err := socketURL("postgres", "postgres", dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	initdb := exec.CommandContext(ctx, filepath.Join(p.bin, "initdb"), "-D", data, "-U", "postgres", "--auth=trust", "--no-sync", "-E", "UTF8")
	if out, err := initdb.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s: initdb in %s: %w: %s", what, data, err, bytes.TrimSpace(out))
	}
	if err := p.startCluster(ctx, data, dir, what); err != nil {
		return "", err
	}
	ready := postgresReadiness(what, queryAt(admin), false)
	ready.lastLines = func() string { return fileTail(filepath.Join(dir, "postgres.log")) }
	err = awaitReady(ctx, ready)
	if err == nil {
		err = createOn(ctx, admin, stackDatabaseName)
	}
	// The postmaster is up from startCluster on, whatever happened since, and the copies are made
	// from a cluster that is shut down cleanly.
	if stopped := p.stopCluster(context.WithoutCancel(ctx), data, "fast"); err == nil && stopped != nil {
		err = fmt.Errorf("%s: %w", what, stopped)
	}
	if err != nil {
		return "", err
	}
	return data, nil
}

// startCluster starts the cluster in data, its log and its unix socket in dir and no TCP address,
// and returns once pg_ctl has seen it accept connections, or with no postmaster of data left
// running: pg_ctl -w gives up its wait at its timeout and leaves the postmaster it started
// running, which would serve while the run removes the data directory under it.
func (p *binariesProvider) startCluster(ctx context.Context, data, dir, what string) error {
	// pg_ctl hands -o to the postmaster through /bin/sh, so the directory is quoted for it.
	options := []string{"-p " + strconv.Itoa(socketPort), "-c listen_addresses=''", "-k " + shellQuote(dir)}
	for _, setting := range serverSettings() {
		options = append(options, "-c "+setting)
	}
	if err := p.stall.build(ctx); err != nil {
		return err
	}
	log := filepath.Join(dir, "postgres.log")
	start := exec.CommandContext(ctx, filepath.Join(p.bin, "pg_ctl"), "-D", data, "-l", log, "-o", strings.Join(options, " "), "-w", "-t", strconv.Itoa(int(postgresBound.Seconds())), "start")
	start.Env = p.env
	if out, err := start.CombinedOutput(); err != nil {
		_ = p.stopCluster(context.WithoutCancel(ctx), data, "immediate")
		return fmt.Errorf("%s did not start (%s): %w: %s; its last lines:\n%s", what, log, err, bytes.TrimSpace(out), fileTail(log))
	}
	return nil
}

// stopCluster stops the cluster in data with pg_ctl's shutdown mode.
func (p *binariesProvider) stopCluster(ctx context.Context, data, mode string) error {
	stop := exec.CommandContext(ctx, filepath.Join(p.bin, "pg_ctl"), "-D", data, "-m", mode, "-w", "stop")
	stop.Env = p.env
	if out, err := stop.CombinedOutput(); err != nil {
		return fmt.Errorf("pg_ctl stop of %s: %w: %s", data, err, bytes.TrimSpace(out))
	}
	return nil
}

// stopOnce is stop run at its first call alone: every later call answers that call's error, so a
// stack's teardown may stop what a failed start stopped already.
func stopOnce(stop func(ctx context.Context, keepLog bool) error) func(ctx context.Context, keepLog bool) error {
	var once sync.Once
	var err error
	return func(ctx context.Context, keepLog bool) error {
		once.Do(func() { err = stop(ctx, keepLog) })
		return err
	}
}

// shellQuote is s as one /bin/sh word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// createOn creates the stack database name on the server admin names, through
// createStackDatabase.
func createOn(ctx context.Context, admin, name string) error {
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return createStackDatabase(ctx, conn, name)
}

// imageProvider runs each stack's server as a docker run of one image.
type imageProvider struct {
	image string
	// chosen says why the image is the default one, empty for an image the run named.
	chosen string
	runDir string
	run    string
	stall  *stall
	log    io.Writer
	// password is the postgres user's, made for the run. The server trusts its socket, and no
	// TCP address is open, but the image's entrypoint refuses to start without one. It reaches
	// docker in its environment and never in an argument.
	password string
}

func newImageProvider(image, chosen, runDir, run, goos string, stalled *stall, log io.Writer) (*imageProvider, error) {
	// Each stack's server answers on a unix socket in a directory of this machine that docker
	// mounts into its container, and a docker engine that runs its containers in a VM carries no
	// unix socket across that mount. On macOS every engine is such a VM (Docker Desktop, colima),
	// so the run is refused here, by name, before any container starts.
	if goos == "darwin" {
		return nil, fmt.Errorf("%s (%s) serves each stack's Postgres on a unix socket in a directory docker mounts into the container, and a docker engine in a VM (Docker Desktop, colima, and every engine on macOS) carries no unix socket out of that VM: name a local Postgres installation's directory, the one holding initdb and pg_ctl, in %s instead, and unset %s", pgImageVariable, image, pgBinVariable, pgImageVariable)
	}
	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, fmt.Errorf("make the Postgres password: %w", err)
	}
	return &imageProvider{image: image, chosen: chosen, runDir: runDir, run: run, stall: stalled, log: log, password: hex.EncodeToString(secret[:])}, nil
}

func (p *imageProvider) describe() string {
	if p.chosen != "" {
		return "the Postgres image " + p.image + " (" + p.chosen + ")"
	}
	return "the Postgres image " + p.image
}

func (p *imageProvider) start(ctx context.Context, index int) (*stackPostgres, error) {
	what := fmt.Sprintf("stack %d's Postgres", index)
	// A directory of the stack's own under the run's, mounted where the image's server makes its
	// socket. The server runs as the image's own postgres user, which the directory lets write
	// there (0777, under the run's directory, which only this user may enter); not as this
	// process's user, whom the image's entrypoint would run under nss_wrapper, setting LD_PRELOAD
	// itself, so a stall's library would never reach the server.
	socketDir := filepath.Join(p.runDir, fmt.Sprintf("pg-%d", index))
	admin, err := socketURL("postgres:"+p.password, "postgres", socketDir)
	if err != nil {
		return nil, err
	}
	url, err := socketURL("postgres:"+p.password, stackDatabaseName, socketDir)
	if err != nil {
		return nil, err
	}
	if err := p.stall.build(ctx); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(socketDir, 0o777); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := os.Chmod(socketDir, 0o777); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	container := fmt.Sprintf("dispatch-e2e-pg-%s-%d", p.run, index)
	args := []string{
		"run", "--detach", "--name", container, "--user", "postgres",
		// Every container a test starts is capped (docs/testing.md, "Containers a test starts"),
		// as internal/testpg caps this image.
		"--cpus", "2", "--memory", "2g",
		"--volume", socketDir + ":/var/run/postgresql",
		"--env", "POSTGRES_PASSWORD",
		"--env", "POSTGRES_INITDB_ARGS=--no-sync",
	}
	// Nothing is mounted at the data directory, so the image places it itself and it dies with
	// the container: the image's own user may neither write nor chown a directory this process
	// made, and its PostgreSQL 18 entrypoint refuses a tmpfs at /var/lib/postgresql/data.
	args = append(args, p.stall.dockerArgs()...)
	// No TCP address: the stack reaches the server through its socket alone, and no port is
	// published for another process to take first.
	args = append(args, p.image, "-c", "listen_addresses=")
	for _, setting := range serverSettings() {
		args = append(args, "-c", setting)
	}
	remove := func(ctx context.Context) error {
		if out, err := exec.CommandContext(ctx, "docker", "rm", "--force", "--volumes", container).CombinedOutput(); err != nil {
			return fmt.Errorf("docker rm %s: %w: %s", container, err, bytes.TrimSpace(out))
		}
		return nil
	}
	run := exec.CommandContext(ctx, "docker", args...)
	run.Env = append(os.Environ(), "POSTGRES_PASSWORD="+p.password)
	if out, err := run.CombinedOutput(); err != nil {
		said := containerLog(context.WithoutCancel(ctx), container, "20")
		_ = remove(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("%s did not start from %s: docker run: %w: %s; the container said:\n%s", what, p.describe(), err, bytes.TrimSpace(out), said)
	}
	// The container's end, the end awaitReady fails at once on.
	var status bytes.Buffer
	wait := exec.Command("docker", "wait", container)
	wait.Stdout = &status
	if err := wait.Start(); err != nil {
		_ = remove(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("%s: docker wait %s: %w", what, container, err)
	}
	ended := make(chan struct{})
	go func() {
		_ = wait.Wait()
		close(ended)
	}()
	stop := stopOnce(func(ctx context.Context, keepLog bool) error {
		if keepLog {
			fmt.Fprintf(p.log, "dispatch-stack: %s (container %s) logged:\n%s\n", what, container, containerLog(ctx, container, "all"))
		}
		err := remove(ctx)
		_ = wait.Process.Kill()
		<-ended
		return err
	})
	ready := postgresReadiness(what, queryAt(admin), true)
	ready.ended = ended
	ready.howEnded = func() string { return "its container stopped with status " + strings.TrimSpace(status.String()) }
	ready.lastLines = func() string { return containerLog(context.WithoutCancel(ctx), container, "20") }
	err = awaitReady(ctx, ready)
	if err == nil {
		err = createOn(ctx, admin, stackDatabaseName)
	}
	if err != nil {
		_ = stop(context.WithoutCancel(ctx), false)
		return nil, fmt.Errorf("%s from %s on its socket in %s: %w", what, p.describe(), socketDir, err)
	}
	return &stackPostgres{url: url, socketDir: socketDir, stop: stop}, nil
}

// containerLog is the container's own lines, the last tail of them ("all" for every one), or why
// there are none.
func containerLog(ctx context.Context, container, tail string) string {
	out, err := exec.CommandContext(ctx, "docker", "logs", "--tail", tail, container).CombinedOutput()
	if err != nil {
		return "(its log could not be read: " + err.Error() + ": " + string(bytes.TrimSpace(out)) + ")"
	}
	if lines := strings.TrimSpace(string(out)); lines != "" {
		return lines
	}
	return "(it logged nothing)"
}

// The fsync stall: DISPATCH_E2E_PG_STALL_DIR names an absolute directory the launcher builds
// fsyncstall/fsync-stall.c into, as stallLibrary, and every stack's server starts with that
// library preloaded at the same path and stallFile named, so a row can make the disk stop answering
// by making that file and answer again by removing it (packages/dispatch/e2e/disk-stall.ts). The
// source sits in a directory of its own, which holds no Go file, because the go command refuses a
// C file in a package that does not import "C".
const (
	stallLibrary = "fsync-stall.so"
	stallFile    = "stalled"
)

//go:embed fsyncstall/fsync-stall.c
var stallSource []byte

// stall is the run's fsync stall, built once, before the first server starts; nil for a run that
// asked for none.
type stall struct {
	dir string

	mu    sync.Mutex
	built bool
	err   error
}

// environment is what a server started with the stall needs in its environment. Every stack of a
// run shares the one stall file, so a stall reaches each stack's server.
func (s *stall) environment() []string {
	if s == nil {
		return nil
	}
	return []string{"LD_PRELOAD=" + filepath.Join(s.dir, stallLibrary), "PG_STALL_FILE=" + filepath.Join(s.dir, stallFile)}
}

// dockerArgs mount the stall's directory read-only at its own path into a container and preload
// the library into every process of it, the server's among them.
func (s *stall) dockerArgs() []string {
	if s == nil {
		return nil
	}
	args := []string{"--volume", s.dir + ":" + s.dir + ":ro"}
	for _, variable := range s.environment() {
		args = append(args, "--env", variable)
	}
	return args
}

// build builds the library into the stall's directory the first time it is asked, and answers
// that build's outcome every time.
func (s *stall) build(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.built {
		s.built = true
		s.err = buildStallLibrary(ctx, s.dir)
	}
	return s.err
}

// buildStallLibrary builds stallLibrary into dir with the machine's C compiler, readable by any
// user, since a container's Postgres runs as a user of its own: the directory is made readable by
// every user too, and a container sees all of it. So it must be empty, missing, or hold only what
// an earlier build left there; a directory of the developer's own, which that would widen and
// expose, is refused. A stall file an earlier run left is removed, or the row's first probe would
// read the server's flush as slow.
func buildStallLibrary(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s=%s: %w", pgStallDirVariable, dir, err)
	}
	var others []string
	for _, entry := range entries {
		if name := entry.Name(); name != stallLibrary && name != stallFile {
			others = append(others, name)
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("%s=%s holds %s: name a directory that is empty or does not exist yet, since the launcher makes it readable by every user (0755) and mounts the whole of it into a container", pgStallDirVariable, dir, strings.Join(others, ", "))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%s=%s: %w", pgStallDirVariable, dir, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return fmt.Errorf("%s=%s: %w", pgStallDirVariable, dir, err)
	}
	if err := os.Remove(filepath.Join(dir, stallFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s=%s: %w", pgStallDirVariable, dir, err)
	}
	built := filepath.Join(dir, stallLibrary)
	cc := exec.CommandContext(ctx, "cc", "-shared", "-fPIC", "-O2", "-o", built, "-x", "c", "-")
	cc.Stdin = bytes.NewReader(stallSource)
	if out, err := cc.CombinedOutput(); err != nil {
		return fmt.Errorf("%s is set, and building fsyncstall/fsync-stall.c into %s with cc failed: %w: %s", pgStallDirVariable, built, err, bytes.TrimSpace(out))
	}
	if err := os.Chmod(built, 0o755); err != nil {
		return fmt.Errorf("%s=%s: %w", pgStallDirVariable, dir, err)
	}
	return nil
}
