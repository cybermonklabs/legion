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
	memory := flag.Int64("memory", 858993459, "max_server_memory_usage")
	flag.Parse()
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
	migrate := func() error {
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
		if err != nil || *fill == "" {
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
		fmt.Fprintf(os.Stderr, "MEASURE cap=%d after-migrations %s\n", *memory, memoryLine(ctx, admin))
		for i, statement := range statements {
			stop := make(chan struct{})
			peak := make(chan int64)
			go sample(ctx, admin, stop, peak)
			started := time.Now()
			err := admin.Exec(ctx, statement)
			close(stop)
			high := <-peak
			fmt.Fprintf(os.Stderr, "MEASURE cap=%d statement=%d seconds=%.1f peak_tracked=%d failed=%t\n", *memory, i+1, time.Since(started).Seconds(), high, err != nil)
			if err != nil {
				return fmt.Errorf("fill the store from %s: %w", *fill, err)
			}
		}
		fmt.Fprintf(os.Stderr, "MEASURE cap=%d after-fill %s\n", *memory, memoryLine(ctx, admin))
		if err := admin.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
			return err
		}
		rows, err := admin.Query(ctx, "SELECT left(query, 48), memory_usage, query_duration_ms FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'Insert' ORDER BY event_time_microseconds FORMAT TabSeparated")
		fmt.Fprintf(os.Stderr, "MEASURE cap=%d query_log (query, memory_usage, ms):\n%s(err %v)\n", *memory, rows, err)
		return nil
	}
	settle := func() error {
		deadline := time.Now().Add(2 * time.Minute)
		for {
			ready, err := telemetrytest.PrebuiltStoreReady(ctx, admin)
			if err != nil {
				return err
			}
			if ready {
				break
			}
			if time.Now().After(deadline) {
				return errors.New("the events database did not take DDL within 2 minutes of its restart")
			}
			time.Sleep(100 * time.Millisecond)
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
	for _, work := range []func() error{migrate, settle} {
		if err := serve(*launcher, env, log, url, work); err != nil {
			return err
		}
	}
	return keep(filepath.Join(*out, "clickhouse-"+ports[0]), *out)
}

func serve(launcher string, env []string, log *os.File, url string, work func() error) error {
	server := exec.Command("bash", launcher)
	server.Env = env
	server.Stdout, server.Stderr = log, log
	if err := server.Start(); err != nil {
		return fmt.Errorf("start ClickHouse: %w", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- server.Wait() }()
	err := awaitServer(url, ended)
	if err == nil {
		err = work()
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
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case err := <-ended:
			return fmt.Errorf("ClickHouse ended before it answered /ping: %v", err)
		default:
		}
		if response, err := client.Get(url + "/ping"); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("ClickHouse did not answer /ping within 2 minutes")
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

func sample(ctx context.Context, admin *telemetry.Client, stop <-chan struct{}, peak chan<- int64) {
	var high int64
	for {
		select {
		case <-stop:
			peak <- high
			return
		default:
		}
		text, err := admin.Query(ctx, "SELECT value FROM system.metrics WHERE metric = 'MemoryTracking' FORMAT TabSeparated")
		if err == nil {
			if value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil && value > high {
				high = value
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func memoryLine(ctx context.Context, admin *telemetry.Client) string {
	text, err := admin.Query(ctx, "SELECT metric, value FROM system.asynchronous_metrics WHERE metric IN ('MemoryResident', 'MemoryResidentMax', 'jemalloc.resident', 'jemalloc.allocated') "+
		"UNION ALL SELECT metric, value FROM system.metrics WHERE metric = 'MemoryTracking' FORMAT TabSeparated")
	if err != nil {
		return err.Error()
	}
	return strings.Join(strings.Fields(text), " ")
}
