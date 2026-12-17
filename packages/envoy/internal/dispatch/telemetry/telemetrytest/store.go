// Package telemetrytest runs Legion's event store for a test: a NATS server holding the two streams
// ClickHouse reads and its two durables, which testnatsstream.ProvisionEventStore makes outside
// Dispatch's trees (the notification stream as the listener makes it), and a ClickHouse server
// whose NATS tables read them, with an empty events database and the logins a deployment gives the
// store. It publishes recorded owner events through each producer's ordinary route (Route), a case
// directory at a time (Case), and waits until ClickHouse has taken every message.
//
// By default both servers run in containers of the test's own, on a Docker network of their own. A
// test given running servers (Options) uses those instead, as a builds Job's sidecars are.
package telemetrytest

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Image is the ClickHouse server the store's tests run: ghcr.io/cybermonklabs/legion/ci, the copy
// of clickhouse-server 26.8.34.13 (.github/ci-images.yaml), the release the transcript store runs.
// keep it a single-line string constant: CI reads it.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:8b28eb09479c36c4533eec7a6268917d04ba3a6fd90e3f4205f70e761b6d7779"

// Collection is the named collection the NATS tables read the bus through, as clickhouse/legion.xml
// names it.
const Collection = "legion_nats"

// The ClickHouse server's configuration (clickhouse/legion.xml) and its administrator
// (clickhouse/users.xml). A builds Job that runs ClickHouse as a sidecar mounts the same two files.
var (
	//go:embed clickhouse/legion.xml
	serverConfig string
	//go:embed clickhouse/users.xml
	usersConfig string
)

// The logins of the test server: its administrator, the schema login the migrations run as, and a
// user of each reader role.
var (
	Admin          = telemetry.Login{User: "admin", Password: "admin"}
	Schema         = telemetry.Login{User: "legion_schema", Password: "schema"}
	Reader         = telemetry.Login{User: "legion_read", Password: "read"}
	DispatchReader = telemetry.Login{User: "legion_dispatch", Password: "dispatch"}
)

// schemaGrants are what the schema login holds: what DISPATCH_CLICKHOUSE_SCHEMA_USER's row of the
// settings table says the migrations need, and no more, so a migration that needs another grant
// fails here before it fails a deployment.
var schemaGrants = []string{
	"GRANT SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW ON events.* TO legion_schema WITH GRANT OPTION",
	"GRANT CREATE ROLE, CREATE SETTINGS PROFILE, CLUSTER ON *.* TO legion_schema",
	"GRANT NATS ON *.* TO legion_schema",
	"GRANT TABLE ENGINE ON NATS TO legion_schema",
	"GRANT NAMED COLLECTION ON " + Collection + " TO legion_schema",
}

// memoryLimit caps the ClickHouse container, as the verification runs cap it.
const memoryLimit = 1 << 30

// startDeadline bounds a server's start until it answers: ClickHouse 26.8 answers /ping within
// about 10 s of its start on a dev box, so a minute and more is a server that will not start.
const startDeadline = 3 * time.Minute

// Options names servers already running, or the images Start runs. All empty, Start runs Image
// and testnats.HubImage.
type Options struct {
	// ClickHouseURL is the HTTP interface of a ClickHouse that runs clickhouse/legion.xml and
	// clickhouse/users.xml, with LEGION_NATS_URL naming the NATS server at NATSURL as ClickHouse
	// reaches it.
	ClickHouseURL string
	// NATSURL is that NATS server as the test reaches it, with JetStream on.
	NATSURL string
	// ClickHouseImage and NATSImage are the images Start runs where it runs its own servers: a
	// Bazel target's loaded tags (bazel/images/tags.bzl), since its Docker cannot pull a digest.
	ClickHouseImage, NATSImage string
	// WithoutCI starts the store with no CI stream and no clickhouse-ci durable, as a deployment
	// is until its CI lane is switched on; Store.ProvisionCI makes them later.
	WithoutCI bool
}

// Store is a running event store: ClickHouse at URL, its database made and the logins granted,
// and the NATS server at NATSURL that ClickHouse reads. Carried is the notification lanes the
// stream captures (testnatsstream.EventStore.Carried), and durables the ClickHouse durables the
// server has, by stream.
type Store struct {
	URL      string
	NATSURL  string
	JS       nats.JetStreamContext
	Carried  []string
	durables map[string]string
}

// Start makes an event store for t with no migration applied: the streams and the durables anew
// (testnatsstream.ProvisionNotifications, then ProvisionCI unless options say WithoutCI), the
// events database anew (a Replicated database under a Keeper path of its own, as a deployment
// makes it), the schema login with its grants, and no reader role or user, which the migrations
// and GrantReaders make. A test given running servers shares them with the tests after it, so
// Start first removes what an earlier test left there: the databases events and control, whose
// NATS tables it drops before their streams go, the logins, the roles and the profile.
func Start(t testing.TB, options Options) *Store {
	t.Helper()
	ctx := t.Context()
	clickHouse, natsURL := options.ClickHouseURL, options.NATSURL
	if clickHouse == "" || natsURL == "" {
		clickHouse, natsURL = startContainers(t, cmp.Or(options.ClickHouseImage, Image), cmp.Or(options.NATSImage, testnats.HubImage))
	}
	admin := telemetry.NewClient(clickHouse, Admin)
	for _, statement := range []string{
		"DROP DATABASE IF EXISTS control SYNC",
		"DROP DATABASE IF EXISTS events SYNC",
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader",
		"DROP SETTINGS PROFILE IF EXISTS legion_dispatch_reader",
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("clear the store: %s: %v", statement, err)
		}
	}
	provisioned, err := testnatsstream.ProvisionNotifications([]string{natsURL}, streamSettings)
	if err != nil {
		t.Fatalf("provision the event store's notification stream on %s: %v", natsURL, err)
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
	for _, statement := range append([]string{
		"CREATE DATABASE events ENGINE = Replicated('/clickhouse/databases/events_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "', '{shard}', '{replica}')",
		"CREATE USER " + Schema.User + " IDENTIFIED WITH sha256_password BY '" + Schema.Password + "'",
	}, schemaGrants...) {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store: %s: %v", statement, err)
		}
	}
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried,
		durables: map[string]string{testnatsstream.NotificationsStream: testnatsstream.NotificationsDurable}}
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
// defaults, and an environment that names no credential, as the test's NATS takes none.
var streamSettings = testnatsstream.Settings{Environment: testnats.SeedOnly("")}

// Client is a client of the store's ClickHouse as login.
func (s *Store) Client(login telemetry.Login) *telemetry.Client {
	return telemetry.NewClient(s.URL, login)
}

// Migrate applies the store's migrations as the schema login, holding no key: a test that runs
// one runner needs none.
func (s *Store) Migrate(t testing.TB) []int {
	t.Helper()
	applied, err := telemetry.Migrate(t.Context(), s.Client(Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, Collection)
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

// natsAlias is the NATS container's name on the store's network, where ClickHouse reaches it.
const natsAlias = "nats"

// The containers' limits (docs/testing/containers-a-test-starts.md): ClickHouse capped at 1 GiB,
// as the plan's container is, with clickhouse/legion.xml sized to fit it; NATS, which holds a few
// hundred small messages, at half a CPU and 256 MiB.
const (
	clickHouseNanoCPUs = 2_000_000_000
	natsNanoCPUs       = 500_000_000
	natsMemory         = 256 << 20
)

// limited is a host configuration modifier that sets a container's CPU and memory limits.
func limited(nanoCPUs, memory int64) func(*container.HostConfig) {
	return func(host *container.HostConfig) {
		host.NanoCPUs = nanoCPUs
		host.Memory = memory
	}
}

// startContainers runs natsImage and clickHouseImage in containers of t's own, on a network of
// their own where ClickHouse reaches NATS at natsAlias, port 4222, and answers ClickHouse's HTTP
// interface and NATS as the test reaches them.
func startContainers(t testing.TB, clickHouseImage, natsImage string) (string, string) {
	t.Helper()
	ctx := t.Context()
	bridge, err := network.New(ctx)
	testcontainers.CleanupNetwork(t, bridge)
	if err != nil {
		t.Fatalf("make the store's network: %v", err)
	}
	natsContainer, err := tcnats.Run(ctx, natsImage, network.WithNetwork([]string{natsAlias}, bridge),
		testcontainers.WithHostConfigModifier(limited(natsNanoCPUs, natsMemory)))
	testcontainers.CleanupContainer(t, natsContainer)
	if err != nil {
		t.Fatalf("start the store's NATS: %v", err)
	}
	natsURL, err := natsContainer.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("read the store's NATS address: %v", err)
	}
	clickHouse, err := testcontainers.Run(ctx, clickHouseImage,
		network.WithNetwork([]string{"clickhouse"}, bridge),
		testcontainers.WithEnv(map[string]string{"LEGION_NATS_URL": net.JoinHostPort(natsAlias, "4222"), "CLICKHOUSE_SKIP_USER_SETUP": "1"}),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{Reader: strings.NewReader(serverConfig), ContainerFilePath: "/etc/clickhouse-server/config.d/legion.xml", FileMode: 0o644},
			testcontainers.ContainerFile{Reader: strings.NewReader(usersConfig), ContainerFilePath: "/etc/clickhouse-server/users.d/legion.xml", FileMode: 0o644},
		),
		testcontainers.WithExposedPorts("8123/tcp"),
		testcontainers.WithHostConfigModifier(limited(clickHouseNanoCPUs, memoryLimit)),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ping").WithPort("8123/tcp").WithStartupTimeout(startDeadline)),
	)
	testcontainers.CleanupContainer(t, clickHouse)
	if err != nil {
		t.Fatalf("start the store's ClickHouse: %v", err)
	}
	endpoint, err := clickHouse.PortEndpoint(ctx, "8123/tcp", "http")
	if err != nil {
		t.Fatalf("read the store's ClickHouse address: %v", err)
	}
	return endpoint, natsURL
}

// Settle waits until ClickHouse has taken and acknowledged every message each durable of the
// store's streams holds, so each row those messages make is in its table: the NATS table
// acknowledges a message only once the insert into its views has returned. Its bound is the test
// binary's deadline less testwait's margin (testwait.Until).
func (s *Store) Settle(t testing.TB) {
	t.Helper()
	for stream, name := range s.durables {
		testwait.Until(t, "ClickHouse to take and acknowledge every message of "+name, func() (*nats.ConsumerInfo, bool) {
			info, err := s.JS.ConsumerInfo(stream, name)
			if err != nil {
				t.Fatalf("read durable %s: %v", name, err)
			}
			return info, info.NumPending == 0 && info.NumAckPending == 0
		})
	}
}

// HoldAcks makes ClickHouse hold each message on subject unacknowledged past the notification
// durable's acknowledgement wait, so the stream delivers it again while ClickHouse still inserts
// it, as it does when ClickHouse stops between an insert and its acknowledgement: the durable
// waits wait for each acknowledgement, and a view of the test's own on events.bus sleeps hold once
// for each block that holds a row on subject, which the NATS table's insert, and so its
// acknowledgement, waits on. The sleep is once a block, not once a row: ClickHouse caps a sleep at
// 3 s a block and fails the insert past it, and a failed insert stops before the views after the
// failing one, so a block of the copies the stream delivered again would reach events.bus and no
// typed table. release drops the view and gives the durable back its 60 s.
func (s *Store) HoldAcks(t testing.TB, subject string, wait, hold time.Duration) (release func()) {
	t.Helper()
	admin := s.Client(Admin)
	for _, statement := range []string{
		"CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic",
		"CREATE TABLE control.held (slept UInt8) ENGINE = Null",
		fmt.Sprintf("CREATE MATERIALIZED VIEW control.hold_acks TO control.held AS SELECT sleep(%g) AS slept FROM events.bus WHERE subject = '%s'", hold.Seconds(), subject),
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("hold the acknowledgements of %s: %s: %v", subject, statement, err)
		}
	}
	urls := []string{s.NATSURL}
	if err := testnatsstream.SetAckWait(urls, testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, wait); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := testnatsstream.SetAckWait(urls, testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, 60*time.Second); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{"DROP VIEW control.hold_acks SYNC", "DROP TABLE control.held SYNC"} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("release the acknowledgements of %s: %s: %v", subject, statement, err)
			}
		}
	}
}

// Publish stores each message on its subject and waits for the stream's acknowledgement.
func (s *Store) Publish(t testing.TB, messages ...Message) {
	t.Helper()
	for _, message := range messages {
		if _, err := s.JS.Publish(message.Subject, message.Data); err != nil {
			t.Fatalf("publish on %s: %v", message.Subject, err)
		}
	}
}

// Message is one NATS message: its subject and its bytes.
type Message struct {
	Subject string
	Data    []byte
}
