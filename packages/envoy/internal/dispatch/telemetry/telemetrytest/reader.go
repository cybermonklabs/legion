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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testwait"
)

var Connect = telemetry.Login{User: "legion_connect", Password: "connect"}

const (
	readerNATSUser     = "clickhouse"
	readerNATSPassword = "unchecked"
)

const readerStartDeadline = time.Minute

const readerStopDeadline = 45 * time.Second

type readerSetup struct {
	binary, image             string
	store                     string
	natsURL, clickHouseNative string
	log                       string
}

type runningReader struct {
	stop, kill func(t testing.TB)
	address    string
}

func (s *Store) StartReader(t testing.TB) {
	t.Helper()
	s.StartReaderOn(t, append([]byte("metrics:\n  json_api: {}\n"), telemetry.ReaderConfig...))
}

func (s *Store) StartReaderOn(t testing.TB, config []byte) {
	t.Helper()
	s.startReader(t, config, s.reader.clickHouseNative)
}

func (s *Store) StartReaderAt(t testing.TB, name string) {
	t.Helper()
	server := s.server(t, name)
	address := server.Native
	if s.reader.store != "" {
		address = net.JoinHostPort(server.Name, "9000")
	}
	s.startReader(t, telemetry.ReaderConfig, address)
}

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

func (s *Store) StopReader(t testing.TB) {
	t.Helper()
	if s.running == nil {
		t.Fatal("stop the store's reader: none runs")
	}
	reader := s.running
	s.running = nil
	reader.stop(t)
}

func (s *Store) KillReader(t testing.TB) {
	t.Helper()
	if s.running == nil {
		t.Fatal("kill the store's reader: none runs")
	}
	reader := s.running
	s.running = nil
	reader.kill(t)
}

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

func (s *Store) startReaderProcess(t testing.TB, config, clickHouse string, log *os.File) *runningReader {
	t.Helper()
	address, reservation := reserveReaderAddress(t)
	defer func() { _ = syscall.Close(reservation) }()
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
	owned := true
	defer func() {
		if owned {
			stop(t)
		}
	}()
	if err := awaitReader(t, address, ended, &waited); err != nil {
		owned = false
		stop(t)
		t.Fatalf("start the reader %s: %v\nits log:\n%s", s.reader.binary, err, s.ReaderLog(t))
	}
	owned = false
	return &runningReader{stop: stop, kill: kill, address: address}
}

func (s *Store) startReaderContainer(t testing.TB, config, clickHouse string) *runningReader {
	t.Helper()
	address := "0.0.0.0:4195"
	if s.reader.store == "" {
		var reservation int
		address, reservation = reserveReaderAddress(t)
		defer func() { _ = syscall.Close(reservation) }()
	}
	image := cmp.Or(s.reader.image, "the store image helper's reader image")
	started := startContainers(t, helper.StartArgs{Kind: helper.KindReader, Store: s.reader.store, ReaderImage: s.reader.image,
		ReaderConfig: config, Env: s.readerEnv(t, address, clickHouse), Log: s.reader.log}, "the reader's container from "+image)
	stop := func(t testing.TB) {
		t.Helper()
		stopContainers(t, started.ID, "the reader's container")
	}
	kill := func(t testing.TB) {
		t.Helper()
		actContainers(t, helper.StartArgs{Kind: helper.KindReader, Store: started.ID, Action: helper.ActionKill})
		stop(t)
	}
	if started.Address != "" {
		address = started.Address
	}
	owned := true
	defer func() {
		if owned {
			stop(t)
		}
	}()
	if err := awaitReader(t, address, nil, nil); err != nil {
		owned = false
		stop(t)
		t.Fatalf("start the reader's container from %s: %v\nits log:\n%s", image, err, s.ReaderLog(t))
	}
	owned = false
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

func reserveReaderAddress(t testing.TB) (string, int) {
	t.Helper()
	fd, port, err := ReservePort(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err != nil {
		t.Fatalf("reserve the reader's HTTP port: %v", err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), fd
}

// ReservePort binds without listening, so a service that sets SO_REUSEADDR can bind
// before the caller closes the reservation. An IPv6 hold also covers IPv4.
func ReservePort(address syscall.Sockaddr) (fd int, port int, err error) {
	family := syscall.AF_INET
	if _, ipv6 := address.(*syscall.SockaddrInet6); ipv6 {
		family = syscall.AF_INET6
	}
	syscall.ForkLock.RLock()
	fd, err = syscall.Socket(family, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return -1, 0, fmt.Errorf("create port reservation: %w", err)
	}
	defer func(sock int) {
		if err != nil {
			_ = syscall.Close(sock)
		}
	}(fd)
	if family == syscall.AF_INET6 {
		if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0); err != nil {
			return -1, 0, fmt.Errorf("set dual-stack port reservation: %w", err)
		}
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return -1, 0, fmt.Errorf("set SO_REUSEADDR on port reservation: %w", err)
	}
	if err := syscall.Bind(fd, address); err != nil {
		return -1, 0, fmt.Errorf("bind port reservation: %w", err)
	}
	bound, err := syscall.Getsockname(fd)
	if err != nil {
		return -1, 0, fmt.Errorf("read port reservation: %w", err)
	}
	switch name := bound.(type) {
	case *syscall.SockaddrInet4:
		return fd, name.Port, nil
	case *syscall.SockaddrInet6:
		return fd, name.Port, nil
	default:
		return -1, 0, fmt.Errorf("port reservation has non-TCP address %T", bound)
	}
}
