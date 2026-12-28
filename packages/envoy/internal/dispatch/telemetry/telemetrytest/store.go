package telemetrytest

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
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
	ClickHouseURL        string
	ClickHouseNative     string
	NATSURL              string
	ReaderBinary         string
	WithoutCI, KeepStore bool
	NotificationLanes    []string
	Replicas             int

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
	js, err := conn.JetStream()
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
	} else if options.prebuilt && options.KeepStore {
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
	statements := []string{"DROP USER IF EXISTS " + Reader.User + ", " + DispatchReader.User}
	for _, table := range append(slices.Sorted(maps.Keys(TypedTables)), "bus") {
		statements = append(statements, "TRUNCATE TABLE events."+table+" SYNC")
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return fmt.Errorf("empty the store: %s: %w", statement, err)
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
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User + ", " + Connect.User,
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

// StopServer stops the store's server name with SIGTERM, as a deployment stops a replica. Its
// graceful stop waits for every open connection, up to shutdown_wait_unfinished, and an idle HTTP
// keep-alive one ends only at keep_alive_timeout, 30 seconds: the test's client holds one, and so
// does the other replica's pool once a part fetch from name ends. So before the signal each other
// running server drops its connection cache until it holds no fetch and no HTTP session, and the
// test closes its idle connections. The drop takes at most keep_alive_timeout in all; past that,
// or when a server does not answer it, the signal goes as without the drop and the stop waits for
// the connections. KillServer does neither: a kill waits for no connection.
func (s *Store) StopServer(t testing.TB, name string) {
	t.Helper()
	s.acted(t, name)
	for _, server := range s.servers {
		if server.Name != name && !s.down[server.Name] {
			dropConnections(t, name, server)
		}
	}
	http.DefaultClient.CloseIdleConnections()
	done := make(chan struct{})
	var finished []chan struct{}
	for _, server := range s.servers {
		if server.Name == name || s.down[server.Name] {
			continue
		}
		end := make(chan struct{})
		finished = append(finished, end)
		go func(server Server) {
			defer close(end)
			client := telemetry.NewClient(server.URL, Admin)
			for {
				state, err := client.Query(context.Background(), "SELECT (SELECT arrayStringConcat(groupArray(source_replica_hostname || ':' || toString(source_replica_port) || ' ' || table || ' ' || result_part_name || ' ' || toString(round(elapsed, 2))), ' | ') FROM system.replicated_fetches) AS fetches, (SELECT count() FROM system.replication_queue) AS queue, (SELECT sum(value) FROM system.metrics WHERE metric = 'HTTPConnectionsTotal') AS http_total, (SELECT sum(value) FROM system.metrics WHERE metric = 'HTTPConnectionsStored') AS http_stored, (SELECT arrayStringConcat(groupArray(user || ' ' || toString(round(elapsed, 2)) || ' ' || substring(query, 1, 60)), ' | ') FROM system.processes WHERE query_id != queryID()) AS processes FORMAT TSKV")
				t.Logf("monitor: stop of %s, %s at %s: %s %v", name, server.Name, time.Now().Format("15:04:05.000"), strings.TrimSpace(state), err)
				select {
				case <-done:
					return
				case <-time.After(time.Second):
				}
			}
		}(server)
	}
	stopping := s.server(t, name)
	processes, perr := telemetry.NewClient(stopping.URL, Admin).Query(context.Background(), "SELECT arrayStringConcat(groupArray(user || ' ' || toString(round(elapsed, 2)) || ' ' || substring(query, 1, 80)), ' | ') FROM system.processes WHERE query_id != queryID() FORMAT TSV")
	http.DefaultClient.CloseIdleConnections()
	t.Logf("probe7: processes on %s just before SIGTERM at %s: %s %v", name, time.Now().Format("15:04:05.000"), strings.TrimSpace(processes), perr)
	ports := []string{stopping.URL[strings.LastIndex(stopping.URL, ":")+1:], stopping.Native[strings.LastIndex(stopping.Native, ":")+1:]}
	pid := probeConns(t, "sockets of "+name+" just before SIGTERM", "", ports)
	end := make(chan struct{})
	finished = append(finished, end)
	go func() {
		defer close(end)
		for {
			select {
			case <-done:
				probeConns(t, "sockets of "+name+" after the stop returned", pid, ports)
				return
			case <-time.After(time.Second):
				probeConns(t, "sockets of "+name+" during the stop", pid, ports)
			}
		}
	}()
	s.takeDown(t, name, "stop", "SIGTERM")
	close(done)
	for _, end := range finished {
		<-end
	}
}

const keepAliveTimeout = 30 * time.Second

func dropConnections(t testing.TB, name string, server Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), keepAliveTimeout)
	defer cancel()
	client := telemetry.NewClient(server.URL, Admin)
	for {
		err := openConnections(ctx, client)
		if err == nil {
			t.Logf("monitor: %s drained for the stop of %s at %s", server.Name, name, time.Now().Format("15:04:05.000"))
			return
		}
		select {
		case <-ctx.Done():
			t.Logf("stop the store's server %s: %s did not drop its connections within %s, so the stop waits for them: %v", name, server.Name, keepAliveTimeout, err)
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func openConnections(ctx context.Context, client *telemetry.Client) error {
	if err := client.Exec(ctx, "SYSTEM DROP CONNECTIONS CACHE"); err != nil {
		return err
	}
	open, err := client.Query(ctx, "SELECT (SELECT count() FROM system.replicated_fetches) + (SELECT sum(value) FROM system.metrics WHERE metric = 'HTTPConnectionsTotal') FORMAT TabSeparated")
	if err != nil {
		return err
	}
	if open = strings.TrimSpace(open); open != "0" {
		return fmt.Errorf("%s fetches and HTTP sessions are open", open)
	}
	return nil
}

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
	applied, err := telemetry.Migrate(t.Context(), s.Client(Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	migrated := time.Now()
	for _, delay := range []time.Duration{0, 8 * time.Second} {
		time.Sleep(time.Until(migrated.Add(delay)))
		for _, server := range s.servers {
			client := telemetry.NewClient(server.URL, Admin)
			parts, err1 := client.Query(t.Context(), "SELECT table, sum(rows) FROM system.parts WHERE database = 'events' AND active AND rows > 0 AND table != 'legion_schema_versions' GROUP BY table ORDER BY table FORMAT TSV")
			rows, err2 := client.Query(t.Context(), "SELECT * FROM (SELECT 'issue_blocked_by_edge_rows' AS t, toString(snapshot_at) AS at, toString(snapshot_rows) AS n, toString(project) AS p, toString(issue_key) AS k, _part AS part FROM events.issue_blocked_by_edge_rows UNION ALL SELECT 'issue_blocker_wait_rows' AS t, toString(snapshot_at) AS at, toString(snapshot_rows) AS n, toString(project) AS p, toString(issue_key) AS k, _part AS part FROM events.issue_blocker_wait_rows UNION ALL SELECT 'tree_fact_rows' AS t, toString(snapshot_at) AS at, toString(snapshot_rows) AS n, toString(project) AS p, toString(issue_key) AS k, _part AS part FROM events.tree_fact_rows) ORDER BY at, t FORMAT TSV")
			refreshes, err3 := client.Query(t.Context(), "SELECT view, toString(status), toString(last_success_time), toString(next_refresh_time) FROM system.view_refreshes WHERE database = 'events' ORDER BY view FORMAT TSV")
			t.Logf("probe7: %s after the live migration ended at %s, %s at %s: tables with rows: %s %v | snapshot rows: %s %v | refreshes: %s %v", delay, migrated.Format("15:04:05.000"), server.Name, time.Now().Format("15:04:05.000"), strings.ReplaceAll(strings.TrimSpace(parts), "\n", " ; "), err1, strings.ReplaceAll(strings.TrimSpace(rows), "\n", " ; "), err2, strings.ReplaceAll(strings.TrimSpace(refreshes), "\n", " ; "), err3)
		}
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
		info := testwait.Until(t, "the reader to take and acknowledge every message of "+name, func() (*nats.ConsumerInfo, bool) {
			info, err := s.JS.ConsumerInfo(stream, name)
			if err != nil {
				t.Fatalf("read durable %s: %v", name, err)
			}
			return info, info.NumPending == 0 && info.NumAckPending == 0 || !deadline.IsZero() && !time.Now().Before(deadline)
		})
		if info.NumPending != 0 || info.NumAckPending != 0 {
			t.Fatalf("the reader did not take and acknowledge every message of %s by %s: %d unread, %d unacknowledged", name, deadline.Format(time.RFC3339), info.NumPending, info.NumAckPending)
		}
	}
}

func (s *Store) CreateControlDatabase(t testing.TB) {
	t.Helper()
	s.execOnEach(t, "CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic")
}

func (s *Store) HoldAcks(t testing.TB, subjects []string, wait, hold time.Duration) (release func()) {
	t.Helper()
	held := map[durable]nats.ConsumerConfig{}
	quoted := make([]string, 0, len(subjects))
	for _, subject := range subjects {
		stream, name, ok := testnatsstream.DurableOf(s.Carried, subject)
		if !ok {
			t.Fatalf("hold the acknowledgements of %s: no durable of the event store reads it", subject)
		}
		quoted = append(quoted, quote(subject))
		d := durable{stream, name}
		if _, ok := held[d]; ok {
			continue
		}
		info, err := s.JS.ConsumerInfo(stream, name)
		if err != nil {
			t.Fatalf("read durable %s of %s: %v", name, stream, err)
		}
		held[d] = info.Config
	}
	s.CreateControlDatabase(t)
	for _, statement := range []string{
		"CREATE TABLE control.held (subject String, body String, slept UInt8) ENGINE = Memory",
		fmt.Sprintf("CREATE MATERIALIZED VIEW control.hold_acks TO control.held DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT subject, body, sleep(%g) AS slept FROM events.bus WHERE subject IN (%s) AND (subject, body) NOT IN (SELECT subject, body FROM control.held)", hold.Seconds(), strings.Join(quoted, ", ")),
	} {
		s.execOnEach(t, statement)
	}
	for d, before := range held {
		config := before
		config.BackOff = []time.Duration{wait, before.AckWait}
		if _, err := s.JS.UpdateConsumer(d.stream, &config); err != nil {
			t.Fatalf("shorten the first acknowledgement wait for %s: %v", d.name, err)
		}
	}
	s.heldSubjects = make(map[string]bool, len(subjects))
	for _, subject := range subjects {
		s.heldSubjects[subject] = true
	}
	if s.heldMessages == nil {
		s.heldMessages = make(map[heldMessageKey]bool)
	}
	released := false
	return func() {
		t.Helper()
		if released {
			return
		}
		released = true
		s.heldSubjects = nil
		for d, before := range held {
			if _, err := s.JS.UpdateConsumer(d.stream, &before); err != nil {
				t.Fatalf("restore the acknowledgement wait for %s: %v", d.name, err)
			}
		}
		for _, statement := range []string{"DROP VIEW control.hold_acks SYNC", "DROP TABLE control.held SYNC"} {
			s.execOnEach(t, statement)
		}
	}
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

type probeSock struct{ local, remote, state, inode string }

func probeSockets() []probeSock {
	var socks []probeSock
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 {
				continue
			}
			socks = append(socks, probeSock{local: probePort(f[1]), remote: probePort(f[2]), state: f[3], inode: f[9]})
		}
	}
	return socks
}

func probePort(address string) string {
	n, _ := strconv.ParseUint(address[strings.LastIndex(address, ":")+1:], 16, 32)
	return strconv.FormatUint(n, 10)
}

func probeOwners() map[string]string {
	owners := map[string]string{}
	fds, _ := filepath.Glob("/proc/[0-9]*/fd/*")
	for _, fd := range fds {
		link, err := os.Readlink(fd)
		if err != nil || !strings.HasPrefix(link, "socket:[") {
			continue
		}
		pid := strings.Split(fd, "/")[2]
		comm, _ := os.ReadFile("/proc/" + pid + "/comm")
		who := pid + "/" + strings.TrimSpace(string(comm))
		if pid == strconv.Itoa(os.Getpid()) {
			who += "(test)"
		}
		owners[link[len("socket:["):len(link)-1]] = who
	}
	return owners
}

func probeConns(t testing.TB, label, pid string, ports []string) string {
	socks := probeSockets()
	owners := probeOwners()
	if pid == "" {
		for _, sock := range socks {
			if sock.state == "0A" && slices.Contains(ports, sock.local) {
				pid = strings.Split(owners[sock.inode], "/")[0]
			}
		}
	}
	var lines []string
	for _, sock := range socks {
		if sock.state == "0A" || sock.state == "06" {
			continue
		}
		owner := owners[sock.inode]
		if !slices.Contains(ports, sock.local) && (pid == "" || !strings.HasPrefix(owner, pid+"/")) {
			continue
		}
		peer := "?"
		for _, other := range socks {
			if other.local == sock.remote && other.remote == sock.local {
				peer = owners[other.inode]
				break
			}
		}
		lines = append(lines, fmt.Sprintf(":%s<->:%s st=%s owner=%s peer=%s", sock.local, sock.remote, sock.state, owner, peer))
	}
	t.Logf("probe7: %s at %s, server pid %s, ports %v: %d sockets: %s", label, time.Now().Format("15:04:05.000"), pid, ports, len(lines), strings.Join(lines, " | "))
	return pid
}
