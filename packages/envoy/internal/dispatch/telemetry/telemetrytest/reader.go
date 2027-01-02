package telemetrytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var Connect = telemetry.Login{User: "legion_connect", Password: "connect"}

const (
	readerNATSUser     = "clickhouse"
	readerNATSPassword = "unchecked"
)

const readerStartDeadline = time.Minute

const readerStopDeadline = 45 * time.Second

type readerSetup struct {
	binary                    string
	natsURL, clickHouseNative string
	// dir holds the reader's log and its configurations. The test binary owns it, not the test
	// that starts the reader: a kept reader (KeepReader) writes its log after that test has
	// ended, when that test's t.TempDir() is gone.
	dir string
	log string
	// starts counts the readers the store has started: each takes its own configuration file.
	starts int
}

type runningReader struct {
	stop, kill func(t testing.TB)
	// halt stops the reader for a caller with no test to fail: it signals, waits for wait, and
	// kills a reader that runs on, and answers what went wrong.
	halt    func(wait time.Duration) error
	ended   <-chan struct{}
	waited  *error
	address string
}

// binaryReaders holds what outlives the test that made it: the directory the test binary owns for
// its readers' files (readerDir, made once), and the stores whose readers go on running after the
// test that started them (KeepReader). StopKeptReaders ends both when the binary ends.
var binaryReaders struct {
	sync.Mutex
	dir  string
	kept []*Store
}

var storesStarted atomic.Uint64

// StoresStarted answers how many stores Start has begun in this test binary.
func StoresStarted() uint64 { return storesStarted.Load() }

// readerDir gives the store its own directory, under the one directory the test binary owns, for
// the files of a reader that outlives the test that started it. Only KeepReader asks for one: a
// store whose reader ends with its test keeps its files in that test's temporary directory.
func readerDir(t testing.TB) string {
	t.Helper()
	binaryReaders.Lock()
	defer binaryReaders.Unlock()
	if binaryReaders.dir == "" {
		root, err := os.MkdirTemp("", "telemetrytest-readers-")
		if err != nil {
			t.Fatalf("make the test binary's directory for its readers' files: %v", err)
		}
		binaryReaders.dir = root
	}
	dir, err := os.MkdirTemp(binaryReaders.dir, "store-")
	if err != nil {
		t.Fatalf("make the store's directory for its reader's files: %v", err)
	}
	return dir
}

// KeepReader keeps the store's reader running when the test that started it ends: a later test
// that goes on from the store (Continue) reads with the same reader, which saves it the reader's
// start. The store's reader files move out of the test's temporary directory, which goes when that
// test ends, into one the test binary owns, so a kept reader writes a log every test after it can
// still read. A failing test still logs the reader's log summary. StopKeptReaders, which the test
// binary's TestMain calls after its tests, ends every reader kept this way.
func (s *Store) KeepReader(t testing.TB) {
	t.Helper()
	if s.keepsReader {
		return
	}
	dir := readerDir(t)
	log := filepath.Join(dir, "reader.log")
	// A reader that already runs writes to an open file: a rename keeps its writes, and gives the
	// tests after this one a path they can read.
	if _, err := os.Stat(s.reader.log); err == nil {
		if err := os.Rename(s.reader.log, log); err != nil {
			t.Fatalf("move the reader's log to %s: %v", log, err)
		}
	}
	s.reader.dir, s.reader.log = dir, log
	binaryReaders.Lock()
	defer binaryReaders.Unlock()
	binaryReaders.kept = append(binaryReaders.kept, s)
	s.keepsReader = true
}

// StopKeptReaders stops every reader a store kept (KeepReader) and removes the readers' files, so
// that no Redpanda Connect and no file of one outlives the test binary. A binary whose tests keep
// a reader calls it in TestMain, after the tests have run, and fails the run where it answers an
// error: a reader that runs on after SIGTERM is a fault the ordinary cleanup reports with
// t.Error, and the kept path must not lose it. It gives each reader readerStopDeadline to end
// after SIGTERM and then kills it.
func StopKeptReaders() error {
	problems, _ := stopKeptReaders()
	binaryReaders.Lock()
	dir := binaryReaders.dir
	binaryReaders.dir = ""
	binaryReaders.Unlock()
	if dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			problems = append(problems, fmt.Errorf("remove the readers' files in %s: %w", dir, err))
		}
	}
	return errors.Join(problems...)
}

// stopKeptReaders stops the reader of each store that kept one and removes that store's files, and
// answers what went wrong and how many readers it stopped. Start calls it as well as
// StopKeptReaders: a new store takes the same NATS durables and the same ClickHouse as the store a
// kept reader belongs to, and a part that stopped leaves its reader to the part that starts the
// case again.
func stopKeptReaders() ([]error, int) {
	binaryReaders.Lock()
	kept := binaryReaders.kept
	binaryReaders.kept = nil
	binaryReaders.Unlock()
	var problems []error
	stopped := 0
	for _, s := range kept {
		reader := s.running
		if reader == nil {
			continue
		}
		s.running = nil
		stopped++
		if err := reader.halt(readerStopDeadline); err != nil {
			problems = append(problems, fmt.Errorf("stop the reader the tests kept: %w", err))
		}
		if err := os.RemoveAll(s.reader.dir); err != nil {
			problems = append(problems, fmt.Errorf("remove the kept reader's files in %s: %w", s.reader.dir, err))
		}
	}
	return problems, stopped
}

// StartReader starts the shipped reader with a batch period shorter than ackWait, so a test that
// waits for its messages does not wait for the shipped period too, and a short acknowledgement wait
// does not pass while a batch fills.
func (s *Store) StartReader(t testing.TB) {
	t.Helper()
	s.StartReaderOn(t, shortPeriodConfig(t, countedConfig(t, telemetry.ReaderConfig)))
}

// StartShippedReader starts the reader with every setting it ships with.
func (s *Store) StartShippedReader(t testing.TB) {
	t.Helper()
	s.StartReaderOn(t, countedConfig(t, telemetry.ReaderConfig))
}

const filterLabel = "per_session_copies"

var dropsMessages = regexp.MustCompile(`(?m)^( *)- (mapping: .*deleted\(\).*)$`)

func countedConfig(t testing.TB, shipped []byte) []byte {
	t.Helper()
	if n := len(dropsMessages.FindAllIndex(shipped, -1)); n != 1 {
		t.Fatalf("the shipped reader's configuration has %d mappings that drop messages, want the one that the harness counts", n)
	}
	labelled := dropsMessages.ReplaceAll(shipped, []byte("${1}- label: "+filterLabel+"\n${1}  ${2}"))
	return append([]byte("metrics:\n  json_api: {}\n"), labelled...)
}

const shortBatchPeriod = ackWait * 2 / 5

var batchPeriod = regexp.MustCompile(`(?m)^( *period: ).*$`)

func shortPeriodConfig(t testing.TB, config []byte) []byte {
	t.Helper()
	if n := len(batchPeriod.FindAllIndex(config, -1)); n != 1 {
		t.Fatalf("the reader's configuration has %d batch periods, want the one that the harness shortens", n)
	}
	return batchPeriod.ReplaceAll(config, []byte("${1}"+shortBatchPeriod.String()))
}

func (s *Store) StartReaderOn(t testing.TB, config []byte) {
	t.Helper()
	s.startReader(t, config, s.reader.clickHouseNative, "/ping")
}

func (s *Store) StartReaderAt(t testing.TB, name string) {
	t.Helper()
	s.startReader(t, telemetry.ReaderConfig, s.server(t, name).Native, "/ping")
}

// RelayedReader connects to the real replicas through their native TCP relays.
type RelayedReader struct {
	store  *Store
	relays map[string]*nativeRelay
}

// StartRelayedReader starts the reader after a settled phase. A nil config selects the
// counted shipped configuration. The readiness probe waits for SQL output initialization.
func (s *Store) StartRelayedReader(t testing.TB, config []byte) *RelayedReader {
	t.Helper()
	r := &RelayedReader{store: s, relays: make(map[string]*nativeRelay, len(s.servers))}
	addresses := make([]string, 0, len(s.servers))
	for _, server := range s.servers {
		relay := startNativeRelay(t, server.Native)
		r.relays[server.Name] = relay
		addresses = append(addresses, relay.address())
	}
	if config == nil {
		config = countedConfig(t, telemetry.ReaderConfig)
	}
	s.startReader(t, config, strings.Join(addresses, ","), "/ready")
	return r
}

// ConnectedReplica returns a replica with an open upstream native connection after readiness.
func (r *RelayedReader) ConnectedReplica(t testing.TB) string {
	t.Helper()
	for _, server := range r.store.servers {
		if r.relays[server.Name].connected() {
			return server.Name
		}
	}
	t.Fatal("the ready reader has no native connection to either replica")
	return ""
}

// StopServer waits for the real replica to close its listeners before releasing the reader's
// settled native connections. The service controller still waits for the process to exit.
func (r *RelayedReader) StopServer(t testing.TB, name string) {
	t.Helper()
	server := r.store.server(t, name)
	endpoint, err := url.Parse(server.URL)
	if err != nil || endpoint.Port() == "" {
		t.Fatalf("find the native shutdown log for %s at %s: %v", name, server.URL, err)
	}
	log := filepath.Join(os.Getenv("TEST_TMPDIR"), "clickhouse-"+endpoint.Port(), "native-shutdown.log")
	shutdown, err := watchNativeShutdown(log)
	if err != nil {
		t.Fatalf("watch %s's native shutdown: %v", name, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	begin := time.Now()
	type receipt struct {
		err    error
		closed int
		took   time.Duration
	}
	released := make(chan receipt, 1)
	go func() {
		defer shutdown.close()
		err := shutdown.wait(ctx)
		closed := 0
		if err == nil {
			closed = r.relays[name].closeConnections()
		}
		released <- receipt{err: err, closed: closed, took: time.Since(begin)}
	}()
	r.store.StopServer(t, name)
	exited := time.Since(begin)
	cancel()
	got := <-released
	if got.err != nil {
		t.Fatalf("stop %s after it closed its native listeners: %v", name, got.err)
	}
	t.Logf("%s closed its listeners and the relay released %d native connections after %s. The process exited after %s.", name, got.closed, got.took.Round(time.Millisecond), exited.Round(time.Millisecond))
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

func (s *Store) startReader(t testing.TB, config []byte, clickHouse, probe string) {
	t.Helper()
	if s.running != nil {
		t.Fatal("start the store's reader: it already runs")
	}
	if s.reader.binary == "" {
		t.Fatal("start the store's reader: neither TELEMETRY_READER_BIN nor TELEMETRY_READER_RUNFILE names a Redpanda Connect; the nats_event_store service of the test's bazel target gives one")
	}
	s.grantWriter(t)
	s.reader.starts++
	// A new store may have removed the directory of a reader this store kept (stopKeptReaders).
	if err := os.MkdirAll(s.reader.dir, 0o750); err != nil {
		t.Fatalf("make the directory for the reader's files: %v", err)
	}
	path := filepath.Join(s.reader.dir, fmt.Sprintf("redpanda-connect-%d.yaml", s.reader.starts))
	if err := os.WriteFile(path, config, 0o644); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(s.reader.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	reader := s.startReaderProcess(t, path, clickHouse, probe, log)
	s.running = reader
	t.Cleanup(func() {
		if s.running != reader {
			return
		}
		if s.keepsReader {
			// The tests that go on from the store read with this reader (Continue), and
			// StopKeptReaders ends it when the binary ends.
			if t.Failed() {
				t.Log(s.readerLogSummary(t))
			}
			return
		}
		s.StopReader(t)
		if t.Failed() {
			t.Log(s.readerLogSummary(t))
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

// requireReaderRuns checks that the reader a test before kept (KeepReader) still runs and still
// answers its HTTP server, and fails t with the reader's log where it does not.
func (s *Store) requireReaderRuns(t testing.TB) {
	t.Helper()
	reader := s.running
	if reader == nil {
		t.Fatal("go on with the store's reader: none runs")
	}
	if err := awaitReader(t, reader.address, "/ping", reader.ended, reader.waited); err != nil {
		t.Fatalf("go on with the reader the test before kept: %v\n%s", err, s.readerLogSummary(t))
	}
}

// logReaderAtFailure logs the reader's log summary when t fails. A test that goes on with a kept
// reader starts none, so it registers this where startReader's cleanup would have logged it.
func (s *Store) logReaderAtFailure(t testing.TB) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(s.readerLogSummary(t))
		}
	})
}

func (s *Store) ReaderLog(t testing.TB) string {
	t.Helper()
	text, err := os.ReadFile(s.reader.log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(text)
}

func (s *Store) AwaitCIPullAfter(t testing.TB, at time.Time) {
	t.Helper()
	conn := testnats.Connect(t, s.NATSURL)
	defer conn.Close()
	pulls, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + testnatsstream.CIStream + "." + testnatsstream.CIDurable)
	if err != nil {
		t.Fatalf("watch the pulls of the reader's CI input: %v", err)
	}
	for asked := (time.Time{}); !asked.After(at); asked = time.Now() {
		if _, err := pulls.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the reader's CI input asked its durable for no message later than %s (its last request heard at %s): %v\n%s",
				at.Format(time.RFC3339Nano), asked.Format(time.RFC3339Nano), err, s.readerLogSummary(t))
		}
	}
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

func (s *Store) startReaderProcess(t testing.TB, config, clickHouse, probe string, log *os.File) *runningReader {
	t.Helper()
	address, reservation := reserveReaderAddress(t)
	defer func() { _ = syscall.Close(reservation) }()
	command := exec.Command(s.reader.binary, "run", config)
	procgroup.EndWithParent(command)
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
	halt := func(wait time.Duration) error {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
			return nil
		case <-time.After(wait):
			_ = command.Process.Kill()
			<-ended
			return fmt.Errorf("the reader ran on %s after SIGTERM, so it was killed", wait)
		}
	}
	stop := func(t testing.TB) {
		t.Helper()
		if err := halt(readerStopDeadline); err != nil {
			t.Error(err)
		}
	}
	kill := func(t testing.TB) {
		t.Helper()
		_ = command.Process.Kill()
		<-ended
	}
	waiting := true
	defer func() {
		if waiting {
			kill(t)
			t.Log(s.readerLogSummary(t))
		}
	}()
	err := awaitReader(t, address, probe, ended, &waited)
	waiting = false
	if err != nil {
		stop(t)
		t.Fatalf("start the reader %s: %v\nits log:\n%s", s.reader.binary, err, s.ReaderLog(t))
	}
	return &runningReader{stop: stop, kill: kill, halt: halt, ended: ended, waited: &waited, address: address}
}

func (s *Store) readerCounts(t testing.TB) (received map[string]uint64, dropped int64) {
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
	received = map[string]uint64{}
	filter := map[string]uint64{}
	for key, value := range metrics {
		name, labels, _ := strings.Cut(key, "{")
		counter, counters := "", received
		switch {
		case name == "input_received":
			for _, label := range []string{"clickhouse_notifications", "clickhouse_ci"} {
				if strings.Contains(labels, `label="`+label+`"`) {
					counter = label
				}
			}
		case (name == "processor_received" || name == "processor_sent") && strings.Contains(labels, `label="`+filterLabel+`"`):
			counter, counters = name, filter
		}
		if counter == "" {
			continue
		}
		var count uint64
		if err := json.Unmarshal(value, &count); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		counters[counter] += count
	}
	if len(filter) != 2 {
		t.Fatalf("the reader exported the counters %v of its filter %s, want what it received and what it sent", filter, filterLabel)
	}
	return received, int64(filter["processor_received"]) - int64(filter["processor_sent"])
}

func awaitReader(t testing.TB, address, probe string, ended <-chan struct{}, waited *error) error {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(readerStartDeadline)
	var failed error
	testwait.Until(t, "the reader's HTTP server at "+address+" to answer "+probe, func() (string, bool) {
		select {
		case <-ended:
			failed = fmt.Errorf("it ended before it answered %s: %v", probe, *waited)
			return failed.Error(), true
		default:
		}
		answer, err := client.Get("http://" + address + probe)
		if err == nil {
			_ = answer.Body.Close()
			if answer.StatusCode == http.StatusOK {
				return "answered 200", true
			}
			err = fmt.Errorf("answered %s", answer.Status)
		}
		if time.Now().After(deadline) {
			failed = fmt.Errorf("it did not answer %s at %s within %s", probe, address, readerStartDeadline)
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
