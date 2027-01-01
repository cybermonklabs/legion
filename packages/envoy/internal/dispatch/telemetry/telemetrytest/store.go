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

	// OwnDDLWait makes MigrateSchema, on a store of two replicas, wait for the other replica
	// itself (replicatedDDL) in place of ClickHouse's distributed DDL wait, which polls with a
	// sleep of 50 ms more on each try. Without it, MigrateSchema sends each statement as
	// production's telemetry.Migrate does, with ClickHouse's own wait.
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
	ownDDLWait      bool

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
	// Count the store before the first change to the servers, so that a test that goes on from a
	// store an earlier test left (Continue) sees that this one took the servers even if it fails
	// part way.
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
		t.Logf("took the prebuilt store that %s restored when it started", servers[0].Name)
	} else if options.prebuilt && options.KeepSchema {
		if err := emptyStore(ctx, admin); err != nil {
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
		t.Logf("made an empty store on %s", strings.Join(serverNames(servers), ", "))
	}
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable},
		servers:  servers, down: map[string]bool{}, managedReplicas: replicated, holdsViews: options.holdsViews, ownDDLWait: options.OwnDDLWait}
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

// MigrateSchema applies the event store's migrations as the schema login, with telemetry.Migrate.
// Each statement keeps ClickHouse's own wait for every replica, as in production, unless the store
// was started with Options.OwnDDLWait. For a statement that adds an entry to the log of the
// Replicated database events, ClickHouse waits for every replica by polling with a sleep of 50 ms
// more on each try, so it answers about 50 ms after both replicas applied the statement, on each of
// some 350 statements. With OwnDDLWait the statements therefore go through replicatedDDL. A
// statement that ClickHouse's own parser, through formatQuerySingleLine, finds no ON CLUSTER in
// goes to the first replica with distributed_ddl_task_timeout = 0, which applies it before it
// answers; the proxy then waits for the other replica itself, and answers only after that replica,
// in a state ClickHouse read from Keeper in that answer, holds the same database in Keeper, has a
// log pointer that has reached the entry the first replica made, and wrote the status 0 in that
// entry's finished node, which is the record ClickHouse's own wait reads. The wait ends, as
// ClickHouse's does, after the schema login's distributed_ddl_task_timeout, and a statement whose
// other replica does not reach the entry, records it as failed, or whose state cannot be read,
// fails. Any other statement, ON CLUSTER or one the parser refuses, goes to ClickHouse unchanged
// and keeps its own wait and the errors of its hosts. OwnDDLWait on a store with no other replica
// fails.
func (s *Store) MigrateSchema(t testing.TB) []int {
	t.Helper()
	client := s.Client(Schema)
	if s.ownDDLWait {
		client = s.replicatedDDL(t)
	}
	applied, err := telemetry.Migrate(t.Context(), client, Unlocked)
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	t.Logf("applied %d migrations to the store on %s", len(applied), strings.Join(s.Servers(), ", "))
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
