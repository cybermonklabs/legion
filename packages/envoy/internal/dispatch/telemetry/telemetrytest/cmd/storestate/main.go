package main

import (
	"context"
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
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/storeshape"
)

const mergesHeld = `<clickhouse>
    <merge_tree><max_replicated_merges_in_queue>0</max_replicated_merges_in_queue></merge_tree>
</clickhouse>
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "storestate:", err)
		os.Exit(1)
	}
}

func run() error {
	launcher := flag.String("launcher", "", "bazel/clickhouse/run-clickhouse.sh")
	clickhouse := flag.String("clickhouse", "", "the ClickHouse binary")
	config := flag.String("config", "", "bazel/clickhouse/config.xml")
	users := flag.String("users", "", "bazel/clickhouse/users.xml")
	fixtureConfig := flag.String("fixture-config", "", "telemetrytest/clickhouse/legion.xml")
	fixtureUsers := flag.String("fixture-users", "", "telemetrytest/clickhouse/users.xml")
	before := flag.Int("before", 0, "apply the migrations older than this version; 0 applies all")
	baseState := flag.String("base-state", "", "the state file of a change_base (bazel/change_base.bzl): apply the migrations whose versions the -base-name files have (telemetrytest.MigrateBase)")
	var base []string
	flag.Func("base-name", "the name of a schema file that the change's base has; give it once for each", func(name string) error {
		base = append(base, name)
		return nil
	})
	fill := flag.String("fill", "", "a file of statements the admin login runs after the migrations")
	out := flag.String("out", "", "the directory that receives the fixture backup")
	memory := flag.Int64("memory", 0, "the max_server_memory_usage, in bytes, of the server that migrates and fills the store")
	restore := flag.String("restore", "", "restore this fixture into a new running server")
	holdViews := flag.Bool("hold-views", false, "with -restore: the server holds its refreshable views from its start "+
		"(stop_refreshable_materialized_views_on_startup); start none of them (telemetrytest.RestoreHeldFixture)")
	endpoint := flag.String("url", "", "HTTP URL of the server receiving the fixture")
	checkFresh := flag.Bool("check-fresh", false, "beside the store's own migration, migrate a second server as Dispatch does, with its refreshable views running "+
		"and identities of its own; fail unless the restored store has that store's shape, and write the shape to -out (storeshape.FreshFile)")
	flag.Parse()
	if *holdViews && *restore == "" {
		return errors.New("-hold-views needs -restore")
	}
	if *restore != "" {
		if *endpoint == "" {
			return errors.New("-url is required with -restore")
		}
		if err := awaitServer(*endpoint, nil); err != nil {
			return err
		}
		if *holdViews {
			return telemetrytest.RestoreHeldFixture(context.Background(), *endpoint, *restore)
		}
		return telemetrytest.RestoreFixture(context.Background(), *endpoint, *restore)
	}
	if *memory <= 0 {
		return errors.New("-memory is required: the max_server_memory_usage, in bytes, of the server that migrates and fills the store")
	}
	if *baseState != "" {
		state, err := os.ReadFile(*baseState)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(state)) == "base" && len(base) == 0 {
			return errors.New("the change's base holds no event-store migration, so this store would hold all but the two newest: _SCHEMA in bazel/clickhouse/state.bzl and the paths of @envoy_migrations_base in MODULE.bazel name the directory of the schema files")
		}
	}
	if *checkFresh && (*before > 0 || *baseState != "" || *fill != "") {
		return errors.New("-check-fresh compares a store of every migration, without a fill, with a fresh migration: give none of -before, -base-state and -fill")
	}
	buildStart := time.Now().Unix()
	paths := map[string]*string{"launcher": launcher, "clickhouse": clickhouse, "config": config, "users": users,
		"fixture-config": fixtureConfig, "fixture-users": fixtureUsers, "out": out}
	for name, path := range paths {
		if *path == "" {
			return fmt.Errorf("-%s is required", name)
		}
		absolute, err := filepath.Abs(*path)
		if err != nil {
			return err
		}
		*path = absolute
	}
	if *fill != "" {
		absolute, err := filepath.Abs(*fill)
		if err != nil {
			return err
		}
		*fill = absolute
	}
	logs, err := os.MkdirTemp("", "storestate")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(logs) }()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	count := 7
	if *checkFresh {
		count = 12
	}
	ports, held, err := reservePorts(count)
	if err != nil {
		return err
	}
	defer closePorts(held)
	log, err := os.Create(filepath.Join(logs, "clickhouse.log"))
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	httpPort := ports[0]
	env := []string{"PATH=/usr/bin:/bin", "RUNFILES_DIR=/",
		"CLICKHOUSE=" + *clickhouse, "CLICKHOUSE_CONFIG=" + *config, "CLICKHOUSE_BASE_USERS=" + *users,
		"CLICKHOUSE_FIXTURE_CONFIG=" + *fixtureConfig, "CLICKHOUSE_FIXTURE_USERS=" + *fixtureUsers, "CLICKHOUSE_FIXTURE_REPLICA=",
		"CLICKHOUSE_HTTP_PORT=" + httpPort, "CLICKHOUSE_NATIVE_PORT=" + ports[1],
		"CLICKHOUSE_KEEPER_PORT=" + ports[2], "CLICKHOUSE_RAFT_PORT=" + ports[3], "CLICKHOUSE_MEMORY=" + strconv.FormatInt(*memory, 10),
		"LEGION_REPLICA=", "MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2"}
	env = append(env, "CLICKHOUSE_BACKUP_ROOT="+*out)
	url := "http://127.0.0.1:" + httpPort
	ctx := context.Background()
	admin := eventstoreaccess.NewClient(url, telemetrytest.Admin)
	fresh := &freshStore{done: make(chan struct{})}
	if *checkFresh {
		freshCtx, cancelFresh := context.WithCancel(ctx)
		defer func() {
			cancelFresh()
			<-fresh.done
		}()
		freshLog, err := os.Create(filepath.Join(logs, "fresh-clickhouse.log"))
		if err != nil {
			return err
		}
		defer func() { _ = freshLog.Close() }()
		freshURL := "http://127.0.0.1:" + ports[7]
		freshEnv := slices.DeleteFunc(slices.Clone(env), func(v string) bool {
			name, _, _ := strings.Cut(v, "=")
			return slices.Contains([]string{"CLICKHOUSE_HTTP_PORT", "CLICKHOUSE_NATIVE_PORT", "CLICKHOUSE_KEEPER_PORT", "CLICKHOUSE_RAFT_PORT"}, name)
		})
		freshEnv = append(freshEnv, "CLICKHOUSE_HTTP_PORT="+ports[7], "CLICKHOUSE_NATIVE_PORT="+ports[8], "CLICKHOUSE_KEEPER_PORT="+ports[9],
			"CLICKHOUSE_RAFT_PORT="+ports[10], "CLICKHOUSE_INTERSERVER_PORT="+ports[11], "TEST_TMPDIR="+filepath.Join(logs, "fresh"), "CLICKHOUSE_PAUSE_VIEWS=0")
		go func() {
			defer close(fresh.done)
			fresh.err = serve(*launcher, freshEnv, freshLog, freshURL, func(<-chan error) error {
				var err error
				fresh.shape, err = migrateFresh(freshCtx, freshURL)
				return err
			})
		}()
	} else {
		close(fresh.done)
	}
	migrate := func(<-chan error) error {
		migrationURL, closeProxy, err := fixtureEndpoint(url)
		if err != nil {
			return err
		}
		defer closeProxy()
		buildAdmin := eventstoreaccess.NewClient(migrationURL, telemetrytest.Admin)
		if err := telemetrytest.ResetStore(ctx, buildAdmin, []telemetrytest.Server{{Name: "clickhouse", URL: migrationURL}}); err != nil {
			return err
		}
		schema := eventstoreaccess.NewClient(migrationURL, telemetrytest.Schema)
		switch {
		case *baseState != "":
			_, err = telemetrytest.MigrateBase(ctx, schema, base)
		case *before > 0:
			_, err = telemetrytest.MigrateBefore(ctx, schema, *before)
		default:
			_, err = telemetry.Migrate(ctx, schema, telemetrytest.Unlocked)
		}
		if err != nil {
			return err
		}
		if err := withoutInsertSyncs(ctx, admin); err != nil {
			return err
		}
		boot, err := prepareBackup(ctx, admin)
		if err != nil {
			return err
		}
		if *fill != "" {
			if err := fillStore(ctx, buildAdmin, *fill); err != nil {
				return err
			}
		}
		return writeBackup(ctx, admin, *out, boot, buildStart)
	}
	source := append(slices.Clone(env), "TEST_TMPDIR="+filepath.Join(logs, "source"),
		"CLICKHOUSE_INTERSERVER_PORT="+ports[4], "CLICKHOUSE_PAUSE_VIEWS=1")
	if err := serve(*launcher, source, log, url, migrate); err != nil {
		return err
	}
	settings := filepath.Join(logs, "restored", "clickhouse-"+httpPort, "config.d")
	if err := os.MkdirAll(settings, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(settings, "hold-merges.xml"), []byte(mergesHeld), 0o644); err != nil {
		return err
	}
	env = append(env, "TEST_TMPDIR="+filepath.Join(logs, "restored"))
	restoreEnv := append(slices.Clone(env), "CLICKHOUSE_INTERSERVER_PORT="+ports[5], "CLICKHOUSE_PAUSE_VIEWS=1")
	if err := serve(*launcher, restoreEnv, log, url, func(<-chan error) error {
		if err := requireMergesHeld(ctx, admin); err != nil {
			return err
		}
		if err := telemetrytest.RestoreFixture(ctx, url, *out); err != nil {
			return err
		}
		if !*checkFresh {
			return nil
		}
		return fresh.match(ctx, admin, *out)
	}); err != nil {
		return err
	}
	restart := append(env, "CLICKHOUSE_INTERSERVER_PORT="+ports[6])
	return serve(*launcher, restart, log, url, func(ended <-chan error) error { return settle(ctx, admin, ended) })
}

func fillStore(ctx context.Context, admin *eventstoreaccess.Client, path string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("fill the store from %s: %w", path, err)
		}
	}
	return nil
}

func requireMergesHeld(ctx context.Context, admin *eventstoreaccess.Client) error {
	limit, err := admin.Query(ctx, "SELECT value FROM system.replicated_merge_tree_settings WHERE name = 'max_replicated_merges_in_queue' FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("read the restored server's merge limit: %w", err)
	}
	if limit = strings.TrimSpace(limit); limit != "0" {
		return fmt.Errorf("the restored server holds max_replicated_merges_in_queue at %q, want 0: it did not read hold-merges.xml", limit)
	}
	return nil
}

func settle(ctx context.Context, admin *eventstoreaccess.Client, ended <-chan error) error {
	if err := await(ctx, ended, "the events database to take DDL after its restart", func(ctx context.Context) (bool, error) {
		return telemetrytest.PrebuiltStoreReady(ctx, admin)
	}); err != nil {
		return err
	}
	broken, err := admin.Query(ctx, "SELECT name FROM system.databases WHERE name LIKE 'events\\_broken%' FORMAT TabSeparated")
	if err != nil {
		return err
	}
	if broken != "" {
		return fmt.Errorf("the restart's replica recovery moved tables aside: %s", broken)
	}
	return nil
}

func serve(launcher string, env []string, log *os.File, url string, work func(ended <-chan error) error) error {
	server := exec.Command("bash", launcher)
	server.Env = env
	server.Stdout, server.Stderr = log, log
	if err := server.Start(); err != nil {
		return fmt.Errorf("start ClickHouse: %w", err)
	}
	ended := make(chan error, 1)
	go func() {
		defer close(ended)
		ended <- server.Wait()
	}()
	err := awaitServer(url, ended)
	if err == nil {
		err = work(ended)
	}
	http.DefaultClient.CloseIdleConnections()
	if err != nil {
		_ = server.Process.Kill()
		<-ended
		return withLog(err, log.Name())
	}
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case err := <-ended:
		if err != nil {
			return withLog(fmt.Errorf("stop ClickHouse: %w", err), log.Name())
		}
	case <-time.After(2 * time.Minute):
		_ = server.Process.Kill()
		<-ended
		return withLog(errors.New("ClickHouse did not stop within 2 minutes of SIGTERM"), log.Name())
	}
	return nil
}

func awaitServer(url string, ended <-chan error) error {
	client := http.Client{Timeout: time.Second}
	request, err := http.NewRequest(http.MethodGet, url+"/ping", nil)
	if err != nil {
		return fmt.Errorf("prepare ClickHouse /ping: %w", err)
	}
	var lastPing error
	err = await(context.Background(), ended, "ClickHouse to answer /ping", func(ctx context.Context) (bool, error) {
		response, err := client.Do(request.WithContext(ctx))
		if err != nil {
			lastPing = err
			return false, nil
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			return true, nil
		}
		lastPing = fmt.Errorf("HTTP %s", response.Status)
		return false, nil
	})
	if errors.Is(err, context.DeadlineExceeded) && lastPing != nil {
		return fmt.Errorf("%w; last /ping: %v", err, lastPing)
	}
	return err
}

func await(parent context.Context, ended <-chan error, fact string, read func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for %s: %w", fact, err)
		}
		select {
		case err := <-ended:
			return fmt.Errorf("ClickHouse ended while waiting for %s: %v", fact, err)
		default:
		}
		ready, err := read(ctx)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		retry := time.NewTimer(100 * time.Millisecond)
		select {
		case err := <-ended:
			retry.Stop()
			return fmt.Errorf("ClickHouse ended while waiting for %s: %v", fact, err)
		case <-ctx.Done():
			retry.Stop()
		case <-retry.C:
		}
	}
}

func reservePorts(count int) ([]string, []int, error) {
	ports := make([]string, count)
	var held []int
	for i := range ports {
		fd, port, err := telemetrytest.ReservePort(&syscall.SockaddrInet6{})
		if errors.Is(err, syscall.EAFNOSUPPORT) {
			fd, port, err = telemetrytest.ReservePort(&syscall.SockaddrInet4{})
		}
		if err != nil {
			closePorts(held)
			return nil, nil, err
		}
		held = append(held, fd)
		ports[i] = strconv.Itoa(port)
	}
	return ports, held, nil
}

func closePorts(held []int) {
	for _, fd := range held {
		_ = syscall.Close(fd)
	}
}

type freshStore struct {
	done  chan struct{}
	shape map[string]string
	err   error
}

func migrateFresh(ctx context.Context, url string) (map[string]string, error) {
	admin := eventstoreaccess.NewClient(url, telemetrytest.Admin)
	if err := telemetrytest.ResetStore(ctx, admin, []telemetrytest.Server{{Name: "fresh", URL: url}}); err != nil {
		return nil, err
	}
	if _, err := telemetry.Migrate(ctx, eventstoreaccess.NewClient(url, telemetrytest.Schema), telemetrytest.Unlocked); err != nil {
		return nil, fmt.Errorf("migrate the fresh store: %w", err)
	}
	views, err := admin.Query(ctx, "SELECT view FROM system.view_refreshes WHERE database = 'events' ORDER BY view FORMAT TabSeparated")
	if err != nil {
		return nil, fmt.Errorf("list the fresh store's refreshable views: %w", err)
	}
	for _, view := range strings.Fields(views) {
		if err := admin.Exec(ctx, "SYSTEM REFRESH VIEW events.`"+view+"`"); err != nil {
			return nil, fmt.Errorf("refresh %s in the fresh store after its migration: %w", view, err)
		}
	}
	return storeshape.Read(ctx, admin)
}

func (fresh *freshStore) match(ctx context.Context, admin *eventstoreaccess.Client, out string) error {
	restored, err := storeshape.Read(ctx, admin)
	if err != nil {
		return err
	}
	<-fresh.done
	if fresh.err != nil {
		return fmt.Errorf("the fresh store to compare with: %w", fresh.err)
	}
	if differences := storeshape.Differences(restored, fresh.shape); len(differences) != 0 {
		return fmt.Errorf("%d of %d items of the restored store differ from a fresh migration:\n%s", len(differences), len(fresh.shape), strings.Join(differences, "\n"))
	}
	data, err := json.MarshalIndent(fresh.shape, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, storeshape.FreshFile), data, 0o644)
}

func withoutInsertSyncs(ctx context.Context, admin *eventstoreaccess.Client) error {
	tables, err := admin.Query(ctx, "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' ORDER BY name FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("list the store's tables: %w", err)
	}
	for _, table := range strings.Fields(tables) {
		statement := "ALTER TABLE events.`" + table + "` MODIFY SETTING fsync_after_insert = 0, fsync_part_directory = 0, old_parts_lifetime = 481"
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("turn off the store's insert syncs: %s: %w", statement, err)
		}
	}
	return nil
}

func withLog(err error, path string) error {
	text, readErr := os.ReadFile(path)
	if readErr != nil {
		return err
	}
	if len(text) > 4000 {
		text = text[len(text)-4000:]
	}
	return fmt.Errorf("%w; ClickHouse's log ends: %s", err, text)
}
