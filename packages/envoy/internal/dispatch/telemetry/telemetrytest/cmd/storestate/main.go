package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
)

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
	fill := flag.String("fill", "", "a file of statements the admin login runs after the migrations")
	out := flag.String("out", "", "the directory that receives data, access and keeper")
	memory := flag.Int64("memory", 0, "the max_server_memory_usage, in bytes, of the server that migrates and fills the store")
	flag.Parse()
	if *memory <= 0 {
		return errors.New("-memory is required: the max_server_memory_usage, in bytes, of the server that migrates and fills the store")
	}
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
	ports, err := freePorts(5)
	if err != nil {
		return err
	}
	log, err := os.Create(filepath.Join(logs, "clickhouse.log"))
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	env := []string{"PATH=/usr/bin:/bin", "RUNFILES_DIR=/", "TEST_TMPDIR=" + *out,
		"CLICKHOUSE=" + *clickhouse, "CLICKHOUSE_CONFIG=" + *config, "CLICKHOUSE_BASE_USERS=" + *users,
		"CLICKHOUSE_FIXTURE_CONFIG=" + *fixtureConfig, "CLICKHOUSE_FIXTURE_USERS=" + *fixtureUsers, "CLICKHOUSE_FIXTURE_REPLICA=",
		"CLICKHOUSE_HTTP_PORT=" + ports[0], "CLICKHOUSE_NATIVE_PORT=" + ports[1], "CLICKHOUSE_INTERSERVER_PORT=" + ports[2],
		"CLICKHOUSE_KEEPER_PORT=" + ports[3], "CLICKHOUSE_RAFT_PORT=" + ports[4], "CLICKHOUSE_MEMORY=" + strconv.FormatInt(*memory, 10),
		"LEGION_REPLICA=", "MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2"}
	url := "http://127.0.0.1:" + ports[0]
	ctx := context.Background()
	admin := telemetry.NewClient(url, telemetrytest.Admin)
	migrate := func(<-chan error) error {
		if err := telemetrytest.ResetStore(ctx, admin, []helper.Server{{Name: "clickhouse", URL: url}}); err != nil {
			return err
		}
		schema := telemetry.NewClient(url, telemetrytest.Schema)
		var err error
		if *before > 0 {
			_, err = telemetry.MigrateBefore(ctx, schema, *before)
		} else {
			_, err = telemetry.Migrate(ctx, schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
		}
		if err != nil {
			return err
		}
		if err := withoutInsertSyncs(ctx, admin); err != nil || *fill == "" {
			return err
		}
		text, err := os.ReadFile(*fill)
		if err != nil {
			return err
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			return err
		}
		for _, statement := range statements {
			if err := admin.Exec(ctx, statement); err != nil {
				return fmt.Errorf("fill the store from %s: %w", *fill, err)
			}
		}
		return nil
	}
	settle := func(ended <-chan error) error {
		if err := await(ended, "taken DDL in the events database after its restart", func(ctx context.Context) (bool, error) {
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
	for _, work := range []func(<-chan error) error{migrate, settle} {
		if err := serve(*launcher, env, log, url, work); err != nil {
			return err
		}
	}
	return keep(filepath.Join(*out, "clickhouse-"+ports[0]), *out)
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
		ended <- server.Wait()
		close(ended)
	}()
	err := awaitServer(url, ended)
	if err == nil {
		err = work(ended)
	}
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
	return await(ended, "answered /ping", func(ctx context.Context) (bool, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/ping", nil)
		if err != nil {
			return false, err
		}
		response, err := client.Do(request)
		if err != nil {
			return false, err
		}
		return response.StatusCode == http.StatusOK, response.Body.Close()
	})
}

func await(ended <-chan error, fact string, read func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pace := time.NewTicker(100 * time.Millisecond)
	defer pace.Stop()
	for {
		held, err := read(ctx)
		if held {
			return nil
		}
		if err == nil {
			err = errors.New("not yet")
		}
		var refused *telemetry.Error
		if errors.As(err, &refused) {
			return err
		}
		select {
		case end := <-ended:
			return fmt.Errorf("ClickHouse ended before it had %s: %v", fact, end)
		case <-ctx.Done():
			return fmt.Errorf("ClickHouse had not %s within 2 minutes; the last read: %v", fact, err)
		case <-pace.C:
		}
	}
}

func keep(server, out string) error {
	if err := os.RemoveAll(filepath.Join(server, "data", "preprocessed_configs")); err != nil {
		return err
	}
	err := filepath.WalkDir(server, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Type()&fs.ModeSymlink == 0 {
			return err
		}
		return os.Remove(path)
	})
	if err != nil {
		return err
	}
	for _, name := range []string{"data", "access", "keeper"} {
		if err := os.Rename(filepath.Join(server, name), filepath.Join(out, name)); err != nil {
			return err
		}
	}
	return os.RemoveAll(server)
}

func freePorts(count int) ([]string, error) {
	ports := make([]string, 0, count)
	listeners := make([]net.Listener, 0, count)
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for range count {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, listener)
		ports = append(ports, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	}
	return ports, nil
}

func withoutInsertSyncs(ctx context.Context, admin *telemetry.Client) error {
	tables, err := admin.Query(ctx, "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' ORDER BY name FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("list the store's tables: %w", err)
	}
	for _, table := range strings.Fields(tables) {
		statement := "ALTER TABLE events.`" + table + "` MODIFY SETTING fsync_after_insert = 0, fsync_part_directory = 0"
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
