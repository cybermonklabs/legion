// Command timelinevolumestate builds the filled volume store of the timeline volume case
// (TestTheTimelineReadsOneIssueInUnderASecond's parts) in a build action. It restores the migrated
// store (-base) into a ClickHouse server that holds its refreshable views from its start, as the
// case's server does, and runs the case's real fill there: timelinefixture.SeedTimelineVolume (the
// TL fixture through telemetrytest.Direct and the reader, the 33-row tree, the volume and the
// project noise), then the nine held refreshes of MeasureTimelineVolumeRefreshes. It runs them in a
// real *testing.T, so every assertion of the fill fails the build. It then backs the store up with
// the store's startup.json, and writes the receipt of what the fill measured last
// (timelinefixture.Receipt). It verifies the store in a new server through the case's own restore
// and gate (telemetrytest.Options.Restore, timelinefixture.CheckRestoredVolume).
//
// The changes keep the times the fill gave them: the store backs timeline_changes up as it stands,
// and its restore stops the TTL merges of every table with a TTL before merges resume
// (FixtureStartup.HoldTTL), so a store built days before its restore keeps its rows.
//
// -age-changes, -restamp-changes, -no-hold-ttl and -optimize-ttl are controls for the evidence of
// the gate; the build of the store a case uses sets none of them.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/timelinefixture"
)

var (
	launcher      = flag.String("launcher", "", "bazel/clickhouse/run-clickhouse.sh")
	clickhouse    = flag.String("clickhouse", "", "the ClickHouse binary")
	config        = flag.String("config", "", "bazel/clickhouse/config.xml")
	users         = flag.String("users", "", "bazel/clickhouse/users.xml")
	fixtureConfig = flag.String("fixture-config", "", "telemetrytest/clickhouse/legion.xml")
	fixtureUsers  = flag.String("fixture-users", "", "telemetrytest/clickhouse/users.xml")
	base          = flag.String("base", "", "the migrated store (bazel/clickhouse:state_migrated) the fill starts from")
	stateTool     = flag.String("state-tool", "", "cmd/storestate, which restores -base when the server starts")
	natsServer    = flag.String("nats-server", "", "the nats-server binary")
	reader        = flag.String("reader", "", "the reader's binary (redpanda-connect)")
	memory        = flag.Int64("memory", 0, "the max_server_memory_usage, in bytes, of the servers, as the case's server has it")
	out           = flag.String("out", "", "the directory that receives the filled store")
	ageChanges    = flag.Duration("age-changes", 0, "control: move every change and snapshot this much further back before the backup")
	restamp       = flag.Bool("restamp-changes", false, "control: back the changes up as cmd/storestate does, so the restore stamps them anew")
	noHoldTTL     = flag.Bool("no-hold-ttl", false, "control: write no FixtureStartup.HoldTTL")
	optimizeTTL   = flag.Bool("optimize-ttl", false, "control: in the verification, merge each TTL table (OPTIMIZE FINAL) before the gate")
)

func main() {
	testing.Init()
	flag.Parse()
	// The fill ran inside the volume target's 840 seconds at main; the fill and its verification
	// get no more here.
	for name, value := range map[string]string{"test.v": "true", "test.timeout": "840s"} {
		if err := flag.Set(name, value); err != nil {
			fmt.Fprintln(os.Stderr, "timelinevolumestate:", err)
			os.Exit(2)
		}
	}
	testing.Main(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "TestBuildTheTimelineVolumeState", F: build}}, nil, nil)
}

type ports struct {
	http, native, keeper, raft, interserver, nats string
}

func build(t *testing.T) {
	paths := map[string]*string{"launcher": launcher, "clickhouse": clickhouse, "config": config, "users": users,
		"fixture-config": fixtureConfig, "fixture-users": fixtureUsers, "base": base, "state-tool": stateTool,
		"nats-server": natsServer, "reader": reader, "out": out}
	for name, path := range paths {
		if *path == "" {
			t.Fatalf("-%s is required", name)
		}
		absolute, err := filepath.Abs(*path)
		if err != nil {
			t.Fatal(err)
		}
		*path = absolute
	}
	if *memory <= 0 {
		t.Fatal("-memory is required")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(*out); err != nil || len(entries) != 0 {
		t.Fatalf("-out %s must be an empty directory: %v, %d entries", *out, err, len(entries))
	}
	work := t.TempDir()
	natsURL := startNATS(t, work)
	fill := startClickHouse(t, work, "fill")
	t.Setenv("TELEMETRY_CLICKHOUSE_URL", "http://127.0.0.1:"+fill.http)
	t.Setenv("TELEMETRY_CLICKHOUSE_NATIVE", "127.0.0.1:"+fill.native)
	t.Setenv("TELEMETRY_NATS_URL", natsURL)
	t.Setenv("TELEMETRY_READER_BIN", *reader)
	t.Setenv("TELEMETRY_CLICKHOUSE_STATE", "migrated")
	t.Setenv("TELEMETRY_CLICKHOUSE_HOLDS_VIEWS", "1")

	store := timelinefixture.SeedTimelineVolume(t)
	waitForMerges(t, store, "the fill's merges to end")
	timelinefixture.BackdateTimelineChanges(t, store)
	measured := timelinefixture.MeasureTimelineVolumeRefreshes(t, store)
	if t.Failed() {
		t.FailNow()
	}
	store.StopReader(t)
	admin := store.Client(telemetrytest.Admin)
	if *ageChanges > 0 {
		age(t, store)
	}
	storedIssues, through, changes := timelinefixture.VolumeCheckpoint(t, store)
	receipt := timelinefixture.Receipt{ReadRows: measured.ReadRows, Peak: measured.Peak, Refreshes: measured.Refreshes,
		StoredIssues: storedIssues, Through: through, Changes: changes}
	if *ageChanges > 0 {
		receipt.ChangesAgedBy = ageChanges.String()
	}
	writeStore(t, store, admin, receipt)
	stopped := fill.stop(t)
	t.Logf("the fill's server stopped in %s", stopped)
	verify(t, work, natsURL)
}

// waitForMerges waits until the server runs no merge, as the case does before its first refresh.
func waitForMerges(t *testing.T, store *telemetrytest.Store, what string) {
	t.Helper()
	started := time.Now()
	for timelinefixture.Count(t, store, "SELECT count() FROM system.merges") != 0 {
		if time.Since(started) > 5*time.Minute {
			t.Fatalf("waiting for %s took over 5 minutes", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("waiting for %s took %s", what, time.Since(started))
}

// age moves every change, and every snapshot of a table with a TTL, -age-changes further back. It
// stops the TTL merges of each table first: an INSERT keeps rows past their TTL, but a TTL merge on
// the fill server would drop them before the backup (seen at 21:05Z: 0 of 3,262 rows were left).
func age(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	hours := strconv.FormatInt(int64(ageChanges.Hours()), 10)
	for _, table := range []struct{ name, column string }{
		{"timeline_changes", "changed_at"},
		{"tree_fact_rows", "snapshot_at"},
		{"issue_blocker_wait_rows", "snapshot_at"},
		{"issue_blocked_by_edge_rows", "snapshot_at"},
	} {
		rows := "SELECT count() FROM events." + table.name
		before := timelinefixture.Count(t, store, rows)
		first := store.Query(t, telemetrytest.Admin, "SELECT toString(min("+table.column+")) FROM events."+table.name)
		for _, statement := range []string{
			"SYSTEM STOP TTL MERGES events." + table.name,
			"INSERT INTO events." + table.name + " SELECT * REPLACE (" + table.column + " - INTERVAL " + hours + " HOUR AS " + table.column + ") FROM events." + table.name,
			// An ALTER DELETE, as a lightweight DELETE refuses a table with projections (tree_fact_rows).
			"ALTER TABLE events." + table.name + " DELETE WHERE " + table.column + " >= '" + first + "' SETTINGS mutations_sync = 2",
		} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("control: %s: %v", statement, err)
			}
		}
		if after := timelinefixture.Count(t, store, rows); after != before {
			t.Fatalf("control: moving events.%s %s back left %d of %d rows", table.name, ageChanges, after, before)
		}
	}
}

func writeStore(t *testing.T, store *telemetrytest.Store, admin *telemetry.Client, receipt timelinefixture.Receipt) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if err := admin.Exec(ctx, "SYSTEM STOP MERGES"); err != nil {
		t.Fatal(err)
	}
	boot := startup(t, store, admin)
	rows, err := telemetrytest.PartRows(ctx, admin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *restamp {
		logical := store.Query(t, telemetrytest.Admin, "SELECT project, issue_key, reconciled FROM events.timeline_changes ORDER BY project, issue_key, reconciled")
		boot.TimelineChanges = "INSERT INTO events.timeline_changes (project, issue_key, reconciled) FORMAT TabSeparated\n" + logical + "\n"
		if err := admin.Exec(ctx, "TRUNCATE TABLE events.timeline_changes SYNC"); err != nil {
			t.Fatal(err)
		}
		rows = slices.DeleteFunc(rows, func(row telemetrytest.PartCount) bool { return row.Table == "timeline_changes" })
	}
	boot.Rows = rows
	tables := make([]string, 0, len(rows))
	for _, row := range rows {
		tables = append(tables, row.Table)
	}
	if boot.Digests, err = telemetrytest.TableDigests(ctx, admin, tables); err != nil {
		t.Fatal(err)
	}
	if !*noHoldTTL {
		ttl := store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' "+
			"AND match(create_table_query, '\\\\sTTL\\\\s') ORDER BY name")
		boot.HoldTTL = strings.Fields(ttl)
		if !slices.Contains(boot.HoldTTL, "timeline_changes") {
			t.Fatalf("no events table with a TTL is timeline_changes: %v", boot.HoldTTL)
		}
	}
	backup := telemetrytest.BackupIn(*out)
	if err := admin.Exec(ctx, "BACKUP DATABASE events TO "+backup+" SETTINGS id = 'timelinevolumestate'"); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(boot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*out, "startup.json"), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := timelinefixture.SealReceipt(*out, &receipt); err != nil {
		t.Fatal(err)
	}
	encoded, err = json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*out, timelinefixture.ReceiptFile), append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("backed the filled store up in %s: %d tables, TTL held on %v; receipt %s", time.Since(started), len(rows), boot.HoldTTL, encoded)
}

// startup captures the roles, grants and schema versions the backup does not carry, as
// cmd/storestate does, and empties the versions table, which the restore fills from them.
func startup(t *testing.T, store *telemetrytest.Store, admin *telemetry.Client) telemetrytest.FixtureStartup {
	t.Helper()
	var boot telemetrytest.FixtureStartup
	roles := []string{telemetry.RoleReader, telemetry.RoleDispatchReader, telemetry.RoleBusWriter}
	lines := func(statement string) []string {
		t.Helper()
		text, err := admin.Query(t.Context(), statement+" FORMAT JSONCompactEachRow")
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		var answer []string
		for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
			var row []string
			if err := json.Unmarshal([]byte(line), &row); err != nil || len(row) != 1 {
				t.Fatalf("%s answered %q: %v", statement, line, err)
			}
			answer = append(answer, row[0])
		}
		return answer
	}
	for _, role := range roles {
		boot.Roles = append(boot.Roles, lines("SHOW CREATE ROLE "+role)...)
	}
	for _, principal := range append(roles, telemetrytest.Schema.User) {
		grants := lines("SHOW GRANTS FOR " + principal)
		slices.Sort(grants)
		boot.Grants = append(boot.Grants, grants...)
	}
	const versions = "events.legion_schema_versions"
	rows, err := admin.Query(t.Context(), "SELECT version, name, checksum, applied_checksum, YYYYMMDDhhmmssToDateTime64(version, 3, 'UTC') AS applied_at FROM "+versions+" FINAL ORDER BY version FORMAT JSONEachRow")
	if err != nil || rows == "" {
		t.Fatalf("read the store's schema versions: %q, %v", rows, err)
	}
	boot.Versions = "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum, applied_at) FORMAT JSONEachRow\n" + rows
	if err := admin.Exec(t.Context(), "TRUNCATE TABLE "+versions+" SYNC"); err != nil {
		t.Fatal(err)
	}
	return boot
}

// verify restores the store in a new server as a case does, and runs the case's gate.
func verify(t *testing.T, work, natsURL string) {
	t.Helper()
	server := startClickHouse(t, work, "verify")
	url := "http://127.0.0.1:" + server.http
	t.Setenv("TELEMETRY_CLICKHOUSE_URL", url)
	t.Setenv("TELEMETRY_CLICKHOUSE_NATIVE", "127.0.0.1:"+server.native)
	restoreStarted, err := telemetry.NewClient(url, telemetrytest.Admin).Query(t.Context(), "SELECT toString(now64(6, 'UTC')) FORMAT TabSeparated")
	if err != nil {
		t.Fatal(err)
	}
	options := telemetrytest.EnvOptions()
	options.Restore = *out
	store := telemetrytest.Start(t, options)
	if *optimizeTTL {
		data, err := os.ReadFile(filepath.Join(*out, "startup.json"))
		if err != nil {
			t.Fatal(err)
		}
		var boot telemetrytest.FixtureStartup
		if err := json.Unmarshal(data, &boot); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"timeline_changes", "tree_fact_rows", "issue_blocker_wait_rows", "issue_blocked_by_edge_rows"} {
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
				t.Fatalf("control: merge events.%s: %v", table, err)
			}
		}
		t.Logf("control: merged the TTL tables, their TTL held on %v", boot.HoldTTL)
	}
	timelinefixture.CheckRestoredVolume(t, store, *out, strings.TrimSpace(restoreStarted))
}

type server struct {
	ports
	stop func(t *testing.T) time.Duration
}

func startNATS(t *testing.T, work string) string {
	t.Helper()
	port, held := reserve(t)
	dir := filepath.Join(work, "nats")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(conf, []byte("jetstream { max_file_store: 1TB }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(work, "nats.log"))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(*natsServer, "-a", "127.0.0.1", "-p", port, "-js", "-sd", dir, "-c", conf)
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatalf("start nats-server: %v", err)
	}
	closeFD(held)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = command.Wait()
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(2 * time.Minute):
			_ = command.Process.Kill()
			<-ended
		}
		_ = log.Close()
	})
	return "nats://127.0.0.1:" + port
}

func startClickHouse(t *testing.T, work, name string) server {
	t.Helper()
	var s server
	var held []int
	for _, port := range []*string{&s.http, &s.native, &s.keeper, &s.raft, &s.interserver} {
		number, fd := reserve(t)
		*port = number
		held = append(held, fd)
	}
	logs := filepath.Join(work, name)
	log, err := os.Create(filepath.Join(work, name+"-clickhouse.log"))
	if err != nil {
		t.Fatal(err)
	}
	server := exec.Command("bash", *launcher)
	server.Env = []string{"PATH=/usr/bin:/bin", "RUNFILES_DIR=/", "TEST_TMPDIR=" + logs,
		"CLICKHOUSE=" + *clickhouse, "CLICKHOUSE_CONFIG=" + *config, "CLICKHOUSE_BASE_USERS=" + *users,
		"CLICKHOUSE_FIXTURE_CONFIG=" + *fixtureConfig, "CLICKHOUSE_FIXTURE_USERS=" + *fixtureUsers, "CLICKHOUSE_FIXTURE_REPLICA=",
		"CLICKHOUSE_HTTP_PORT=" + s.http, "CLICKHOUSE_NATIVE_PORT=" + s.native, "CLICKHOUSE_KEEPER_PORT=" + s.keeper,
		"CLICKHOUSE_RAFT_PORT=" + s.raft, "CLICKHOUSE_INTERSERVER_PORT=" + s.interserver,
		"CLICKHOUSE_MEMORY=" + strconv.FormatInt(*memory, 10), "LEGION_REPLICA=",
		"CLICKHOUSE_STATE=" + *base, "CLICKHOUSE_STATE_TOOL=" + *stateTool, "CLICKHOUSE_HOLD_VIEWS=1",
		"CLICKHOUSE_EXTRA_STATE=" + strings.TrimPrefix(*out, "/"),
		"MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2"}
	server.Stdout, server.Stderr = log, log
	// The launcher and everything it starts (the server, the restore tool) form one process group,
	// so that a stop can end them all.
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.Start(); err != nil {
		t.Fatalf("start ClickHouse: %v", err)
	}
	group := server.Process.Pid
	t.Logf("the %s server's launcher runs as process group %d", name, group)
	ended := make(chan error, 1)
	go func() {
		defer close(ended)
		ended <- server.Wait()
	}()
	// halt asks the launcher to stop the server (run-clickhouse.sh traps SIGTERM, kills the server
	// and exits 143), kills the process group after two minutes, and then kills whatever of the
	// group is left. It answers whether it had to kill the group, and the launcher's exit.
	halt := func() (killed bool, err error) {
		http.DefaultClient.CloseIdleConnections()
		_ = server.Process.Signal(syscall.SIGTERM)
		select {
		case err = <-ended:
		case <-time.After(2 * time.Minute):
			killed = true
			_ = syscall.Kill(-group, syscall.SIGKILL)
			err = <-ended
		}
		_ = syscall.Kill(-group, syscall.SIGKILL)
		return killed, err
	}
	stopped := false
	s.stop = func(t *testing.T) time.Duration {
		t.Helper()
		started := time.Now()
		stopped = true
		killed, err := halt()
		if killed {
			t.Fatalf("ClickHouse did not stop within 2 minutes of SIGTERM%s", logTail(log.Name()))
		}
		// The launcher restored -base, so it traps SIGTERM, kills the server and exits 143
		// (run-clickhouse.sh); the backup was complete before the stop.
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 143) {
			t.Fatalf("stop ClickHouse: %v%s", err, logTail(log.Name()))
		}
		closeFDs(held)
		return time.Since(started)
	}
	t.Cleanup(func() {
		if !stopped {
			_, _ = halt()
			closeFDs(held)
		}
		if t.Failed() {
			t.Logf("the %s server's log ends: %s", name, logTail(log.Name()))
		}
		_ = log.Close()
	})
	restored := filepath.Join(logs, "clickhouse-"+s.http, ".restored")
	started := time.Now()
	for {
		if _, err := os.Stat(restored); err == nil {
			break
		}
		select {
		case err := <-ended:
			t.Fatalf("the %s server ended before it restored %s: %v%s", name, *base, err, logTail(log.Name()))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Since(started) > 3*time.Minute {
			t.Fatalf("the %s server did not restore %s within 3 minutes%s", name, *base, logTail(log.Name()))
		}
	}
	t.Logf("the %s server restored %s in %s", name, filepath.Base(*base), time.Since(started))
	return s
}

func reserve(t *testing.T) (string, int) {
	t.Helper()
	fd, port, err := telemetrytest.ReservePort(&syscall.SockaddrInet6{})
	if errors.Is(err, syscall.EAFNOSUPPORT) {
		fd, port, err = telemetrytest.ReservePort(&syscall.SockaddrInet4{})
	}
	if err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(port), fd
}

func closeFD(fd int) { _ = syscall.Close(fd) }

func closeFDs(fds []int) {
	for _, fd := range fds {
		closeFD(fd)
	}
}

func logTail(path string) string {
	text, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(text) > 4000 {
		text = text[len(text)-4000:]
	}
	return "; its log ends: " + string(text)
}
