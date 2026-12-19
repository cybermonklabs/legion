package telemetrytest

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// Connect is the reader's ClickHouse login: a user of the role legion_bus_writer, which the
// migrations make and which may insert into events.bus_in alone, as a deployment makes its
// reader's user. StartReader makes it.
var Connect = telemetry.Login{User: "legion_connect", Password: "connect"}

// The NATS user and password the reader is given. The test's NATS server asks for no credential
// and takes any; the reader's configuration refuses to start with both empty.
const (
	readerNATSUser     = "clickhouse"
	readerNATSPassword = "unchecked"
)

// readerStartDeadline bounds the reader's start until its HTTP server answers /ping: Redpanda
// Connect answers within a few seconds of its start, its image's pull aside, so a minute is a
// reader that will not start.
const readerStartDeadline = time.Minute

// readerStopDeadline bounds a stopped reader's end: the configuration's shutdown_timeout is 30 s,
// after which Redpanda Connect ends on its own, so a reader still running 45 s after SIGTERM is
// killed.
const readerStopDeadline = 45 * time.Second

// The reader container's limits (docs/testing/containers-a-test-starts.md): one process reading a
// few hundred small messages.
const (
	readerNanoCPUs = 500_000_000
	readerMemory   = 256 << 20
)

// readerSetup is how a store runs its reader: the binary it runs as a subprocess, or else the image
// it runs in a container, on the store's network where the store runs its own servers and on the
// host's network where it was given running servers; the configuration it runs on, the schema's
// own where empty; the NATS servers and ClickHouse's native interface as the reader reaches them;
// and the file every reader of the store logs to.
type readerSetup struct {
	binary, image             string
	config                    []byte
	network                   *testcontainers.DockerNetwork
	natsURL, clickHouseNative string
	log                       string
}

// runningReader is a reader that runs: stop ends it and waits until it has.
type runningReader struct {
	stop func(t testing.TB)
}

// StartReader starts the store's reader: Redpanda Connect on the configuration the schema ships
// (telemetry.ReaderConfig), or the one Options.ReaderConfig gives, bound to the store's durables
// and inserting as Connect, which it makes if the server lacks it and grants legion_bus_writer, so
// the migrations must have applied. It runs Options.ReaderBinary as a subprocess where one is
// given, and Options.ReaderImage (ReaderImage by default) in a container otherwise; it returns
// once the reader's HTTP server answers, and the reader runs until StopReader or the test's end.
// Every reader of the store logs to one file, ReaderLog.
func (s *Store) StartReader(t testing.TB) {
	t.Helper()
	if s.running != nil {
		t.Fatal("start the store's reader: it already runs")
	}
	admin := s.Client(Admin)
	for _, statement := range []string{
		"CREATE USER IF NOT EXISTS " + Connect.User + " IDENTIFIED WITH sha256_password BY '" + Connect.Password + "'",
		"GRANT legion_bus_writer TO " + Connect.User,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the reader's login: %s: %v", statement, err)
		}
	}
	config, text := filepath.Join(t.TempDir(), "redpanda-connect.yaml"), s.reader.config
	if len(text) == 0 {
		text = telemetry.ReaderConfig
	}
	if err := os.WriteFile(config, text, 0o644); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(s.reader.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var reader *runningReader
	if s.reader.binary != "" {
		reader = s.startReaderProcess(t, config, log)
	} else {
		reader = s.startReaderContainer(t, config, log)
	}
	s.running = reader
	t.Cleanup(func() {
		if s.running == reader {
			s.StopReader(t)
		}
	})
}

// StopReader stops the store's reader and waits until it has ended, for a test that needs the
// reader absent; StartReader starts it again.
func (s *Store) StopReader(t testing.TB) {
	t.Helper()
	if s.running == nil {
		t.Fatal("stop the store's reader: none runs")
	}
	reader := s.running
	s.running = nil
	reader.stop(t)
}

// ReaderLog is everything every reader of the store has written so far, in order.
func (s *Store) ReaderLog(t testing.TB) string {
	t.Helper()
	text, err := os.ReadFile(s.reader.log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(text)
}

// readerEnv is the reader's environment, its HTTP server at address.
func (s *Store) readerEnv(t testing.TB, address string) map[string]string {
	t.Helper()
	if s.reader.natsURL == "" || s.reader.clickHouseNative == "" {
		t.Fatalf("start the store's reader: it needs the NATS servers (%q) and ClickHouse's native interface (%q) as it reaches them; a store given running servers takes them from Options.NATSURL and Options.ClickHouseNative", s.reader.natsURL, s.reader.clickHouseNative)
	}
	return map[string]string{
		"LEGION_READER_NATS_URLS":           s.reader.natsURL,
		"LEGION_READER_NATS_USER":           readerNATSUser,
		"LEGION_READER_NATS_PASSWORD":       readerNATSPassword,
		"LEGION_READER_CLICKHOUSE_ADDRESS":  s.reader.clickHouseNative,
		"LEGION_READER_CLICKHOUSE_USER":     Connect.User,
		"LEGION_READER_CLICKHOUSE_PASSWORD": Connect.Password,
		"LEGION_READER_HTTP_ADDRESS":        address,
	}
}

// startReaderProcess runs the reader binary on config, its output appended to log.
func (s *Store) startReaderProcess(t testing.TB, config string, log *os.File) *runningReader {
	t.Helper()
	address := freeAddress(t)
	command := exec.Command(s.reader.binary, "run", config)
	command.Env = os.Environ()
	for name, value := range s.readerEnv(t, address) {
		command.Env = append(command.Env, name+"="+value)
	}
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		_ = log.Close()
		t.Fatalf("start the reader %s: %v", s.reader.binary, err)
	}
	ended := make(chan struct{})
	var waited error
	go func() {
		waited = command.Wait()
		_ = log.Close()
		close(ended)
	}()
	stop := func(t testing.TB) {
		t.Helper()
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(readerStopDeadline):
			_ = command.Process.Kill()
			<-ended
			t.Errorf("the reader ran on %s after SIGTERM, so it was killed", readerStopDeadline)
		}
	}
	if err := awaitReader(address, ended, &waited); err != nil {
		stop(t)
		t.Fatalf("start the reader %s: %v\nits log:\n%s", s.reader.binary, err, s.ReaderLog(t))
	}
	return &runningReader{stop: stop}
}

// startReaderContainer runs the reader image on config, its output appended to log: on the store's
// network, where it reaches the servers by their aliases, or, for a store given running servers,
// on the host's.
func (s *Store) startReaderContainer(t testing.TB, config string, log *os.File) *runningReader {
	t.Helper()
	ctx := t.Context()
	address := "0.0.0.0:4195"
	host := limited(readerNanoCPUs, readerMemory)
	options := []testcontainers.ContainerCustomizer{
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: config, ContainerFilePath: "/connect.yaml", FileMode: 0o644}),
		testcontainers.WithCmd("run", "/connect.yaml"),
		testcontainers.WithLogConsumers(logTo{log}),
	}
	if s.reader.network != nil {
		options = append(options, network.WithNetwork([]string{"reader"}, s.reader.network), testcontainers.WithExposedPorts("4195/tcp"))
	} else {
		address = freeAddress(t)
		host = func(hostConfig *container.HostConfig) {
			limited(readerNanoCPUs, readerMemory)(hostConfig)
			hostConfig.NetworkMode = "host"
		}
	}
	options = append(options, testcontainers.WithEnv(s.readerEnv(t, address)), testcontainers.WithHostConfigModifier(host))
	reader, err := testcontainers.Run(ctx, s.reader.image, options...)
	stop := func(t testing.TB) {
		t.Helper()
		if err := testcontainers.TerminateContainer(reader); err != nil {
			t.Errorf("stop the reader's container: %v", err)
		}
		_ = log.Close()
	}
	if err != nil {
		stop(t)
		t.Fatalf("start the reader's container from %s: %v", s.reader.image, err)
	}
	if s.reader.network != nil {
		endpoint, err := reader.PortEndpoint(ctx, "4195/tcp", "")
		if err != nil {
			stop(t)
			t.Fatalf("read the reader's address: %v", err)
		}
		address = endpoint
	}
	if err := awaitReader(address, nil, nil); err != nil {
		stop(t)
		t.Fatalf("start the reader's container from %s: %v\nits log:\n%s", s.reader.image, err, s.ReaderLog(t))
	}
	return &runningReader{stop: stop}
}

// logTo appends a container's output to a file.
type logTo struct{ file *os.File }

func (l logTo) Accept(line testcontainers.Log) { _, _ = l.file.Write(line.Content) }

// awaitReader waits until the reader's HTTP server at address answers /ping, for at most
// readerStartDeadline, and fails early where ended, closed at a subprocess's end with its wait's
// error in waited, comes first.
func awaitReader(address string, ended <-chan struct{}, waited *error) error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(readerStartDeadline)
	for time.Now().Before(deadline) {
		select {
		case <-ended:
			return fmt.Errorf("it ended before it answered /ping: %v", *waited)
		default:
		}
		if answer, err := client.Get("http://" + address + "/ping"); err == nil {
			_ = answer.Body.Close()
			if answer.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("it did not answer /ping at %s within %s", address, readerStartDeadline)
}

// freeAddress is an address on 127.0.0.1 no listener holds now, for a reader's HTTP server.
func freeAddress(t testing.TB) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}
