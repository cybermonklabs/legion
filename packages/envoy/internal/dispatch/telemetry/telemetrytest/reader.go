package telemetrytest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testwait"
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

// readerSetup is how a store runs its reader: the binary it runs as a subprocess, or else the image
// it runs in a container ("" for the store image helper's), on the network of the store whose id
// store is where the store runs its own servers and on the host's network where it was given
// running servers (store ""); the NATS servers and ClickHouse's native interface as the reader
// reaches them; and the file every reader of the store logs to.
type readerSetup struct {
	binary, image             string
	store                     string
	natsURL, clickHouseNative string
	log                       string
}

// runningReader is a reader that runs: stop ends it and waits until it has, and kill ends it with
// SIGKILL, no shutdown at all, and waits until it has.
type runningReader struct {
	stop, kill func(t testing.TB)
	address    string
}

// StartReader starts the store's reader: Redpanda Connect on the configuration the schema ships
// (telemetry.ReaderConfig), bound to the store's durables and inserting as Connect, which it makes
// if the server lacks it and grants legion_bus_writer, so the migrations must have applied. It runs
// Options.ReaderBinary as a subprocess where one is given, and Options.ReaderImage (the store
// image helper's by default) in a container otherwise; it returns once the reader's HTTP server
// answers, and the reader runs until StopReader, KillReader or the test's end. Every reader of the
// store logs to one file, ReaderLog.
func (s *Store) StartReader(t testing.TB) {
	t.Helper()
	s.StartReaderOn(t, append([]byte("metrics:\n  json_api: {}\n"), telemetry.ReaderConfig...))
}

// StartReaderOn is StartReader on config in place of the configuration the schema ships, for a
// control that runs a reader configured otherwise.
func (s *Store) StartReaderOn(t testing.TB, config []byte) {
	t.Helper()
	s.startReader(t, config, s.reader.clickHouseNative)
}

// StartReaderAt is StartReader with the reader pointed at the store's server name alone, by the
// name that server answers to alone, in place of the one every server answers to: a control's
// reader, which the other server's being up does not help.
func (s *Store) StartReaderAt(t testing.TB, name string) {
	t.Helper()
	server := s.server(t, name)
	address := server.Native
	if s.reader.store != "" {
		address = net.JoinHostPort(server.Name, "9000")
	}
	s.startReader(t, telemetry.ReaderConfig, address)
}

// grantWriter gives the ClickHouse reader login the role that inserts into events.bus_in.
func (s *Store) grantWriter(t testing.TB) {
	t.Helper()
	admin := s.Client(Admin)
	for _, statement := range []string{
		"CREATE USER IF NOT EXISTS " + Connect.User + " IDENTIFIED WITH sha256_password BY '" + Connect.Password + "'",
		"GRANT legion_bus_writer TO " + Connect.User,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the reader's login: %s: %v", statement, err)
		}
	}
}

// startReader starts the store's reader on config, inserting through the ClickHouse native
// address clickHouse as the reader reaches it.
func (s *Store) startReader(t testing.TB, config []byte, clickHouse string) {
	t.Helper()
	if s.running != nil {
		t.Fatal("start the store's reader: it already runs")
	}
	s.grantWriter(t)
	path := filepath.Join(t.TempDir(), "redpanda-connect.yaml")
	if err := os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}
	var reader *runningReader
	if s.reader.binary != "" {
		log, err := os.OpenFile(s.reader.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		reader = s.startReaderProcess(t, path, clickHouse, log)
	} else {
		reader = s.startReaderContainer(t, path, clickHouse)
	}
	s.running = reader
	t.Cleanup(func() {
		if s.running == reader {
			s.StopReader(t)
			if t.Failed() {
				t.Log(s.readerLogSummary(t))
			}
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

// KillReader kills the store's reader's process with SIGKILL, as a pod's container is killed, so
// it neither ends its inserts nor acknowledges what it read, and waits until it has ended;
// StartReader starts a new one, as the pod's restart does.
func (s *Store) KillReader(t testing.TB) {
	t.Helper()
	if s.running == nil {
		t.Fatal("kill the store's reader: none runs")
	}
	reader := s.running
	s.running = nil
	reader.kill(t)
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

func (s *Store) readerLogSummary(t testing.TB) string {
	t.Helper()
	const tail = 40
	lines := strings.Split(strings.TrimRight(s.ReaderLog(t), "\n"), "\n")
	return fmt.Sprintf("the reader's last %d log lines:\n%s", min(len(lines), tail), strings.Join(lines[max(0, len(lines)-tail):], "\n"))
}

// readerEnv is the reader's environment, its HTTP server at address and ClickHouse's native
// interface at clickHouse.
func (s *Store) readerEnv(t testing.TB, address, clickHouse string) map[string]string {
	t.Helper()
	if s.reader.natsURL == "" || clickHouse == "" {
		t.Fatalf("start the store's reader: it needs the NATS servers (%q) and ClickHouse's native interface (%q) as it reaches them; a store given running servers takes them from Options.NATSURL and Options.ClickHouseNative", s.reader.natsURL, clickHouse)
	}
	return map[string]string{
		"LEGION_READER_NATS_URLS":           s.reader.natsURL,
		"LEGION_READER_NATS_USER":           readerNATSUser,
		"LEGION_READER_NATS_PASSWORD":       readerNATSPassword,
		"LEGION_READER_CLICKHOUSE_ADDRESS":  clickHouse,
		"LEGION_READER_CLICKHOUSE_USER":     Connect.User,
		"LEGION_READER_CLICKHOUSE_PASSWORD": Connect.Password,
		"LEGION_READER_HTTP_ADDRESS":        address,
	}
}

// startReaderProcess runs the reader binary on config, inserting through clickHouse, its output
// appended to log.
func (s *Store) startReaderProcess(t testing.TB, config, clickHouse string, log *os.File) *runningReader {
	t.Helper()
	address := freeAddress(t)
	command := exec.Command(s.reader.binary, "run", config)
	command.Env = os.Environ()
	for name, value := range s.readerEnv(t, address, clickHouse) {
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
	kill := func(t testing.TB) {
		t.Helper()
		_ = command.Process.Kill()
		<-ended
	}
	if err := awaitReader(t, address, ended, &waited); err != nil {
		stop(t)
		t.Fatalf("start the reader %s: %v\nits log:\n%s", s.reader.binary, err, s.ReaderLog(t))
	}
	return &runningReader{stop: stop, kill: kill, address: address}
}

// startReaderContainer has the store image helper run the reader image on config, inserting
// through clickHouse, its output appended to the store's reader log: on the store's network,
// where it reaches the servers by their aliases and serves at 0.0.0.0:4195, or, for a store given
// running servers, on the host's, at an address of its own.
func (s *Store) startReaderContainer(t testing.TB, config, clickHouse string) *runningReader {
	t.Helper()
	address := "0.0.0.0:4195"
	if s.reader.store == "" {
		address = freeAddress(t)
	}
	image := cmp.Or(s.reader.image, "the store image helper's reader image")
	started := startContainers(t, helper.StartArgs{Kind: helper.KindReader, Store: s.reader.store, ReaderImage: s.reader.image,
		ReaderConfig: config, Env: s.readerEnv(t, address, clickHouse), Log: s.reader.log}, "the reader's container from "+image)
	stop := func(t testing.TB) {
		t.Helper()
		stopContainers(t, started.ID, "the reader's container")
	}
	// A killed container is removed, as a pod's killed container is replaced: StartReader starts
	// another.
	kill := func(t testing.TB) {
		t.Helper()
		actContainers(t, helper.StartArgs{Kind: helper.KindReader, Store: started.ID, Action: helper.ActionKill})
		stop(t)
	}
	if started.Address != "" {
		address = started.Address
	}
	if err := awaitReader(t, address, nil, nil); err != nil {
		stop(t)
		t.Fatalf("start the reader's container from %s: %v\nits log:\n%s", image, err, s.ReaderLog(t))
	}
	return &runningReader{stop: stop, kill: kill, address: address}
}

func (s *Store) inputCounts(t testing.TB) map[string]uint64 {
	t.Helper()
	if s.running == nil {
		t.Fatal("read delivery counters: the reader is not running")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.running.address+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("read reader delivery counters: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("read reader delivery counters: HTTP %s", resp.Status)
	}
	var metrics map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&metrics); err != nil {
		t.Fatalf("decode reader metrics: %v", err)
	}
	counts := map[string]uint64{}
	for key, value := range metrics {
		if !strings.HasPrefix(key, "input_received{") {
			continue
		}
		for _, label := range []string{"clickhouse_notifications", "clickhouse_ci"} {
			if strings.Contains(key, `label="`+label+`"`) {
				var count uint64
				if err := json.Unmarshal(value, &count); err != nil {
					t.Fatalf("read %s: %v", key, err)
				}
				counts[label] += count
			}
		}
	}
	return counts
}

// awaitReader waits until the reader's HTTP server at address answers /ping, for at most
// readerStartDeadline, and fails early where ended, closed at a subprocess's end with its wait's
// error in waited, comes first.
func awaitReader(t testing.TB, address string, ended <-chan struct{}, waited *error) error {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(readerStartDeadline)
	var failed error
	testwait.Until(t, "the reader's HTTP server at "+address+" to answer /ping", func() (string, bool) {
		select {
		case <-ended:
			failed = fmt.Errorf("it ended before it answered /ping: %v", *waited)
			return failed.Error(), true
		default:
		}
		answer, err := client.Get("http://" + address + "/ping")
		if err == nil {
			_ = answer.Body.Close()
			if answer.StatusCode == http.StatusOK {
				return "answered 200", true
			}
			err = fmt.Errorf("answered %s", answer.Status)
		}
		if time.Now().After(deadline) {
			failed = fmt.Errorf("it did not answer /ping at %s within %s", address, readerStartDeadline)
			return failed.Error(), true
		}
		return err.Error(), false
	})
	return failed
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
