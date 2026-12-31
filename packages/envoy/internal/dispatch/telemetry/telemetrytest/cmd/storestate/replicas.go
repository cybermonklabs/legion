package main

import (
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two outputs of -replicas: the state a store of two replicas holds once the migrations ran
// on both live replicas, which a test restores, or the digest of such a pair, which a test of a
// restored pair compares with its own.
const (
	replicasState  = "state"
	replicasDigest = "digest"
)

// replicaNames are the two replicas' names, as the services of //bazel/clickhouse name them, which
// the replicas take their replica macro from: a state restored under another name is another
// replica's.
var replicaNames = [2]string{"clickhouse-1", "clickhouse-2"}

// replicaMemory is the CLICKHOUSE_MEMORY the services of //bazel/clickhouse give each replica.
const replicaMemory = "858993459"

type replicaFiles struct {
	launcher, keeperLauncher, clickhouse, config, users, keeperConfig string
	fixtureConfig, fixtureReplica, fixtureUsers                       string
}

var migrationFileName = regexp.MustCompile(`^([0-9]+)_[a-z0-9_]+\.up\.sql$`)

// replicaMigrations reads the migration files the rule gives, by version: the state depends on
// them, and a migration that applied another text than its file's fails the build.
func replicaMigrations(paths []string) (map[int]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("-migration names no file: the state of two replicas depends on the schema's migration files")
	}
	sums := make(map[int]string, len(paths))
	for _, path := range paths {
		match := migrationFileName.FindStringSubmatch(filepath.Base(path))
		if match == nil {
			return nil, fmt.Errorf("-migration %s is no migration file name", path)
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if _, ok := sums[version]; ok {
			return nil, fmt.Errorf("-migration names version %d twice", version)
		}
		sums[version] = pgmigrate.Checksum(text)
	}
	return sums, nil
}

type child struct {
	name  string
	cmd   *exec.Cmd
	ended chan error
}

func startChild(name, launcher string, env []string, log *os.File) (*child, error) {
	cmd := exec.Command("bash", launcher)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	c := &child{name: name, cmd: cmd, ended: make(chan error, 1)}
	go func() {
		c.ended <- cmd.Wait()
		close(c.ended)
	}()
	return c, nil
}

// alive answers an error once the child has ended: a server that ends while the migrations run
// started again or crashed, so the state is not that of two live replicas.
func (c *child) alive() error {
	select {
	case err := <-c.ended:
		return fmt.Errorf("%s ended: %v", c.name, err)
	default:
		return nil
	}
}

// stop sends SIGTERM to the child's process group and waits two minutes for it to end; past that
// it kills the group.
func (c *child) stop() error {
	if err := syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("stop %s: %w", c.name, err)
	}
	select {
	case err := <-c.ended:
		if err != nil {
			return fmt.Errorf("stop %s: %w", c.name, err)
		}
		return nil
	case <-time.After(2 * time.Minute):
		c.kill()
		return fmt.Errorf("%s did not stop within 2 minutes of SIGTERM", c.name)
	}
}

func (c *child) kill() {
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.ended
}

func awaitKeeper(port string, keeper *child) error {
	return await(context.Background(), keeper.ended, "Keeper to answer ruok", func(ctx context.Context) (bool, error) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
		if err != nil {
			return false, nil
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		if _, err := conn.Write([]byte("ruok")); err != nil {
			return false, nil
		}
		answer := make([]byte, 4)
		if _, err := io.ReadFull(conn, answer); err != nil {
			return false, nil
		}
		return string(answer) == "imok", nil
	})
}

// buildReplicas starts a Keeper and two replicas with the services' own launchers, resets the
// store, applies every migration with telemetry.Migrate on the two live replicas, as a test of
// two live replicas does, and checks that each replica's ledger holds every migration file's
// version with that file's checksum. Then it writes the digest of the pair, or the pair itself:
// Keeper's snapshot and each replica's events database, taken after both replicas stopped.
func buildReplicas(kind string, files replicaFiles, migrations []string, out string) (err error) {
	if kind != replicasState && kind != replicasDigest {
		return fmt.Errorf("-replicas is %q, want %s or %s", kind, replicasState, replicasDigest)
	}
	sums, err := replicaMigrations(migrations)
	if err != nil {
		return err
	}
	logs, err := os.MkdirTemp("", "storestate-replicas")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(logs) }()
	ports, held, err := reservePorts(8)
	if err != nil {
		return err
	}
	defer closePorts(held)
	work := filepath.Join(logs, "run")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	log, err := os.Create(filepath.Join(logs, "servers.log"))
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	defer func() {
		if err != nil {
			err = withLog(err, log.Name())
		}
	}()
	base := []string{"PATH=/usr/bin:/bin", "RUNFILES_DIR=/", "TEST_TMPDIR=" + work, "CLICKHOUSE=" + files.clickhouse,
		"MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2"}
	keeperPort := ports[0]
	keeper, err := startChild("keeper", files.keeperLauncher, append(slices.Clone(base),
		"KEEPER_CONFIG="+files.keeperConfig, "CLICKHOUSE_KEEPER_PORT="+keeperPort, "CLICKHOUSE_RAFT_PORT="+ports[1]), log)
	if err != nil {
		return err
	}
	children := []*child{keeper}
	defer func() {
		for _, c := range slices.Backward(children) {
			if c.alive() == nil {
				c.kill()
			}
		}
	}()
	if err := awaitKeeper(keeperPort, keeper); err != nil {
		return err
	}
	var servers []telemetrytest.Server
	var dirs []string
	for i, name := range replicaNames {
		http, native, interserver := ports[2+3*i], ports[3+3*i], ports[4+3*i]
		replica, err := startChild(name, files.launcher, append(slices.Clone(base),
			"CLICKHOUSE_CONFIG="+files.config, "CLICKHOUSE_BASE_USERS="+files.users,
			"CLICKHOUSE_FIXTURE_CONFIG="+files.fixtureConfig, "CLICKHOUSE_FIXTURE_REPLICA="+files.fixtureReplica,
			"CLICKHOUSE_FIXTURE_USERS="+files.fixtureUsers, "CLICKHOUSE_HTTP_PORT="+http, "CLICKHOUSE_NATIVE_PORT="+native,
			"CLICKHOUSE_INTERSERVER_PORT="+interserver, "CLICKHOUSE_KEEPER_PORT="+keeperPort, "CLICKHOUSE_MEMORY="+replicaMemory, "CLICKHOUSE_RAFT_PORT=",
			"CLICKHOUSE_STATE=", "CLICKHOUSE_STATE_TOOL=", "LEGION_REPLICA="+name), log)
		if err != nil {
			return err
		}
		children = append(children, replica)
		servers = append(servers, telemetrytest.Server{Name: name, URL: "http://127.0.0.1:" + http})
		dirs = append(dirs, filepath.Join(work, "clickhouse-"+http, "data"))
	}
	for i, server := range servers {
		if err := awaitServer(server.URL, children[1+i].ended); err != nil {
			return fmt.Errorf("%s: %w", server.Name, err)
		}
	}
	ctx := context.Background()
	admin := telemetry.NewClient(servers[0].URL, telemetrytest.Admin)
	if err := telemetrytest.ResetStore(ctx, admin, servers); err != nil {
		return err
	}
	if kind == replicasState {
		// plant statement-dropped: the state's migration sends every statement but one.
		http.DefaultTransport = dropStatement{RoundTripper: http.DefaultTransport, statement: "CREATE OR REPLACE VIEW events.github_quota\n"}
	}
	applied, err := telemetry.Migrate(ctx, telemetry.NewClient(servers[0].URL, telemetrytest.Schema), telemetry.Unlocked)
	if err != nil {
		return fmt.Errorf("apply the migrations to the two live replicas: %w", err)
	}
	for _, c := range children {
		if err := c.alive(); err != nil {
			return fmt.Errorf("the migrations did not run on two live replicas and their Keeper: %w", err)
		}
	}
	if len(applied) != len(sums) {
		return fmt.Errorf("the migrations applied %d versions to the reset store, but -migration names %d files: %v", len(applied), len(sums), applied)
	}
	for _, server := range servers {
		if err := checkLedger(ctx, server, sums); err != nil {
			return err
		}
	}
	keep, err := quiesceReplicas(ctx, servers)
	if err != nil {
		return err
	}
	if kind == replicasDigest {
		digest, err := telemetrytest.DigestStore(ctx, servers)
		if err != nil {
			return err
		}
		encoded, err := json.MarshalIndent(digest, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(out, append(encoded, '\n'), 0o644)
	}
	for _, c := range slices.Backward(children) {
		if err := c.stop(); err != nil {
			return err
		}
	}
	keeperDirs, err := filepath.Glob(filepath.Join(work, "clickhouse-keeper.*"))
	if err != nil || len(keeperDirs) != 1 {
		return fmt.Errorf("find Keeper's directory in %s: %v %v", work, keeperDirs, err)
	}
	return writeReplicaState(out, keeperDirs[0], dirs, keep)
}

// checkLedger fails unless server's ledger holds exactly the versions of sums, each with the
// checksum of its file as the text it applied.
func checkLedger(ctx context.Context, server telemetrytest.Server, sums map[int]string) error {
	client := telemetry.NewClient(server.URL, telemetrytest.Admin)
	if err := client.Exec(ctx, "SYSTEM SYNC REPLICA events.legion_schema_versions"); err != nil {
		return fmt.Errorf("wait for %s to hold the migration ledger: %w", server.Name, err)
	}
	answer, err := client.Query(ctx, "SELECT version, applied_checksum FROM events.legion_schema_versions FINAL ORDER BY version FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("read %s's migration ledger: %w", server.Name, err)
	}
	held := map[int]string{}
	for line := range strings.Lines(answer) {
		version, sum, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		number, err := strconv.Atoi(version)
		if !ok || err != nil {
			return fmt.Errorf("%s's ledger holds the row %q", server.Name, line)
		}
		held[number] = sum
	}
	if len(held) != len(sums) {
		return fmt.Errorf("%s's ledger holds %d versions, and -migration names %d files", server.Name, len(held), len(sums))
	}
	for version, sum := range sums {
		if held[version] != sum {
			return fmt.Errorf("%s's ledger records version %d as the text %q, and its file's sha256 is %s", server.Name, version, held[version], sum)
		}
	}
	return nil
}

// stateFile is what quiesceReplicas finds each replica holds of events, relative to its data
// directory: the server's UUID, the database's metadata and each table's data. A replica restored
// from these files and Keeper's snapshot starts with its own events database, and makes its system
// database and the convenience links of an Atomic database anew.
type stateFile = string

// quiesceReplicas waits for both replicas' replication queues to empty with merges held, so no
// part changes while the servers stop, and lists the files of each replica's events database.
func quiesceReplicas(ctx context.Context, servers []telemetrytest.Server) ([][]stateFile, error) {
	admin := telemetry.NewClient(servers[0].URL, telemetrytest.Admin)
	tables, err := admin.Query(ctx, "SELECT table FROM system.replicas WHERE database = 'events' ORDER BY table FORMAT TabSeparated")
	if err != nil {
		return nil, err
	}
	quiet := false
	for attempt := 0; attempt < 20 && !quiet; attempt++ {
		quiet = true
		for _, server := range servers {
			client := telemetry.NewClient(server.URL, telemetrytest.Admin)
			statements := []string{"SYSTEM START MERGES", "SYSTEM SYNC DATABASE REPLICA events"}
			for table := range strings.FieldsSeq(tables) {
				statements = append(statements, "SYSTEM SYNC REPLICA events."+identifier(table)+" STRICT")
			}
			for _, statement := range statements {
				if err := client.Exec(ctx, statement); err != nil {
					return nil, fmt.Errorf("settle %s: %s: %w", server.Name, statement, err)
				}
			}
		}
		for _, server := range servers {
			if err := telemetry.NewClient(server.URL, telemetrytest.Admin).Exec(ctx, "SYSTEM STOP MERGES"); err != nil {
				return nil, err
			}
		}
		for _, server := range servers {
			busy, err := telemetry.NewClient(server.URL, telemetrytest.Admin).Query(ctx, "SELECT (SELECT sum(queue_size) FROM system.replicas WHERE database = 'events') + (SELECT count() FROM system.merges) FORMAT TabSeparated")
			if err != nil {
				return nil, err
			}
			quiet = quiet && strings.TrimSpace(busy) == "0"
		}
	}
	if !quiet {
		return nil, errors.New("the replicas' replication queues did not empty with merges held in 20 tries")
	}
	keep := make([][]stateFile, len(servers))
	for i, server := range servers {
		client := telemetry.NewClient(server.URL, telemetrytest.Admin)
		paths, err := client.Query(ctx, `SELECT metadata_path FROM system.databases WHERE name = 'events'
			UNION ALL SELECT DISTINCT arrayJoin(data_paths) FROM system.tables WHERE database = 'events' FORMAT TabSeparated`)
		if err != nil {
			return nil, fmt.Errorf("list %s's files of events: %w", server.Name, err)
		}
		root, err := client.Query(ctx, "SELECT getServerSetting('path') FORMAT TabSeparated")
		if err != nil {
			return nil, err
		}
		root = strings.TrimSpace(root)
		keep[i] = []stateFile{"uuid", "metadata/events.sql"}
		for path := range strings.Lines(paths) {
			path = strings.TrimSuffix(strings.TrimSuffix(path, "\n"), "/")
			if filepath.IsAbs(path) {
				if path, err = filepath.Rel(root, path); err != nil {
					return nil, err
				}
			}
			if path == "" || path == "." || strings.HasPrefix(path, "..") {
				return nil, fmt.Errorf("%s keeps a file of events outside its data directory: %q", server.Name, path)
			}
			keep[i] = append(keep[i], path)
		}
		slices.Sort(keep[i])
		keep[i] = slices.Compact(keep[i])
	}
	for _, server := range servers {
		if err := dropConnections(ctx, server); err != nil {
			return nil, err
		}
	}
	http.DefaultClient.CloseIdleConnections()
	return keep, nil
}

// dropConnections empties server's pool of connections to the other replica, as the store's
// DropConnections does before a graceful stop, which otherwise waits for an idle keep-alive
// connection to end, 30 seconds. Past 30 seconds the stop waits for the connections.
func dropConnections(ctx context.Context, server telemetrytest.Server) error {
	client := telemetry.NewClient(server.URL, telemetrytest.Admin)
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := client.Exec(ctx, "SYSTEM DROP CONNECTIONS CACHE"); err != nil {
			return fmt.Errorf("drop %s's connections: %w", server.Name, err)
		}
		open, err := client.Query(ctx, "SELECT (SELECT count() FROM system.replicated_fetches) + (SELECT sum(value) FROM system.metrics WHERE metric = 'HTTPConnectionsTotal') FORMAT TabSeparated")
		if err != nil {
			return fmt.Errorf("count %s's connections: %w", server.Name, err)
		}
		if strings.TrimSpace(open) == "0" {
			return nil
		}
	}
	return nil
}

// writeReplicaState copies Keeper's snapshot and state file and each replica's files of events into
// out: keeper/, clickhouse-1/data/ and clickhouse-2/data/. It copies regular files and directories
// alone: the links an Atomic database keeps are for people, and the server makes them again.
func writeReplicaState(out, keeperDir string, dirs []string, keep [][]stateFile) error {
	snapshots, err := filepath.Glob(filepath.Join(keeperDir, "snapshots", "snapshot_*"))
	if err != nil || len(snapshots) == 0 {
		return fmt.Errorf("find the snapshot Keeper writes at its stop in %s: found %d (%v)", keeperDir, len(snapshots), err)
	}
	for _, path := range append(snapshots, filepath.Join(keeperDir, "state")) {
		rel, err := filepath.Rel(keeperDir, path)
		if err != nil {
			return err
		}
		if err := copyTree(path, filepath.Join(out, "keeper", rel)); err != nil {
			return err
		}
	}
	for i, name := range replicaNames {
		for _, rel := range keep[i] {
			if err := copyTree(filepath.Join(dirs[i], rel), filepath.Join(out, name, "data", rel)); err != nil {
				return fmt.Errorf("copy %s's %s: %w", name, rel, err)
			}
		}
	}
	return nil
}

func copyTree(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return nil
	case info.IsDir():
		if err := os.MkdirAll(to, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTree(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	case info.Mode().IsRegular():
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	default:
		return fmt.Errorf("%s is neither a file nor a directory", from)
	}
}

// dropStatement answers the statement that holds statement, without sending it.
type dropStatement struct {
	http.RoundTripper
	statement string
}

func (d dropStatement) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		_ = r.Body.Close()
		if strings.Contains("\n"+string(body), "\n"+d.statement) {
			fmt.Fprintf(os.Stderr, "plant statement-dropped: not sent: %.80q\n", body)
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(strings.NewReader(string(body)))
	}
	return d.RoundTripper.RoundTrip(r)
}
