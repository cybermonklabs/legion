package telemetrytest

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var (
	//go:embed clickhouse/legion.xml
	serverConfig string
	//go:embed clickhouse/users.xml
	usersConfig string
	//go:embed clickhouse/replica.xml
	replicaConfig string
	//go:embed clickhouse/keeper.xml
	keeperConfig string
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
	ClickHouseURL                           string
	ClickHouseNative                        string
	NATSURL                                 string
	ReaderBinary                            string
	ClickHouseImage, NATSImage, ReaderImage string
	WithoutCI                               bool
	NotificationLanes                       []string
	Replicas                                int
	ClickHouseMemory                        int64
	// Migrated says the given servers start with the store already migrated and its reader logins
	// made, as the clickhouse_migrated test service starts them, so the first Start on them in a
	// process neither clears nor makes the store, and that store's MigrateSchema and GrantReaders
	// change nothing.
	Migrated bool

	replicaNative [2]string
}

const serverMemoryCap = "<max_server_memory_usage>858993459</max_server_memory_usage>"

func sizedServerConfig(t testing.TB, memory int64) string {
	t.Helper()
	if memory == 0 {
		return serverConfig
	}
	if !strings.Contains(serverConfig, serverMemoryCap) {
		t.Fatalf("clickhouse/legion.xml holds no %s to size", serverMemoryCap)
	}
	return strings.Replace(serverConfig, serverMemoryCap, fmt.Sprintf("<max_server_memory_usage>%d</max_server_memory_usage>", memory*4/5), 1)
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
		ClickHouseImage:  os.Getenv("TELEMETRY_CLICKHOUSE_IMAGE"),
		NATSImage:        os.Getenv("TELEMETRY_NATS_IMAGE"),
		ReaderImage:      os.Getenv("TELEMETRY_READER_IMAGE"),
		replicaNative:    [2]string{os.Getenv("TELEMETRY_REPLICA_NATIVE_1"), os.Getenv("TELEMETRY_REPLICA_NATIVE_2")},
		Migrated:         os.Getenv("TELEMETRY_CLICKHOUSE_MIGRATED") == "1",
	}
}

type Store struct {
	URL             string
	NATSURL         string
	JS              nats.JetStreamContext
	Carried         []string
	durables        map[string]string
	reader          readerSetup
	running         *runningReader
	id              string
	servers         []helper.Server
	down            map[string]bool
	managedReplicas bool
	migrated        bool

	heldSubjects map[string]bool
	heldMessages map[heldMessageKey]bool
	caseMessages map[heldMessageKey]bool
}

type SharedStore struct {
	lease   sync.Mutex
	servers helper.StartReply
}

func (s *SharedStore) Start(t testing.TB, options Options) *Store {
	t.Helper()
	if options.ClickHouseMemory != 0 {
		t.Fatal("a store of its own size (Options.ClickHouseMemory) cannot share servers: start it with telemetrytest.Start")
	}
	if !s.lease.TryLock() {
		t.Fatal("the shared event store is already in use; its tests must run serially")
	}
	t.Cleanup(s.lease.Unlock)
	if s.servers.ID == "" && (options.ClickHouseURL == "" || options.NATSURL == "") {
		s.servers = startStoreContainers(t, options)
	}
	return startStore(t, options, s.servers)
}

func (s *SharedStore) Close() error {
	if s.servers.ID == "" {
		return nil
	}
	return removeContainers(s.servers.ID)
}

func startStoreContainers(t testing.TB, options Options) helper.StartReply {
	t.Helper()
	args := helper.StartArgs{Kind: helper.KindStore,
		ClickHouseImage: options.ClickHouseImage, ServerConfig: sizedServerConfig(t, options.ClickHouseMemory), UsersConfig: usersConfig,
		ClickHouseMemory: options.ClickHouseMemory, NATSImage: options.NATSImage, NATSConfig: natsConfig}
	if replicas := replicasOf(t, options); replicas > 1 {
		args.Replicas, args.ReplicaConfig, args.KeeperConfig = replicas, replicaConfig, keeperConfig
	}
	return startContainers(t, args, "the store's servers")
}

func replicasOf(t testing.TB, options Options) int {
	t.Helper()
	replicas := max(options.Replicas, 1)
	if replicas > 1 && options.replicaNative == [2]string{} && (options.ClickHouseURL != "" || options.NATSURL != "" || options.ReaderBinary != "") {
		t.Fatalf("the container fixture for %d replicas cannot use outside servers or a reader binary", replicas)
	}
	return replicas
}

func Start(t testing.TB, options Options) *Store {
	t.Helper()
	var servers helper.StartReply
	if options.replicaNative == [2]string{} && (options.ClickHouseURL == "" || options.NATSURL == "") {
		servers = startStoreContainers(t, options)
		t.Cleanup(func() { stopContainers(t, servers.ID, "the store's servers") })
	}
	return startStore(t, options, servers)
}

func startStore(t testing.TB, options Options, started helper.StartReply) *Store {
	t.Helper()
	ctx := t.Context()
	replicas := replicasOf(t, options)
	clickHouse, natsURL := options.ClickHouseURL, options.NATSURL
	reader := readerSetup{binary: options.ReaderBinary, image: options.ReaderImage,
		natsURL: natsURL, clickHouseNative: options.ClickHouseNative, log: filepath.Join(t.TempDir(), "reader.log")}
	servers := []helper.Server{{Name: "clickhouse", URL: clickHouse, Native: options.ClickHouseNative}}
	if started.ID != "" {
		servers = slices.Clone(started.Servers)
		clickHouse, natsURL = started.ClickHouseURL, started.NATSURL
		reader.natsURL, reader.clickHouseNative = started.NATSURL, started.ClickHouseNative
		if reader.binary == "" {
			reader.store = started.ID
			reader.natsURL, reader.clickHouseNative = started.NetworkNATSURL, started.NetworkClickHouse
		}
	} else if options.replicaNative != [2]string{} {
		servers = serviceReplicas(t, options)
		clickHouse = servers[0].URL
		reader.clickHouseNative = servers[0].Native + "," + servers[1].Native
	}
	if len(servers) != replicas {
		t.Fatalf("the store's servers are %d, want %d: %v", len(servers), replicas, servers)
	}
	if options.Migrated && started.ID != "" {
		t.Fatal("Options.Migrated names servers that start with the store migrated, and these are containers the test started, which start empty")
	}
	migrated := options.Migrated && claimSeed(servers)
	if migrated {
		for _, server := range servers {
			awaitActiveReplica(t, server)
		}
	} else if err := PrepareClickHouse(ctx, clickHouse, servers); err != nil {
		t.Fatal(err)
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
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable},
		id:       started.ID, servers: servers, down: map[string]bool{}, managedReplicas: options.replicaNative != [2]string{},
		migrated: migrated}
	if !options.WithoutCI {
		store.ProvisionCI(t)
	}
	return store
}

// seededServers holds the URL of each migrated server that a Start in this process has used.
var seededServers sync.Map

// claimSeed says whether servers still hold only what the seed made, and records that they no
// longer do. The servers start once around the whole test binary, so a later Start, such as a
// repeat under -test.count, meets the rows and logins of the first and clears the store as on
// empty servers.
func claimSeed(servers []helper.Server) bool {
	seeded := true
	for _, server := range servers {
		if _, used := seededServers.LoadOrStore(server.URL, true); used {
			seeded = false
		}
	}
	return seeded
}

func awaitActiveReplica(t testing.TB, server helper.Server) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the events database on "+server.Name+" to mark its replica active", func() (string, bool) {
		active, err := ActiveReplica(ctx, server.URL)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("active: %t", active), active
	})
}

// ActiveReplica says whether the events database on the server at url has marked its replica
// active under the server's own Keeper session, the last step of the replica's start. A server
// that starts from a migrated copy answers /ping before that, and until then refuses each schema
// change with NOT_A_LEADER.
func ActiveReplica(ctx context.Context, url string) (bool, error) {
	answer, err := telemetry.NewClient(url, Admin).Query(ctx, "SELECT count() FROM system.zookeeper"+
		" WHERE path IN (SELECT replica_path FROM system.database_replicas WHERE database = 'events')"+
		" AND name = 'active' AND ephemeralOwner = (SELECT client_id FROM system.zookeeper_connection WHERE name = 'default')")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(answer) == "1", nil
}

// PrepareClickHouse clears an earlier store from servers and makes the events database on each,
// and the schema login and its grants through admin, the URL of the server that keeps the logins,
// so the store's migrations can then fill it.
func PrepareClickHouse(ctx context.Context, admin string, servers []helper.Server) error {
	for _, server := range servers {
		client := telemetry.NewClient(server.URL, Admin)
		for _, statement := range []string{"DROP DATABASE IF EXISTS control SYNC", "DROP DATABASE IF EXISTS events SYNC"} {
			if err := client.Exec(ctx, statement); err != nil {
				return fmt.Errorf("clear the store on %s: %s: %w", server.Name, statement, err)
			}
		}
	}
	logins := telemetry.NewClient(admin, Admin)
	for _, statement := range []string{
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User + ", " + Connect.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader, legion_bus_writer",
	} {
		if err := logins.Exec(ctx, statement); err != nil {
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
		if err := logins.Exec(ctx, statement); err != nil {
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

func (s *Store) StopServer(t testing.TB, name string) { s.takeDown(t, name, helper.ActionStop) }

func (s *Store) KillServer(t testing.TB, name string) { s.takeDown(t, name, helper.ActionKill) }

func (s *Store) takeDown(t testing.TB, name, action string) {
	t.Helper()
	s.acted(t, name)
	if s.down[name] {
		t.Fatalf("%s the store's server %s: it is down already", action, name)
	}
	if s.managedReplicas {
		signal := "SIGTERM"
		if action == helper.ActionKill {
			signal = "SIGKILL"
		}
		serviceReplicaRequest(t, name, "kill", signal)
	} else {
		actContainers(t, helper.StartArgs{Kind: helper.KindStore, Store: s.id, Server: name, Action: action})
	}
	s.down[name] = true
}

func (s *Store) StartServer(t testing.TB, name string) {
	t.Helper()
	s.acted(t, name)
	if !s.down[name] {
		t.Fatalf("start the store's server %s again: it runs", name)
	}
	if s.managedReplicas {
		serviceReplicaRequest(t, name, "start", "")
		awaitServiceReplica(t, s.server(t, name))
		delete(s.down, name)
		return
	}
	reply := actContainers(t, helper.StartArgs{Kind: helper.KindStore, Store: s.id, Server: name, Action: helper.ActionStart})
	if len(reply.Servers) != 1 || reply.Servers[0].Name != name {
		t.Fatalf("start the store's server %s again: the helper answered %v", name, reply.Servers)
	}
	for i := range s.servers {
		if s.servers[i].Name == name {
			s.servers[i] = reply.Servers[0]
		}
	}
	s.URL = s.servers[0].URL
	delete(s.down, name)
}

func (s *Store) server(t testing.TB, name string) helper.Server {
	t.Helper()
	for _, server := range s.servers {
		if server.Name == name {
			return server
		}
	}
	t.Fatalf("the store has no server %s; it has %v", name, s.Servers())
	return helper.Server{}
}

func (s *Store) acted(t testing.TB, name string) {
	t.Helper()
	s.server(t, name)
	if s.id == "" && !s.managedReplicas {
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
	if s.migrated {
		return nil
	}
	applied, err := telemetry.Migrate(t.Context(), s.Client(Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	return applied
}

func (s *Store) GrantReaders(t testing.TB) {
	t.Helper()
	if s.migrated {
		return
	}
	if err := GrantReaderLogins(t.Context(), s.Client(Admin)); err != nil {
		t.Fatal(err)
	}
}

// GrantReaderLogins makes the store's reader logins through client, an Admin client of a server
// that keeps the logins, and grants each its role.
func GrantReaderLogins(ctx context.Context, client *telemetry.Client) error {
	for _, statement := range []string{
		"CREATE USER " + Reader.User + " IDENTIFIED WITH sha256_password BY '" + Reader.Password + "'",
		"GRANT legion_reader TO " + Reader.User,
		"CREATE USER " + DispatchReader.User + " IDENTIFIED WITH sha256_password BY '" + DispatchReader.Password + "'",
		"GRANT legion_dispatch_reader TO " + DispatchReader.User,
	} {
		if err := client.Exec(ctx, statement); err != nil {
			return fmt.Errorf("grant the readers: %s: %w", statement, err)
		}
	}
	return nil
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

var natsConfig = fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit))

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
