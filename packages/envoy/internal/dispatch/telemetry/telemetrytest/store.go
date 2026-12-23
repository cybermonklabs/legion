// Package telemetrytest runs Legion's event store for a test: a NATS server holding the two streams
// the reader reads and their two durables, which testnatsstream.ProvisionNotifications and
// ProvisionCI make outside Dispatch's trees (the notification stream as the listener makes it); a
// ClickHouse server with an empty events database and the logins a deployment gives the store; and,
// once the migrations apply, the reader, Redpanda Connect on the configuration the schema ships
// (StartReader). It publishes recorded owner events through each producer's ordinary route
// (Route), a case directory at a time (Case), and waits until the reader has stored every message.
//
// Bazel starts the declared servers before the test. The fixture runs the declared Redpanda
// Connect binary when a test needs a reader, after the migrations. The standalone Docker rig
// uses the image helper instead. For two replicas, both servers share a Keeper.
// StopServer, KillServer and StartServer take one replica down and bring it back.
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

// The ClickHouse server's configuration (clickhouse/legion.xml) and its administrator
// (clickhouse/users.xml), which the store image helper's ClickHouse takes. A builds Job that runs
// ClickHouse as a sidecar mounts the same two files. Each server of a store of two replicas takes
// clickhouse/replica.xml beside them, and its Keeper clickhouse/keeper.xml.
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

// The logins of the test server: its administrator, the schema login the migrations run as, and a
// user of each reader role. The reader's own login is Connect.
var (
	Admin          = telemetry.Login{User: "admin", Password: "admin"}
	Schema         = telemetry.Login{User: "legion_schema", Password: "schema"}
	Reader         = telemetry.Login{User: "legion_read", Password: "read"}
	DispatchReader = telemetry.Login{User: "legion_dispatch", Password: "dispatch"}
)

// schemaGrants are the statements that give the schema login telemetry.SchemaGrants, the grants a
// deployment gives its own and no more, so a migration that needs another grant fails here before
// it fails a deployment.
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

// Options names servers already running, or the images Start runs. All empty, Start runs the
// images the store image helper names (internal/eventstoreimage's Image and testnats.HubImage), and
// StartReader runs its ReaderImage.
type Options struct {
	// ClickHouseURL is the HTTP interface of a ClickHouse that runs clickhouse/legion.xml and
	// clickhouse/users.xml.
	ClickHouseURL string
	// ClickHouseNative is that ClickHouse's native interface, host:port, as the reader reaches it.
	ClickHouseNative string
	// NATSURL is that NATS server as the test and the reader reach it, with JetStream on.
	NATSURL string
	// ReaderBinary is a Redpanda Connect 4.123.0 binary StartReader runs as a subprocess; empty, it
	// runs ReaderImage in a container.
	ReaderBinary string
	// ClickHouseImage, NATSImage and ReaderImage are the images Start and StartReader run where
	// they run their own: a Bazel target's loaded tags (bazel/images/tags.bzl), since its Docker
	// cannot pull a digest.
	ClickHouseImage, NATSImage, ReaderImage string
	// WithoutCI starts the store with no CI stream and no clickhouse-ci durable, as a deployment
	// is until its CI lane is switched on; Store.ProvisionCI makes them later.
	WithoutCI bool
	// NotificationLanes adds subjects the event-store consumer already filters
	// to this test's notification stream, not to the listener's declaration.
	NotificationLanes []string
	// Replicas 2 starts a store of two ClickHouse replicas and one Keeper, the deployment's shape;
	// 0 or 1 starts one server, which embeds its Keeper. A two-replica store uses the
	// test's services if declared, or the image helper for the standalone rig.
	Replicas int
	// ClickHouseMemory caps each ClickHouse container Start runs, in bytes, and its server at 80%
	// of that, clickhouse/legion.xml's share of its 1 GiB; 0 for those 1 GiB. A test given running
	// servers takes theirs.
	ClickHouseMemory int64

	replicaNative [2]string
}

// serverMemoryCap is clickhouse/legion.xml's cap on the server: 80% of its container's 1 GiB.
const serverMemoryCap = "<max_server_memory_usage>858993459</max_server_memory_usage>"

// sizedServerConfig is clickhouse/legion.xml with its server capped at 80% of memory bytes, or as
// it is where memory is 0.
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

// EnvOptions reads the server addresses and reader runfile that Bazel declares. The standalone
// rig can give it running servers and a binary path instead, or name images for the helper.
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
	}
}

// Store is a running event store: ClickHouse at URL, its first server, its database made and the
// logins granted, and the NATS server at NATSURL that the reader reads. Carried is the notification
// lanes the stream captures (testnatsstream.EventStore.Carried), and durables the reader's
// durables the server has, by stream; reader is how the store runs its reader, and running the
// reader that runs now, if one does. id is the image helper's start of the store's servers, ""
// for servers it was given; servers each ClickHouse server it runs, in order, with its addresses
// now; and down the servers StopServer or KillServer took down and StartServer has not brought
// back.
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

	heldSubjects map[string]bool
	heldMessages map[heldMessageKey]bool
	caseMessages map[heldMessageKey]bool
}

// SharedStore owns one pair of servers for a serial test binary. Each Start
// recreates the databases, logins, roles, streams and durables, and starts no
// reader. Tests may change that state until their cleanups have run. The owner
// closes the fixture after testing.M.Run returns.
type SharedStore struct {
	lease   sync.Mutex
	servers helper.StartReply
}

// Start takes a lease on the fixture until the test and its cleanups end.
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

// Close stops the servers the fixture started, if any. It leaves caller-owned
// servers running.
func (s *SharedStore) Close() error {
	if s.servers.ID == "" {
		return nil
	}
	return removeContainers(s.servers.ID)
}

// startStoreContainers has the image helper run the store's servers: one ClickHouse, or, for a
// store of two replicas, two and a Keeper beside them.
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

// replicasOf is the number of ClickHouse servers options ask for. The two-replica
// container fixture cannot take the addresses of another fixture's services.
func replicasOf(t testing.TB, options Options) int {
	t.Helper()
	replicas := max(options.Replicas, 1)
	if replicas > 1 && options.replicaNative == [2]string{} && (options.ClickHouseURL != "" || options.NATSURL != "" || options.ReaderBinary != "") {
		t.Fatalf("the container fixture for %d replicas cannot use outside servers or a reader binary", replicas)
	}
	return replicas
}

// Start makes an event store for t with no migration applied and no reader running: the streams
// and the durables anew (testnatsstream.ProvisionNotifications, then ProvisionCI unless options
// say WithoutCI), the events database anew (a Replicated database under a Keeper path of its own,
// as a deployment makes it, on each server), the schema login with its grants, and no reader role
// or user, which the migrations, GrantReaders and StartReader make. A test given running servers
// shares them with the tests after it, so Start first removes what an earlier test left there:
// the databases events and control, the logins and the roles.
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
		// A copy: StartServer rewrites the store's own list, and a shared start serves many stores.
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
	for _, server := range servers {
		client := telemetry.NewClient(server.URL, Admin)
		for _, statement := range []string{"DROP DATABASE IF EXISTS control SYNC", "DROP DATABASE IF EXISTS events SYNC"} {
			if err := client.Exec(ctx, statement); err != nil {
				t.Fatalf("clear the store on %s: %s: %v", server.Name, statement, err)
			}
		}
	}
	admin := telemetry.NewClient(clickHouse, Admin)
	for _, statement := range []string{
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User + ", " + Connect.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader, legion_bus_writer",
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("clear the store: %s: %v", statement, err)
		}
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
	// Each server joins the one Replicated database under its own replica macro; a store of two
	// replicas keeps its logins in the Keeper both servers share (clickhouse/replica.xml), so the
	// schema login is made once.
	database := "CREATE DATABASE events ENGINE = Replicated('/clickhouse/databases/events_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "', '{shard}', '{replica}')"
	for _, server := range servers {
		if err := telemetry.NewClient(server.URL, Admin).Exec(ctx, database); err != nil {
			t.Fatalf("make the store on %s: %s: %v", server.Name, database, err)
		}
	}
	for _, statement := range append([]string{
		"CREATE USER " + Schema.User + " IDENTIFIED WITH sha256_password BY '" + Schema.Password + "'",
	}, schemaGrants()...) {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store: %s: %v", statement, err)
		}
	}
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable},
		id:       started.ID, servers: servers, down: map[string]bool{}, managedReplicas: options.replicaNative != [2]string{}}
	if !options.WithoutCI {
		store.ProvisionCI(t)
	}
	return store
}

// ProvisionCI makes the CI stream and the clickhouse-ci durable (testnatsstream.ProvisionCI) on a
// store Start made WithoutCI, while ClickHouse runs.
func (s *Store) ProvisionCI(t testing.TB) {
	t.Helper()
	if err := testnatsstream.ProvisionCI([]string{s.NATSURL}, streamSettings); err != nil {
		t.Fatalf("provision the CI stream on %s: %v", s.NATSURL, err)
	}
	s.durables[testnatsstream.CIStream] = testnatsstream.CIDurable
}

// streamSettings are the listener's stream settings the store's streams are made with: the bus's
// defaults, and an environment that names no credential, as the test's NATS takes none, and that
// allows a NATS not on this machine's loopback (internal/bus's AllowRemoteEnvVar, spelled here
// since internal/dispatch reaches internal/bus only through Envoy's public packages): the store's
// NATS in a container is dialled at its address on the store's Docker network, which publishes no
// port (internal/eventstoreimage), and internal/bus refuses that address otherwise.
var streamSettings = testnatsstream.Settings{Environment: func(name string) (string, bool) {
	if name == "ENVOY_ALLOW_REMOTE_NATS" {
		return "1", true
	}
	return testnats.SeedOnly("")(name)
}}

// Client is a client of the store's ClickHouse as login: of its first server that runs.
func (s *Store) Client(login telemetry.Login) *telemetry.Client {
	for _, server := range s.servers {
		if !s.down[server.Name] {
			return telemetry.NewClient(server.URL, login)
		}
	}
	return telemetry.NewClient(s.URL, login)
}

// Servers names the store's ClickHouse servers, in order: clickhouse-1 and clickhouse-2 for a
// store of two replicas.
func (s *Store) Servers() []string {
	names := make([]string, 0, len(s.servers))
	for _, server := range s.servers {
		names = append(names, server.Name)
	}
	return names
}

// ServerClient is a client of the store's ClickHouse server name as login.
func (s *Store) ServerClient(t testing.TB, name string, login telemetry.Login) *telemetry.Client {
	t.Helper()
	return telemetry.NewClient(s.server(t, name).URL, login)
}

// QueryOn answers statement as login on the server name, in TabSeparated, with its last newline
// cut.
func (s *Store) QueryOn(t testing.TB, name string, login telemetry.Login, statement string) string {
	t.Helper()
	answer, err := s.ServerClient(t, name, login).Query(t.Context(), statement+" FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("%s as %s on %s: %v", statement, login.User, name, err)
	}
	return strings.TrimSuffix(answer, "\n")
}

// StopServer stops the store's server name as its pod's deletion does, SIGTERM and a shutdown,
// and returns once it has ended.
func (s *Store) StopServer(t testing.TB, name string) { s.takeDown(t, name, helper.ActionStop) }

// KillServer kills the store's server name, SIGKILL with no shutdown, as a machine's loss of power
// does, and returns once it has ended.
func (s *Store) KillServer(t testing.TB, name string) { s.takeDown(t, name, helper.ActionKill) }

// takeDown does action, a stop or a kill, to the server name.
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

// StartServer starts the store's server name again, on the disk it had, and returns once it
// answers /ping. A container may answer at another bridge address after the restart.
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

// server is the store's server name, failing t where the store has none of that name.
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

// acted fails t where the store runs on servers it was given, which no action of the image
// helper's reaches, or has no server name.
func (s *Store) acted(t testing.TB, name string) {
	t.Helper()
	s.server(t, name)
	if s.id == "" && !s.managedReplicas {
		t.Fatalf("the store's server %s is one it was given, which the store neither stops nor starts", name)
	}
}

// Migrate applies the store's migrations as the schema login, holding no key (a test that runs one
// runner needs none), then starts the store's reader (StartReader).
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
	return applied
}

// GrantReaders makes a user of each reader role the migrations made, as a deployment does.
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

// Query answers statement as login, in TabSeparated, with its last newline cut.
func (s *Store) Query(t testing.TB, login telemetry.Login, statement string) string {
	t.Helper()
	answer, err := s.Client(login).Query(t.Context(), statement+" FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("%s as %s: %v", statement, login.User, err)
	}
	return strings.TrimSuffix(answer, "\n")
}

// AwaitLaterVisibilityWrite waits until ClickHouse's clock reads past the newest written_at of
// events.project_visibility, so a row inserted next carries a later written_at than every row the
// table holds: written_at is the server's now64(3) at the insert, it counts milliseconds, and of
// two rows of one project at one event id the later written_at decides (events.public_projects),
// as a later boot's snapshot does minutes after an earlier one.
func (s *Store) AwaitLaterVisibilityWrite(t testing.TB) {
	t.Helper()
	testwait.Until(t, "ClickHouse's clock to read past the newest written_at of events.project_visibility", func() (string, bool) {
		answer := s.Query(t, Admin, "SELECT toUInt8(now64(3, 'UTC') > (SELECT max(written_at) FROM events.project_visibility))")
		return answer, answer == "1"
	})
}

// natsConfig is the store's NATS configuration: a JetStream file store limit nats-server takes as
// given, with no read of the disk (testnats.LargeFileStoreLimit, as main's CI lane tests give
// their hubs). The CI stream reserves the topology row's byte limit, 101,265 MiB, in the store,
// without writing it; a server with no limit takes 75% of its store directory's free disk, less
// than that on a CI runner, and refuses the stream for insufficient storage resources.
var natsConfig = fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit))

// Settle waits until the reader has taken and acknowledged every message each durable of the
// store's streams holds, so each row those messages make is in its table: the reader acknowledges
// a message only once its insert, with every view under it, has returned. Its bound is the test
// binary's deadline less testwait's margin (testwait.Until).
func (s *Store) Settle(t testing.TB) {
	t.Helper()
	s.settle(t, time.Time{})
}

// SettleBy is Settle bounded by deadline, a phase's own: it fails t where the reader has not taken
// and acknowledged every message by then, so a phase that settles keeps to its own time and leaves
// the phases after it theirs.
func (s *Store) SettleBy(t testing.TB, deadline time.Time) {
	t.Helper()
	s.settle(t, deadline)
}

// settle is Settle, bounded by deadline where it is not zero.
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

// CreateControlDatabase makes the ClickHouse database for a test's control
// tables and views, on each of the store's servers. It leaves any existing
// control objects in place.
func (s *Store) CreateControlDatabase(t testing.TB) {
	t.Helper()
	s.execOnEach(t, "CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic")
}

// HoldAcks makes the reader hold messages on subjects past their durable's
// acknowledgement wait. A view on events.bus delays an insert that contains
// a subject and body it has not held yet, then records the pair. The reader
// writes one block at a time, so redelivery sees the pair and is not delayed.
// The delay is once per block: ClickHouse refuses more than 3 s per block.
// A subject with no durable fails the test. The view runs as its definer
// because the reader cannot read the bus. It is made on each of the store's
// servers, since the reader inserts into whichever it reaches; each server
// records its own pairs, so a redelivery to another server is held once more.
// Release drops the view and restores each durable's original acknowledgement
// wait.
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
		// Subsequent deliveries get the original window even if the insert stalls.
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

// execOnEach runs statement as the administrator on each of the store's servers.
func (s *Store) execOnEach(t testing.TB, statement string) {
	t.Helper()
	for _, server := range s.servers {
		if err := telemetry.NewClient(server.URL, Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s on %s: %v", statement, server.Name, err)
		}
	}
}

// A second publish of the same subject and body cannot be distinguished
// from a redelivery as it enters the store.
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

// Direct is the direct sender: it builds each message of p with its route's own function
// (Publish.Messages), publishes it on its subject with no Nats-Msg-Id, so the stream stores every
// publish, and reads back what the stream stored.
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

// Message is one NATS message: its subject and its bytes.
type Message struct {
	Subject string
	Data    []byte
}
