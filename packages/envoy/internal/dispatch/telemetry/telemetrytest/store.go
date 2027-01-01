package telemetrytest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	Logger                *slog.Logger
	// Migrations is the number of migrations the schema holds. A Start of the two replicas needs it:
	// MigrateSchema checks that the first migration after a reset applied that many.
	Migrations int

	// OwnDDLWait makes MigrateSchema, on a store of two replicas, wait for the other replica and
	// for the hosts of an ON CLUSTER statement itself (replicatedDDL) in place of ClickHouse's
	// distributed DDL wait, which polls with a sleep of 50 ms more on each try. Without it,
	// MigrateSchema sends each statement as production's telemetry.Migrate does, with ClickHouse's
	// own wait.
	OwnDDLWait bool

	replicaNative [2]string
	prebuilt      bool
	backup        string
	holdsViews    bool
}

func EnvOptions() Options {
	return Options{
		ClickHouseURL:    os.Getenv("TELEMETRY_CLICKHOUSE_URL"),
		ClickHouseNative: os.Getenv("TELEMETRY_CLICKHOUSE_NATIVE"),
		NATSURL:          os.Getenv("TELEMETRY_NATS_URL"),
		ReaderBinary:     cmp.Or(runfile(os.Getenv("TELEMETRY_READER_RUNFILE")), os.Getenv("TELEMETRY_READER_BIN")),
		replicaNative:    [2]string{os.Getenv("TELEMETRY_REPLICA_NATIVE_1"), os.Getenv("TELEMETRY_REPLICA_NATIVE_2")},
		prebuilt:         os.Getenv("TELEMETRY_CLICKHOUSE_STATE") != "",
		backup:           runfile(os.Getenv("TELEMETRY_CLICKHOUSE_BACKUP_RUNFILE")),
		holdsViews:       os.Getenv("TELEMETRY_CLICKHOUSE_HOLDS_VIEWS") != "",
	}
}

// runfile is the path of the runfile at path, or "" for "".
func runfile(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Join(cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), filepath.FromSlash(path))
}

type Server struct {
	Name   string
	URL    string
	Native string
}

type Store struct {
	URL      string
	NATSURL  string
	JS       nats.JetStreamContext
	Carried  []string
	durables map[string]string
	reader   readerSetup
	running  *runningReader
	// keepsReader keeps the running reader when the test that started it ends (KeepReader).
	keepsReader     bool
	servers         []Server
	down            map[string]bool
	managedReplicas bool
	streams         testnatsstream.Settings
	// reset holds whether Start dropped the store and no migration has run on it since.
	reset bool
	// migrations is Options.Migrations.
	migrations int
	ownDDLWait bool

	heldSubjects map[string]bool
	heldMessages map[heldMessageKey]bool
	caseMessages map[heldMessageKey]bool

	holdsViews     bool
	startAtRefresh map[string]bool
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
	storesStarted.Add(1)
	// A reader a test kept (KeepReader) belongs to the store that test left. This store takes
	// the same NATS durables and the same ClickHouse, and resets them, so that reader stops
	// here rather than reading beside this store's own.
	if problems, stopped := stopKeptReaders(); stopped > 0 {
		t.Logf("stopped %d reader(s) a test before kept: this store takes the same servers", stopped)
		for _, problem := range problems {
			t.Error(problem)
		}
	}
	reader := readerSetup{binary: options.ReaderBinary,
		natsURL: natsURL, clickHouseNative: options.ClickHouseNative, dir: t.TempDir()}
	reader.log = filepath.Join(reader.dir, "reader.log")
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
	streams := streamSettings
	streams.Logger = options.Logger
	provisioned, err := testnatsstream.ProvisionNotifications([]string{natsURL}, streams, options.NotificationLanes...)
	if err != nil {
		t.Fatalf("provision the event store's notification stream on %s: %v", natsURL, err)
	}
	admin := telemetry.NewClient(clickHouse, Admin)
	reset := false
	if first := !prebuiltLeased.Swap(true); options.prebuilt && first {
		testwait.Until(t, "the prebuilt store's events database to take statements", func() (string, bool) {
			ready, err := PrebuiltStoreReady(ctx, admin)
			if err != nil {
				t.Fatalf("wait for the prebuilt store's events database: %v", err)
			}
			return fmt.Sprint(ready), ready
		})
		t.Logf("took the prebuilt store that %s restored when it started", servers[0].Name)
	} else if options.KeepSchema && (options.prebuilt || replicated && liveMigrated.Swap(false)) {
		if err := emptyStore(ctx, admin, servers); err != nil {
			t.Fatal(err)
		}
	} else if options.prebuilt && options.backup != "" && !replicated {
		// The server restored this backup when it started; a later case gets the same store
		// back, not a migration of an empty one.
		started := time.Now()
		if err := RestoreStore(ctx, servers[0], options.backup, options.holdsViews); err != nil {
			t.Fatal(err)
		}
		t.Logf("restored the prebuilt store on %s in %s (refreshable views held: %t)", servers[0].Name, time.Since(started), options.holdsViews)
	} else {
		if err := ResetStore(ctx, admin, servers); err != nil {
			t.Fatal(err)
		}
		reset = true
		t.Logf("made an empty store on %s", strings.Join(serverNames(servers), ", "))
	}
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable},
		servers:  servers, down: map[string]bool{}, managedReplicas: replicated, holdsViews: options.holdsViews, reset: reset, migrations: options.Migrations, ownDDLWait: options.OwnDDLWait, streams: streams}
	if !options.WithoutCI {
		store.ProvisionCI(t)
	}
	return store
}

var prebuiltLeased atomic.Bool

// liveMigrated holds whether, since this process last reset a store, a Start reset the two replicas
// and its first migration applied Options.Migrations migrations while each replica ran: MigrateSchema
// checks the count, each replica's ledger and, on each replica, a mark it wrote into a Memory table
// before the migration and reads after it, and fails the case when one differs. The next Start of the
// two replicas with KeepSchema then keeps that schema, emptied of rows, rather than reset it, and
// clears liveMigrated, so a second such Start resets. A stop or a kill of a replica clears it too, so
// no Start keeps a pair one of whose replicas was stopped or killed after the migration.
var liveMigrated atomic.Bool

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

func emptyStore(ctx context.Context, admin *telemetry.Client, servers []Server) error {
	if err := admin.Exec(ctx, "DROP USER IF EXISTS "+Reader.User+", "+DispatchReader.User+", "+DispatchRows.User+", "+ReaderPlans.User); err != nil {
		return fmt.Errorf("empty the store: drop the readers: %w", err)
	}
	// Each server lists the tables that hold rows on it, so a row one replica has not yet sent the
	// other is found where it is.
	for _, server := range servers {
		client := telemetry.NewClient(server.URL, Admin)
		if err := client.Exec(ctx, "DROP DATABASE IF EXISTS control SYNC"); err != nil {
			return fmt.Errorf("empty the store on %s: drop control: %w", server.Name, err)
		}
		if err := EmptyTables(ctx, client); err != nil {
			return fmt.Errorf("empty the store on %s: %w", server.Name, err)
		}
	}
	return nil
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
	liveMigrated.Store(false)
	if err := clearStore(ctx, admin, servers); err != nil {
		return err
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

// RestoreStore clears the store on server as ResetStore does, then restores the prebuilt store
// in backup (cmd/storestate), which the server restored when it started: with holdViews, on a
// server that holds its refreshable views from its start, as RestoreHeldFixture does.
func RestoreStore(ctx context.Context, server Server, backup string, holdViews bool) error {
	if err := clearStore(ctx, telemetry.NewClient(server.URL, Admin), []Server{server}); err != nil {
		return err
	}
	restore := RestoreFixture
	if holdViews {
		restore = RestoreHeldFixture
	}
	if err := restore(ctx, server.URL, backup); err != nil {
		return fmt.Errorf("restore the prebuilt store in %s on %s: %w", backup, server.Name, err)
	}
	return nil
}

// HoldsViews reports whether the store's server holds its refreshable views from its start
// (TELEMETRY_CLICKHOUSE_HOLDS_VIEWS, bazel/clickhouse/run-clickhouse.sh's CLICKHOUSE_HOLD_VIEWS):
// its restore starts none of them, and a case starts each view it refreshes (StartAtRefresh).
func (s *Store) HoldsViews() bool {
	return s.holdsViews
}

// StartAtRefresh records that each of views, held, starts with the case's next refresh of it
// (TakeStart). A held view that has never run runs as it starts, so a start before that refresh
// would run it once more.
func (s *Store) StartAtRefresh(views ...string) {
	if s.startAtRefresh == nil {
		s.startAtRefresh = map[string]bool{}
	}
	for _, view := range views {
		s.startAtRefresh[view] = true
	}
}

// TakeStart reports whether view starts with this refresh (StartAtRefresh), and if so records
// that it has started.
func (s *Store) TakeStart(view string) bool {
	start := s.startAtRefresh[view]
	delete(s.startAtRefresh, view)
	return start
}

// Continue gives the store to t, a test that goes on from the store an earlier test left: it
// changes nothing in the store and connects to its NATS for t, whose connection the earlier test's
// cleanup closed. Where that test kept the store's reader (KeepReader), the same reader reads on
// for t, and Continue only checks that it still answers, which saves t the reader's start;
// otherwise Continue starts one for t, as Migrate did for the earlier test. The reader's log and
// its configuration are in a directory the test binary owns, not in a test's temporary directory,
// so a kept reader writes a log that each test after it can still read.
func (s *Store) Continue(t testing.TB) {
	t.Helper()
	conn, err := nats.Connect(s.NATSURL)
	if err != nil {
		t.Fatalf("connect to the store's NATS at %s: %v", s.NATSURL, err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	s.JS = js
	if s.running == nil {
		s.StartReader(t)
		return
	}
	s.requireReaderRuns(t)
	s.logReaderAtFailure(t)
}

// clearStore drops the store's databases on each server, and its logins and roles.
func clearStore(ctx context.Context, admin *telemetry.Client, servers []Server) error {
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
	return nil
}

// Unlocked is a telemetry.Lock that holds no key, for a store that has one runner.
func Unlocked(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
	return fn(ctx, func(context.Context) error { return nil })
}

// MigrateBefore applies the embedded migrations older than version with no key held, and refuses a
// store that records version or a later one. A test then stores rows as the release before version
// would and applies the rest with telemetry.Migrate.
func MigrateBefore(ctx context.Context, client *telemetry.Client, version int) ([]int, error) {
	return migrateRelease(ctx, client, func(migration pgmigrate.Migration) bool { return migration.Version < version })
}

// baseLacks is how many of the newest migrations MigrateBase leaves out where the change adds none, so
// that one pass of the runner over its store applies several: cmd/dispatch's boot test applies one.
const baseLacks = 2

// MigrateBase applies the embedded migrations whose versions the schema files named in base have, with
// no key held: the store that the change's own migrations meet (cmd/storestate). A file
// renamed since then keeps its version, and a store that recorded the version skips it. Where the
// change adds a file, the store holds every version of base, so that a file older than base's newest
// runs after it, as a running store applies it. Where base has every version, or names no file, the
// baseLacks newest stay out.
func MigrateBase(ctx context.Context, client *telemetry.Client, base []string) ([]int, error) {
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		return nil, err
	}
	held := make(map[int]bool, len(migrations))
	added := false
	for _, migration := range migrations {
		held[migration.Version] = slices.ContainsFunc(base, func(name string) bool {
			return strings.HasPrefix(name, strconv.Itoa(migration.Version)+"_")
		})
		added = added || !held[migration.Version]
	}
	if len(base) == 0 || !added {
		for index, migration := range migrations {
			held[migration.Version] = index < len(migrations)-baseLacks
		}
	}
	return migrateRelease(ctx, client, func(migration pgmigrate.Migration) bool { return held[migration.Version] })
}

func migrateRelease(ctx context.Context, client *telemetry.Client, holds func(pgmigrate.Migration) bool) ([]int, error) {
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		return nil, err
	}
	release := slices.DeleteFunc(slices.Clone(migrations), func(migration pgmigrate.Migration) bool { return !holds(migration) })
	applied, err := telemetry.MigrateWith(ctx, client, Unlocked, release)
	if err != nil {
		return applied, err
	}
	recorded, err := client.Query(ctx, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version FORMAT TabSeparated")
	if err != nil {
		return applied, fmt.Errorf("read the migrations the store records: %w", err)
	}
	for version := range strings.FieldsSeq(recorded) {
		if !slices.ContainsFunc(release, func(migration pgmigrate.Migration) bool { return strconv.Itoa(migration.Version) == version }) {
			return applied, fmt.Errorf("the store records clickhouse migration %s, which the release asked for does not hold", version)
		}
	}
	return applied, nil
}

func (s *Store) ProvisionCI(t testing.TB) {
	t.Helper()
	if err := testnatsstream.ProvisionCI([]string{s.NATSURL}, s.streams); err != nil {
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
	return serverNames(s.servers)
}

func serverNames(servers []Server) []string {
	names := make([]string, 0, len(servers))
	for _, server := range servers {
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

// FlushLogs writes the logs of the server that Client reads. ClickHouse answers a statement before it
// logs the statement's end, so FlushLogs first waits for each statement that runs there to leave.
func (s *Store) FlushLogs(t testing.TB) {
	t.Helper()
	flushLogs(t, s.Client(Admin))
}

// FlushLogsOn is FlushLogs for the server of that name.
func (s *Store) FlushLogsOn(t testing.TB, name string) {
	t.Helper()
	flushLogs(t, s.ServerClient(t, name, Admin))
}

func flushLogs(t testing.TB, admin *telemetry.Client) {
	t.Helper()
	read := func(statement string) string {
		answer, err := admin.Query(t.Context(), statement+" FORMAT TabSeparated")
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return strings.TrimSpace(answer)
	}
	running := read("SELECT arrayStringConcat(groupArray(query_id), ' ') FROM system.processes WHERE query_id != queryID()")
	testwait.Until(t, "the statements that ran before the flush to end", func() (string, bool) {
		left := read("SELECT arrayStringConcat(groupArray(query_id), ' ') FROM system.processes WHERE has(splitByChar(' ', " + quote(running) + "), query_id)")
		return left, left == ""
	})
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatalf("flush the logs: %v", err)
	}
}

// StopServer stops one of the store's two replicas through the service controller, as KillServer
// kills it. On clickhouse_replicas_first_migrated a test can stop or kill only the second one:
// telemetrytest knows the first by its name in clickhouse_replicas.
func (s *Store) StopServer(t testing.TB, name string) { s.takeDown(t, name, "stop", "SIGTERM") }

// DropConnections readies a graceful stop of the store's server name that should not wait out idle
// connections; StopServer drops none. A graceful stop waits for every open connection, up to
// shutdown_wait_unfinished, and an idle HTTP keep-alive one ends only at keep_alive_timeout, 30
// seconds. The other replica's pool holds one once a part fetch from name ends. So does
// http.DefaultTransport once a request through it reached name, as the /ping with which StartServer
// waits for a server it started again does. So each other running server drops its connection cache
// until it holds no fetch and no HTTP session, and the test closes the idle connections of
// http.DefaultTransport, which http.DefaultClient uses. The drop takes at most keep_alive_timeout in
// all; past that, or when a server does not answer it, it logs that and returns, and the stop that
// follows waits for the connections.
func (s *Store) DropConnections(t testing.TB, name string) {
	t.Helper()
	s.acted(t, name)
	for _, server := range s.servers {
		if server.Name != name && !s.down[server.Name] {
			dropConnections(t, name, server)
		}
	}
	http.DefaultClient.CloseIdleConnections()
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
	liveMigrated.Store(false)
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

// PauseFetches stops the replicated fetches of each replicated table of events on the store's
// server name with SYSTEM STOP FETCHES, one table at a time, and returns resume. A table counts as
// stopped once its stop is sent, so one whose answer is lost counts too. resume runs SYSTEM START
// FETCHES on each table stopped, tries every one, and fails the test on any error. A table stays
// stopped until resume or a restart of name; when the test ends, a cleanup starts each table still
// stopped.
func (s *Store) PauseFetches(t testing.TB, name string) (resume func()) {
	t.Helper()
	client := s.ServerClient(t, name, Admin)
	tables, err := client.Query(t.Context(), "SELECT table FROM system.replicas WHERE database = 'events' ORDER BY table FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("stop the fetches of %s: list its replicated tables of events: %v", name, err)
	}
	var stopped []string
	start := func(ctx context.Context) error {
		var left []string
		var errs []error
		for _, table := range stopped {
			if err := client.Exec(ctx, "SYSTEM START FETCHES events.`"+table+"`"); err != nil {
				left = append(left, table)
				errs = append(errs, fmt.Errorf("events.%s: %w", table, err))
			}
		}
		stopped = left
		if len(errs) > 0 {
			return fmt.Errorf("start the fetches of %s again: %w", name, errors.Join(errs...))
		}
		return nil
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), keepAliveTimeout)
		defer cancel()
		if err := start(ctx); err != nil {
			t.Error(err)
		}
	})
	for table := range strings.FieldsSeq(tables) {
		stopped = append(stopped, table)
		if err := client.Exec(t.Context(), "SYSTEM STOP FETCHES events.`"+table+"`"); err != nil {
			t.Fatalf("stop the fetches of %s: events.%s: %v; stopped before it: %v", name, table, err, stopped[:len(stopped)-1])
		}
	}
	if len(stopped) == 0 {
		t.Fatalf("stop the fetches of %s: it has no replicated table of events", name)
	}
	t.Logf("stopped the fetches of %s's %d replicated tables of events: %v", name, len(stopped), stopped)
	return func() {
		t.Helper()
		if err := start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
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

// MigrateSchema applies the event store's migrations as the schema login, with telemetry.Migrate.
// Each statement keeps ClickHouse's own wait for every replica, as in production, unless the store
// was started with Options.OwnDDLWait. For a statement that adds an entry to the log of the
// Replicated database events, and for an ON CLUSTER statement, ClickHouse waits for every replica
// or host by polling with a sleep of 50 ms more on each try, so it answers about 50 ms after the
// last of them applied the statement, on each of some 470 statements. With OwnDDLWait the
// statements therefore go through replicatedDDL, a proxy (ProxyStatements) that sends each to the
// first replica with distributed_ddl_task_timeout = 0, after it checked that each other replica
// holds the events database at the first replica's path in Keeper. A statement with no ON
// CLUSTER, which is one in which the word CLUSTER does not appear or one that ClickHouse's own
// parser, through formatQuerySingleLine, finds no ON CLUSTER in, the first replica applies before
// it answers; the proxy then runs SYSTEM SYNC DATABASE REPLICA events on each other replica, which
// returns once that replica applied the last entry of the database's log. An ON CLUSTER statement
// ClickHouse puts in its distributed DDL queue and answers at once; the proxy then waits until each
// host the statement's entry names wrote the status 0 in that entry's finished node, which is the
// record ClickHouse's own wait reads for it. Each wait ends, as ClickHouse's does, after the schema
// login's distributed_ddl_task_timeout, and a statement that a replica or host does not reach, or
// that a host records as failed, fails. A statement the parser refuses goes to ClickHouse
// unchanged and keeps its own wait and the errors of its hosts. OwnDDLWait on a store with no
// other replica fails.
func (s *Store) MigrateSchema(t testing.TB) []int {
	t.Helper()
	live := s.reset && s.managedReplicas && len(s.down) == 0
	s.reset = false
	var mark string
	if live {
		if s.migrations <= 0 {
			t.Fatalf("the two-replica store was reset, but Options.Migrations is %d, so whether its first migration applies every one is unknown", s.migrations)
		}
		mark = s.markServers(t)
	}
	client := s.Client(Schema)
	if s.ownDDLWait {
		client = s.replicatedDDL(t)
	}
	applied, err := telemetry.Migrate(t.Context(), client, Unlocked)
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	t.Logf("applied %d migrations to the store on %s", len(applied), strings.Join(s.Servers(), ", "))
	if !live {
		return applied
	}
	if len(applied) != s.migrations {
		t.Fatalf("the store was reset, so its first migration applies all %d migrations, but it applied %d: %v", s.migrations, len(applied), applied)
	}
	versions := make([]string, len(applied))
	for i, version := range applied {
		versions[i] = strconv.Itoa(version)
	}
	const ledger = "SELECT arrayStringConcat(groupArray(toString(version)), ',') FROM (SELECT version FROM events.legion_schema_versions FINAL ORDER BY version)"
	for _, server := range s.servers {
		if err := s.ServerClient(t, server.Name, Admin).Exec(t.Context(), "SYSTEM SYNC REPLICA events.legion_schema_versions"); err != nil {
			t.Fatalf("wait for %s to hold the migration ledger: %v", server.Name, err)
		}
		if held := s.QueryOn(t, server.Name, Admin, ledger); held != strings.Join(versions, ",") {
			t.Fatalf("the store was reset, so its first migration applies every version that each replica's ledger then holds, but %s holds %s and the migration applied %v", server.Name, held, applied)
		}
	}
	for _, server := range s.servers {
		if held := s.QueryOn(t, server.Name, Admin, "SELECT arrayStringConcat(groupArray(token), ',') FROM "+liveMark); held != mark {
			t.Fatalf("%s started again after the store marked it before the migration: its Memory table %s holds %q, not the mark %s, so the migration did not run on two live replicas", server.Name, liveMark, held, mark)
		}
		if err := s.ServerClient(t, server.Name, Admin).Exec(t.Context(), "DROP TABLE "+liveMark+" SYNC"); err != nil {
			t.Fatalf("drop %s on %s: %v", liveMark, server.Name, err)
		}
	}
	t.Logf("the two replicas ran from before the migration to after it (each still held the mark %s), and each one's ledger holds the %d versions it applied", mark, len(applied))
	liveMigrated.Store(true)
	return applied
}

// liveMark is the Memory table into which markServers writes its mark.
const liveMark = "default.telemetrytest_live_mark"

// markServers writes a new mark into liveMark on each of the store's servers and returns it. A server
// keeps the rows of a Memory table only while it runs, so one that starts again after the mark holds
// none, however soon it starts again.
func (s *Store) markServers(t testing.TB) string {
	t.Helper()
	mark := uuid.NewString()
	statement := "CREATE OR REPLACE TABLE " + liveMark + " (token String) ENGINE = Memory AS SELECT '" + mark + "' AS token"
	for _, server := range s.servers {
		if err := s.ServerClient(t, server.Name, Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("mark %s before the migration: %s: %v", server.Name, statement, err)
		}
	}
	return mark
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
