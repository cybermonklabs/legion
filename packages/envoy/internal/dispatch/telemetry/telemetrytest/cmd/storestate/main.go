package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	out := flag.String("out", "", "the directory that receives the fixture backup")
	restore := flag.String("restore", "", "restore this fixture into a new running server")
	endpoint := flag.String("url", "", "HTTP URL of the server receiving the fixture")
	flag.Parse()
	if *restore != "" {
		if *endpoint == "" {
			return errors.New("-url is required with -restore")
		}
		if err := awaitServer(*endpoint, nil); err != nil {
			return err
		}
		return restoreBackup(context.Background(), *endpoint, *restore)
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
	ports, releasePorts, err := reserveBuildPorts(7)
	if err != nil {
		return err
	}
	defer releasePorts()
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
		"CLICKHOUSE_KEEPER_PORT=" + ports[2], "CLICKHOUSE_RAFT_PORT=" + ports[3], "CLICKHOUSE_MEMORY=858993459",
		"LEGION_REPLICA=", "MALLOC_CONF=dirty_decay_ms:0,percpu_arena:disabled,narenas:2"}
	env = append(env, "CLICKHOUSE_BACKUP_ROOT="+*out)
	url := "http://127.0.0.1:" + httpPort
	ctx := context.Background()
	admin := telemetry.NewClient(url, telemetrytest.Admin)
	migrate := func() error {
		migrationURL, closeProxy, err := fixtureEndpoint(url)
		if err != nil {
			return err
		}
		defer closeProxy()
		buildAdmin := telemetry.NewClient(migrationURL, telemetrytest.Admin)
		if err := telemetrytest.ResetStore(ctx, buildAdmin, []helper.Server{{Name: "clickhouse", URL: migrationURL}}); err != nil {
			return err
		}
		schema := telemetry.NewClient(migrationURL, telemetrytest.Schema)
		if *before > 0 {
			_, err = telemetry.MigrateBefore(ctx, schema, *before)
		} else {
			_, err = telemetry.Migrate(ctx, schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
		}
		if err != nil {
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
	env = append(env, "TEST_TMPDIR="+filepath.Join(logs, "restored"))
	restoreEnv := append(slices.Clone(env), "CLICKHOUSE_INTERSERVER_PORT="+ports[5], "CLICKHOUSE_PAUSE_VIEWS=1")
	if err := serve(*launcher, restoreEnv, log, url, func() error { return restoreBackup(ctx, url, *out) }); err != nil {
		return err
	}
	restart := append(env, "CLICKHOUSE_INTERSERVER_PORT="+ports[6])
	return serve(*launcher, restart, log, url, func() error { return settle(ctx, admin) })
}

func fillStore(ctx context.Context, admin *telemetry.Client, path string) error {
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

func settle(ctx context.Context, admin *telemetry.Client) error {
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

func serve(launcher string, env []string, log *os.File, url string, work func() error) error {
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
		err = work()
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

func reserveBuildPorts(count int) ([]string, func(), error) {
	raw, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return nil, nil, fmt.Errorf("read the kernel's ephemeral port range: %w", err)
	}
	var low, high int
	if _, err := fmt.Sscan(string(raw), &low, &high); err != nil || low < 1 || high < low || high > 65535 {
		return nil, nil, fmt.Errorf("invalid kernel ephemeral port range %q", raw)
	}
	const first, last = 1024, 65535
	below := max(0, low-first)
	above := max(first, high+1)
	available := below + max(0, last-above+1)
	if available < count {
		return nil, nil, fmt.Errorf("no room for %d fixture ports outside the kernel's ephemeral range", count)
	}
	ports := make([]string, 0, count)
	leases := make([]*net.UDPConn, 0, count)
	release := func() {
		for _, lease := range leases {
			_ = lease.Close()
		}
	}
	keep := false
	defer func() {
		if !keep {
			release()
		}
	}()
	host := net.IPv4(127, 0, 0, 1)
	for range count * 64 {
		number := rand.IntN(available)
		if number < below {
			number += first
		} else {
			number += above - below
		}
		lease, err := net.ListenUDP("udp4", &net.UDPAddr{IP: host, Port: number})
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("lease fixture port %d: %w", number, err)
		}
		tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: host, Port: number})
		if err != nil {
			_ = lease.Close()
			if errors.Is(err, syscall.EADDRINUSE) {
				continue
			}
			return nil, nil, fmt.Errorf("check fixture port %d: %w", number, err)
		}
		_ = tcp.Close()
		leases = append(leases, lease)
		ports = append(ports, strconv.Itoa(number))
		if len(ports) == count {
			keep = true
			return ports, release, nil
		}
	}
	return nil, nil, fmt.Errorf("leased %d of %d requested fixture ports outside the kernel's ephemeral range", len(ports), count)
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
