package telemetrytest

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var (
	Admin          = telemetry.Login{User: "admin", Password: "admin"}
	Schema         = telemetry.Login{User: "legion_schema", Password: "schema"}
	Reader         = telemetry.Login{User: "legion_read", Password: "read"}
	DispatchReader = telemetry.Login{User: "legion_dispatch", Password: "dispatch"}
	// DispatchRows holds DispatchReader's role without its time limit, for a check of the rows a
	// view gives, which a busy machine must not fail; a check of the limits reads as DispatchReader.
	// Admin does not stand in for it: only the reader roles turn off the query condition cache,
	// which can hide a row a test just inserted.
	DispatchRows = telemetry.Login{User: "legion_dispatch_rows", Password: "rows"}
	// ReaderPlans holds Reader's role without its limit on settings, for the tests whose queries set others.
	ReaderPlans = telemetry.Login{User: "legion_read_plans", Password: "plans"}
)

func schemaGrants() []string {
	statements := make([]string, 0, len(telemetry.SchemaGrants))
	for _, grant := range telemetry.SchemaGrants {
		statement := "GRANT " + grant.Privileges + " ON " + grant.On + " TO " + Schema.User
		if grant.GrantOption {
			statement += " WITH GRANT OPTION"
		}
		statements = append(statements, statement)
	}
	return statements
}

type Options struct {
	ClickHouseURL         string
	ClickHouseNative      string
	NATSURL               string
	ReaderBinary          string
	WithoutCI, KeepSchema bool
	NotificationLanes     []string
	Replicas              int

	replicaNative [2]string
	prebuilt      bool
}

func EnvOptions() Options {
	reader := os.Getenv("TELEMETRY_READER_BIN")
	if runfile := os.Getenv("TELEMETRY_READER_RUNFILE"); runfile != "" {
		reader = filepath.Join(cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), filepath.FromSlash(runfile))
	}
	return Options{
		ClickHouseURL:    os.Getenv("TELEMETRY_CLICKHOUSE_URL"),
		ClickHouseNative: os.Getenv("TELEMETRY_CLICKHOUSE_NATIVE"),
		NATSURL:          os.Getenv("TELEMETRY_NATS_URL"),
		ReaderBinary:     reader,
		replicaNative:    [2]string{os.Getenv("TELEMETRY_REPLICA_NATIVE_1"), os.Getenv("TELEMETRY_REPLICA_NATIVE_2")},
		prebuilt:         os.Getenv("TELEMETRY_CLICKHOUSE_STATE") != "",
	}
}

type Server struct {
	Name   string
	URL    string
	Native string
}

type Store struct {
	URL             string
	NATSURL         string
	JS              nats.JetStreamContext
	Carried         []string
	durables        map[string]string
	reader          readerSetup
	running         *runningReader
	servers         []Server
	down            map[string]bool
	managedReplicas bool

	heldSubjects map[string]bool
	heldMessages map[heldMessageKey]bool
	caseMessages map[heldMessageKey]bool
}

type SharedStore struct {
	lease sync.Mutex
}

func (s *SharedStore) Start(t testing.TB, options Options) *Store {
	t.Helper()
	if !s.lease.TryLock() {
		t.Fatal("the shared event store is already in use; its tests must run serially")
	}
	t.Cleanup(s.lease.Unlock)
	return Start(t, options)
}

const noServers = "TELEMETRY_CLICKHOUSE_URL or TELEMETRY_NATS_URL is unset, so there is no event store to run the test against: " +
	"run bazel test <the test's target>, whose clickhouse and nats_event_store services (services in its BUILD.bazel) start one and set both."

func Start(t testing.TB, options Options) *Store {
	t.Helper()
	ctx := t.Context()
	replicated := options.replicaNative != [2]string{}
	clickHouse, natsURL := options.ClickHouseURL, options.NATSURL
	if natsURL == "" || clickHouse == "" && !replicated {
		t.Fatal(noServers)
	}
	reader := readerSetup{binary: options.ReaderBinary,
		natsURL: natsURL, clickHouseNative: options.ClickHouseNative, log: filepath.Join(t.TempDir(), "reader.log")}
	servers := []Server{{Name: "clickhouse", URL: clickHouse, Native: options.ClickHouseNative}}
	if replicated {
		servers = serviceReplicas(t, options)
		clickHouse = servers[0].URL
		reader.clickHouseNative = servers[0].Native + "," + servers[1].Native
	}
	if replicas := max(options.Replicas, 1); len(servers) != replicas {
		t.Fatalf("the store's servers are %d, want %d: %v", len(servers), replicas, servers)
	}
	conn, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatalf("connect to the store's NATS at %s: %v", natsURL, err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	provisioned, err := testnatsstream.ProvisionNotifications([]string{natsURL}, streamSettings, options.NotificationLanes...)
	if err != nil {
		t.Fatalf("provision the event store's notification stream on %s: %v", natsURL, err)
	}
	admin := telemetry.NewClient(clickHouse, Admin)
	if first := !prebuiltLeased.Swap(true); options.prebuilt && first {
		testwait.Until(t, "the prebuilt store's events database to take statements", func() (string, bool) {
			ready, err := PrebuiltStoreReady(ctx, admin)
			if err != nil {
				t.Fatalf("wait for the prebuilt store's events database: %v", err)
			}
			return fmt.Sprint(ready), ready
		})
	} else if options.prebuilt && options.KeepSchema {
		if err := emptyStore(ctx, admin); err != nil {
			t.Fatal(err)
		}
	} else if err := ResetStore(ctx, admin, servers); err != nil {
		t.Fatal(err)
	}
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable},
		servers:  servers, down: map[string]bool{}, managedReplicas: replicated}
	if !options.WithoutCI {
		store.ProvisionCI(t)
	}
	return store
}

var prebuiltLeased atomic.Bool

func PrebuiltStoreReady(ctx context.Context, admin *telemetry.Client) (bool, error) {
	for _, statement := range []string{
		"SYSTEM SYNC DATABASE REPLICA events",
		"CREATE TABLE IF NOT EXISTS events.legion_schema_versions (version UInt64) ENGINE = ReplicatedReplacingMergeTree ORDER BY version",
	} {
		err := admin.Exec(ctx, statement)
		if telemetry.IsCode(err, 159) || telemetry.IsCode(err, 529) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

func emptyStore(ctx context.Context, admin *telemetry.Client) error {
	for _, statement := range []string{
		"DROP DATABASE IF EXISTS control SYNC",
		"DROP USER IF EXISTS " + Reader.User + ", " + DispatchReader.User + ", " + DispatchRows.User + ", " + ReaderPlans.User,
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("empty the store: %s: %w", statement, err)
		}
	}
	return EmptyTables(ctx, admin)
}

// EmptyTables removes every row of the events database but the versions of the migrations it has applied.
func EmptyTables(ctx context.Context, admin *telemetry.Client) error {
	const filled = "SELECT DISTINCT table FROM system.parts WHERE active AND database = 'events' AND table != 'legion_schema_versions' FORMAT TabSeparated"
	tables, err := admin.Query(ctx, filled)
	if err != nil {
		return fmt.Errorf("list the tables of events that hold rows: %w", err)
	}
	for table := range strings.FieldsSeq(tables) {
		if err := admin.Exec(ctx, "TRUNCATE TABLE events."+table+" SYNC"); err != nil {
			return fmt.Errorf("empty events.%s: %w", table, err)
		}
	}
	return nil
}

func ResetStore(ctx context.Context, admin *telemetry.Client, servers []Server) error {
	for _, server := range servers {
		client := telemetry.NewClient(server.URL, Admin)
		for _, statement := range []string{"DROP DATABASE IF EXISTS control SYNC", "DROP DATABASE IF EXISTS events SYNC"} {
			if err := client.Exec(ctx, statement); err != nil {
				return fmt.Errorf("clear the store on %s: %s: %w", server.Name, statement, err)
			}
		}
	}
	for _, statement := range []string{
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User + ", " + DispatchRows.User + ", " + ReaderPlans.User + ", " + Connect.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader, legion_bus_writer",
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("clear the store: %s: %w", statement, err)
		}
	}
	database := "CREATE DATABASE events ENGINE = Replicated('/clickhouse/databases/events_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "', '{shard}', '{replica}')"
	for _, server := range servers {
		if err := telemetry.NewClient(server.URL, Admin).Exec(ctx, database); err != nil {
			return fmt.Errorf("make the store on %s: %s: %w", server.Name, database, err)
		}
	}
	for _, statement := range append([]string{
		"CREATE USER " + Schema.User + " IDENTIFIED WITH sha256_password BY '" + Schema.Password + "'",
	}, schemaGrants()...) {
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("make the store: %s: %w", statement, err)
		}
	}
	return nil
}

func (s *Store) ProvisionCI(t testing.TB) {
	t.Helper()
	if err := testnatsstream.ProvisionCI([]string{s.NATSURL}, streamSettings); err != nil {
		t.Fatalf("provision the CI stream on %s: %v", s.NATSURL, err)
	}
	s.durables[testnatsstream.CIStream] = testnatsstream.CIDurable
}

var streamSettings = testnatsstream.Settings{Environment: testnats.SeedOnly("")}

func (s *Store) Client(login telemetry.Login) *telemetry.Client {
	for _, server := range s.servers {
		if !s.down[server.Name] {
			return telemetry.NewClient(server.URL, login)
		}
	}
	return telemetry.NewClient(s.URL, login)
}

func (s *Store) Servers() []string {
	names := make([]string, 0, len(s.servers))
	for _, server := range s.servers {
		names = append(names, server.Name)
	}
	return names
}

func (s *Store) ServerClient(t testing.TB, name string, login telemetry.Login) *telemetry.Client {
	t.Helper()
	return telemetry.NewClient(s.server(t, name).URL, login)
}

func (s *Store) QueryOn(t testing.TB, name string, login telemetry.Login, statement string) string {
	t.Helper()
	answer, err := s.ServerClient(t, name, login).Query(t.Context(), statement+" FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("%s as %s on %s: %v", statement, login.User, name, err)
	}
	return strings.TrimSuffix(answer, "\n")
}

func (s *Store) StopServer(t testing.TB, name string) { s.takeDown(t, name, "stop", "SIGTERM") }

func (s *Store) KillServer(t testing.TB, name string) { s.takeDown(t, name, "kill", "SIGKILL") }

func (s *Store) takeDown(t testing.TB, name, action, signal string) {
	t.Helper()
	s.acted(t, name)
	if s.down[name] {
		t.Fatalf("%s the store's server %s: it is down already", action, name)
	}
	serviceReplicaRequest(t, name, "kill", signal)
	s.down[name] = true
}

func (s *Store) StartServer(t testing.TB, name string) {
	t.Helper()
	s.acted(t, name)
	if !s.down[name] {
		t.Fatalf("start the store's server %s again: it runs", name)
	}
	serviceReplicaRequest(t, name, "start", "")
	awaitServiceReplica(t, s.server(t, name))
	delete(s.down, name)
}

func (s *Store) server(t testing.TB, name string) Server {
	t.Helper()
	for _, server := range s.servers {
		if server.Name == name {
			return server
		}
	}
	t.Fatalf("the store has no server %s; it has %v", name, s.Servers())
	return Server{}
}

func (s *Store) acted(t testing.TB, name string) {
	t.Helper()
	s.server(t, name)
	if !s.managedReplicas {
		t.Fatalf("the store's server %s is one it was given, which the store neither stops nor starts", name)
	}
}

func (s *Store) Migrate(t testing.TB) []int {
	t.Helper()
	applied := s.MigrateSchema(t)
	s.StartReader(t)
	return applied
}

func (s *Store) MigrateSchema(t testing.TB) []int {
	t.Helper()
	applied, err := telemetry.Migrate(t.Context(), s.Client(Schema), telemetry.Unlocked)
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	return applied
}

func (s *Store) GrantReaders(t testing.TB) {
	t.Helper()
	admin := s.Client(Admin)
	for _, statement := range []string{
		"CREATE USER " + Reader.User + " IDENTIFIED WITH sha256_password BY '" + Reader.Password + "'",
		"GRANT legion_reader TO " + Reader.User,
		"CREATE USER " + DispatchReader.User + " IDENTIFIED WITH sha256_password BY '" + DispatchReader.Password + "'",
		"GRANT legion_dispatch_reader TO " + DispatchReader.User,
		"CREATE USER " + DispatchRows.User + " IDENTIFIED WITH sha256_password BY '" + DispatchRows.Password + "' SETTINGS max_execution_time = 0",
		"GRANT legion_dispatch_reader TO " + DispatchRows.User,
		"CREATE USER " + ReaderPlans.User + " IDENTIFIED WITH sha256_password BY '" + ReaderPlans.Password + "' SETTINGS readonly = 0",
		"GRANT legion_reader TO " + ReaderPlans.User,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("grant the readers: %s: %v", statement, err)
		}
	}
}

func (s *Store) Query(t testing.TB, login telemetry.Login, statement string) string {
	t.Helper()
	answer, err := s.Client(login).Query(t.Context(), statement+" FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("%s as %s: %v", statement, login.User, err)
	}
	return strings.TrimSuffix(answer, "\n")
}

func (s *Store) AwaitLaterVisibilityWrite(t testing.TB) {
	t.Helper()
	testwait.Until(t, "ClickHouse's clock to read past the newest written_at of events.project_visibility", func() (string, bool) {
		answer := s.Query(t, Admin, "SELECT toUInt8(now64(3, 'UTC') > (SELECT max(written_at) FROM events.project_visibility))")
		return answer, answer == "1"
	})
}

func (s *Store) Settle(t testing.TB) {
	t.Helper()
	s.settle(t, time.Time{})
}

func (s *Store) SettleBy(t testing.TB, deadline time.Time) {
	t.Helper()
	s.settle(t, deadline)
}

func (s *Store) settle(t testing.TB, deadline time.Time) {
	t.Helper()
	for stream, name := range s.durables {
		newest, err := testnats.NewestMatched(s.JS, stream, name)
		if err != nil {
			t.Fatalf("read the newest message %s takes: %v", name, err)
		}
		info := testwait.Until(t, fmt.Sprintf("the reader to take and acknowledge every message of %s through stream sequence %d", name, newest), func() (*nats.ConsumerInfo, bool) {
			info, err := s.JS.ConsumerInfo(stream, name)
			if err != nil {
				t.Fatalf("read durable %s: %v", name, err)
			}
			return info, info.AckFloor.Stream >= newest && info.NumAckPending == 0 || !deadline.IsZero() && !time.Now().Before(deadline)
		})
		if info.AckFloor.Stream < newest || info.NumAckPending != 0 {
			t.Fatalf("the reader did not take and acknowledge every message of %s by %s: acknowledged through stream sequence %d of %d, %d unacknowledged", name, deadline.Format(time.RFC3339), info.AckFloor.Stream, newest, info.NumAckPending)
		}
	}
}

func (s *Store) CreateControlDatabase(t testing.TB) {
	t.Helper()
	s.execOnEach(t, "CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic")
}

type AckHold struct {
	store    *Store
	durables map[durable]nats.ConsumerConfig
	first    string
	views    []string
	tables   []string
	released bool
}

var ackHoldStages = []time.Duration{
	25 * time.Millisecond, 25 * time.Millisecond, 25 * time.Millisecond, 25 * time.Millisecond,
	50 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond,
	200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond,
	2500 * time.Millisecond, 2500 * time.Millisecond,
}

const (
	heldColumns       = "(subject String, body String, slept UInt8)"
	ackHoldCopiesPace = 200 * time.Millisecond
	firstAckWait      = 5 * time.Second
)

func ackHoldCap() time.Duration {
	var total time.Duration
	for _, stage := range ackHoldStages {
		total += stage
	}
	return total
}

func (s *Store) HoldAcks(t testing.TB, subjects []string, wait, hold time.Duration) (release func()) {
	t.Helper()
	h := s.newAckHold(t, subjects)
	h.createView(t, "hold_acks", "held", fmt.Sprintf("SELECT subject, body, sleep(%g) AS slept FROM events.bus WHERE %s", hold.Seconds(), h.first))
	h.setFirstWait(t, wait)
	h.markHeld(subjects)
	return func() { h.Release(t) }
}

func (s *Store) HoldAcksUntilDeliveredAgain(t testing.TB, subjects []string) *AckHold {
	t.Helper()
	h := s.newAckHold(t, subjects)
	h.createTable(t, "hold_open", "(opened DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC')) ENGINE = Memory")
	h.createTable(t, "hold_seen", heldColumns+" ENGINE = MergeTree ORDER BY tuple()")
	h.createView(t, "hold_acks", "hold_seen", "SELECT subject, body, toUInt8(0) AS slept FROM events.bus WHERE "+h.first)
	previous := "hold_seen"
	for stage, sleep := range ackHoldStages {
		into := fmt.Sprintf("hold_%d", stage+1)
		if stage == len(ackHoldStages)-1 {
			into = "held"
		} else {
			h.createTable(t, into, heldColumns+" ENGINE = Null")
		}
		h.createView(t, fmt.Sprintf("hold_wait_%d", stage+1), into,
			fmt.Sprintf("SELECT subject, body, sleep(if((SELECT count() FROM control.hold_open) = 0, %g, 0)) AS slept FROM control.%s", sleep.Seconds(), previous))
		previous = into
	}
	h.setFirstWait(t, firstAckWait)
	h.markHeld(subjects)
	return h
}

func (s *Store) newAckHold(t testing.TB, subjects []string) *AckHold {
	t.Helper()
	h := &AckHold{store: s, durables: map[durable]nats.ConsumerConfig{}}
	quoted := make([]string, 0, len(subjects))
	for _, subject := range subjects {
		stream, name, ok := testnatsstream.DurableOf(s.Carried, subject)
		if !ok {
			t.Fatalf("hold the acknowledgements of %s: no durable of the event store reads it", subject)
		}
		quoted = append(quoted, quote(subject))
		d := durable{stream, name}
		if _, ok := h.durables[d]; ok {
			continue
		}
		h.durables[d] = s.consumerInfo(t, d).Config
	}
	h.first = fmt.Sprintf("subject IN (%s) AND (subject, body) NOT IN (SELECT subject, body FROM control.held)", strings.Join(quoted, ", "))
	s.CreateControlDatabase(t)
	h.createTable(t, "held", heldColumns+" ENGINE = Memory")
	return h
}

func (h *AckHold) createTable(t testing.TB, name, definition string) {
	t.Helper()
	h.store.execOnEach(t, "CREATE TABLE control."+name+" "+definition)
	h.tables = append(h.tables, name)
}

func (h *AckHold) createView(t testing.TB, name, into, selected string) {
	t.Helper()
	h.store.execOnEach(t, "CREATE MATERIALIZED VIEW control."+name+" TO control."+into+" DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "+selected)
	h.views = append(h.views, name)
}

func (h *AckHold) setFirstWait(t testing.TB, wait time.Duration) {
	t.Helper()
	for d, before := range h.durables {
		config := before
		config.BackOff = []time.Duration{wait, before.AckWait}
		if _, err := h.store.JS.UpdateConsumer(d.stream, &config); err != nil {
			t.Fatalf("set the first acknowledgement wait for %s to %s: %v", d.name, wait, err)
		}
	}
}

func (h *AckHold) markHeld(subjects []string) {
	s := h.store
	s.heldSubjects = make(map[string]bool, len(subjects))
	for _, subject := range subjects {
		s.heldSubjects[subject] = true
	}
	if s.heldMessages == nil {
		s.heldMessages = make(map[heldMessageKey]bool)
	}
}

func (h *AckHold) Arm(t testing.TB) {
	t.Helper()
	h.store.execOnEach(t, "TRUNCATE TABLE control.hold_open")
	h.store.execOnEach(t, "TRUNCATE TABLE control.hold_seen")
	h.setFirstWait(t, firstAckWait)
}

func (h *AckHold) ReleaseWhenDeliveredAgain(t testing.TB, name string, held []Message, after time.Duration, deadline time.Time) {
	t.Helper()
	s := h.store
	if len(held) == 0 {
		h.open(t)
		return
	}
	seen := testwait.Until(t, fmt.Sprintf("%s: the reader's first insert of a held message to reach the hold", name), func() (int, bool) {
		n := h.seen(t)
		return n, n > 0 || !time.Now().Before(deadline)
	})
	if seen == 0 {
		t.Fatalf("%s: no insert of the %d held messages reached the hold by %s, so nothing keeps the reader from acknowledging them before the stream delivers them again\n%s",
			name, len(held), deadline.Format(time.RFC3339), s.readerState(t, subjectsOf(held)))
	}
	h.setFirstWait(t, after)
	byDurable := map[durable][]Message{}
	for _, message := range held {
		d := durableOf(s, message.Subject)
		byDurable[d] = append(byDurable[d], message)
	}
	order := make([]durable, 0, len(byDurable))
	for d := range byDurable {
		order = append(order, d)
	}
	slices.SortFunc(order, func(a, b durable) int { return strings.Compare(a.name, b.name) })
	for _, d := range order {
		messages := byDurable[d]
		want := len(messages)
		read := time.Now()
		info := testwait.Until(t, fmt.Sprintf("%s: the stream to deliver again the %d held messages of %s, which the hold on the reader's first insert makes it do", name, want, d.name), func() (*nats.ConsumerInfo, bool) {
			info := s.consumerInfo(t, d)
			if info.NumRedelivered >= want {
				return info, true
			}
			if now := time.Now(); !now.Before(read.Add(ackHoldCopiesPace)) {
				read = now
				if s.everyCopied(t, messages) {
					return info, true
				}
			}
			return info, !time.Now().Before(deadline)
		})
		if info.NumRedelivered < want && !s.everyCopied(t, messages) {
			t.Fatalf("%s: the stream delivered again %d of the %d held messages of %s by %s, and events.bus holds no second copy of each, so opening the hold now would let the reader acknowledge a message the stream never delivered twice; the hold ends of itself %s after the insert it blocks began\n%s",
				name, info.NumRedelivered, want, d.name, deadline.Format(time.RFC3339), ackHoldCap(), s.readerState(t, subjectsOf(messages)))
		}
	}
	h.open(t)
}

func (h *AckHold) seen(t testing.TB) int {
	t.Helper()
	n := 0
	for _, server := range h.store.upServers() {
		answer := h.store.QueryOn(t, server, Admin, "SELECT count() FROM control.hold_seen")
		count, err := strconv.Atoi(answer)
		if err != nil {
			t.Fatalf("%s's control.hold_seen answered %q, not a count", server, answer)
		}
		n += count
	}
	return n
}

func (h *AckHold) open(t testing.TB) {
	t.Helper()
	h.store.execOnEach(t, "INSERT INTO control.hold_open (opened) VALUES (now64(3, 'UTC'))")
}

func (h *AckHold) Release(t testing.TB) {
	t.Helper()
	if h.released {
		return
	}
	h.released = true
	s := h.store
	s.heldSubjects = nil
	for d, before := range h.durables {
		if _, err := s.JS.UpdateConsumer(d.stream, &before); err != nil {
			t.Fatalf("restore the acknowledgement wait for %s: %v", d.name, err)
		}
	}
	for i := len(h.views) - 1; i >= 0; i-- {
		s.execOnEach(t, "DROP VIEW control."+h.views[i]+" SYNC")
	}
	for i := len(h.tables) - 1; i >= 0; i-- {
		s.execOnEach(t, "DROP TABLE control."+h.tables[i]+" SYNC")
	}
}

func (s *Store) consumerInfo(t testing.TB, d durable) *nats.ConsumerInfo {
	t.Helper()
	info, err := s.JS.ConsumerInfo(d.stream, d.name)
	if err != nil {
		t.Fatalf("read durable %s of %s: %v", d.name, d.stream, err)
	}
	return info
}

func (s *Store) everyCopied(t testing.TB, messages []Message) bool {
	t.Helper()
	for _, message := range messages {
		if s.copies(t, message) < 2 {
			return false
		}
	}
	return true
}

func subjectsOf(messages []Message) []string {
	var subjects []string
	for _, message := range messages {
		if !slices.Contains(subjects, message.Subject) {
			subjects = append(subjects, message.Subject)
		}
	}
	return subjects
}

func (s *Store) execOnEach(t testing.TB, statement string) {
	t.Helper()
	for _, server := range s.servers {
		if err := telemetry.NewClient(server.URL, Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s on %s: %v", statement, server.Name, err)
		}
	}
}

type heldMessageKey struct {
	subject, body string
}

func requireUniqueHeld(t testing.TB, seen map[heldMessageKey]bool, message Message) {
	t.Helper()
	key := heldMessageKey{message.Subject, string(message.Data)}
	if seen[key] {
		t.Fatalf("duplicate held message on %s", message.Subject)
	}
	seen[key] = true
}

func Direct(t testing.TB, s *Store, p Publish) Sent {
	t.Helper()
	messages, err := p.Messages()
	if err != nil {
		t.Fatalf("%s: %v", p.Path, err)
	}
	sent := Sent{Duplicate: len(messages) > 0}
	for _, message := range messages {
		if s.heldSubjects[message.Subject] {
			requireUniqueHeld(t, s.heldMessages, message)
		}
		ack, err := s.JS.Publish(message.Subject, message.Data)
		if err != nil {
			t.Fatalf("%s: publish on %s: %v", p.Path, message.Subject, err)
		}
		stored, err := s.JS.GetMsg(ack.Stream, ack.Sequence)
		if err != nil {
			t.Fatalf("%s: read back message %d of %s: %v", p.Path, ack.Sequence, ack.Stream, err)
		}
		sent.Messages = append(sent.Messages, Message{Subject: stored.Subject, Data: stored.Data})
		if !ack.Duplicate {
			sent.Stored++
		}
		sent.Duplicate = sent.Duplicate && ack.Duplicate
	}
	return sent
}

type Message struct {
	Subject string
	Data    []byte
}
