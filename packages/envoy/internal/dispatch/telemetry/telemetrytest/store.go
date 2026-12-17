// Package telemetrytest runs Legion's event store for a test: a NATS server holding the two streams
// ClickHouse reads and its two durables, as the listener declares them, and a ClickHouse server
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
	"errors"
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
)

// Image is the ClickHouse server the store's tests run: ghcr.io/cybermonklabs/legion/ci, the copy
// of clickhouse-server 26.8.34.13 (.github/ci-images.yaml), the release the transcript store runs.
// keep it a single-line string constant: CI reads it.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:8b28eb09479c36c4533eec7a6268917d04ba3a6fd90e3f4205f70e761b6d7779"

// The streams, the durables and the named collection, as the listener and a deployment name them.
const (
	Collection            = "legion_nats"
	NotificationsStream   = "ENVOY_NOTIFICATIONS"
	CIStream              = "ENVOY_CI_EVENTS"
	NotificationsConsumer = "clickhouse-notifications"
	CIConsumer            = "clickhouse-ci"
	CIFilter              = "notifications.ci.>"
)

// NotificationsFilters are the subjects clickhouse-notifications takes: the owners' own lanes,
// never the copies the bus fans out to recipients.
var NotificationsFilters = []string{
	"notifications.dispatch.>",
	"notifications.legion.*.state",
	"notifications.legion.*.worker",
	"notifications.github.>",
	"notifications.envoy.refused_message_end.>",
}

// notificationsSubjects are the subjects the test's ENVOY_NOTIFICATIONS captures: every lane the
// durable reads, and a recipient's copy (notifications.agent.>), which it must not.
var notificationsSubjects = []string{
	"notifications.agent.>",
	"notifications.dispatch.>",
	"notifications.envoy.>",
	"notifications.github.>",
	"notifications.legion.>",
}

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
}

// Store is a running event store: ClickHouse at URL, its database made and the logins granted,
// and the NATS server ClickHouse reads.
type Store struct {
	URL string
	JS  nats.JetStreamContext
}

// Start makes an event store for t with no migration applied: the streams and the durables anew,
// the events database anew (a Replicated database under a Keeper path of its own, as a deployment
// makes it), the schema login with its grants, and no reader role or user, which the migrations
// and GrantReaders make. A test given running servers shares them with the tests after it, so
// Start removes what an earlier test left there first.
func Start(t testing.TB, options Options) *Store {
	t.Helper()
	ctx := t.Context()
	clickHouse, natsURL := options.ClickHouseURL, options.NATSURL
	if clickHouse == "" || natsURL == "" {
		clickHouse, natsURL = startContainers(t, cmp.Or(options.ClickHouseImage, Image), cmp.Or(options.NATSImage, testnats.HubImage))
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
	makeStreams(t, js)
	store := &Store{URL: clickHouse, JS: js}
	admin := store.Client(Admin)
	for _, statement := range []string{
		"DROP DATABASE IF EXISTS events SYNC",
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader",
		"DROP SETTINGS PROFILE IF EXISTS legion_dispatch_reader",
		"CREATE DATABASE events ENGINE = Replicated('/clickhouse/databases/events_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "', '{shard}', '{replica}')",
		"CREATE USER " + Schema.User + " IDENTIFIED WITH sha256_password BY '" + Schema.Password + "'",
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store: %s: %v", statement, err)
		}
	}
	for _, grant := range schemaGrants {
		if err := admin.Exec(ctx, grant); err != nil {
			t.Fatalf("grant the schema login: %s: %v", grant, err)
		}
	}
	return store
}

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

// makeStreams makes the two streams and the two durables anew, as the listener declares them:
// pull, explicit acknowledgement, every message from the first, no delivery limit, 10,000
// acknowledgements pending and a 60 s acknowledgement wait.
func makeStreams(t testing.TB, js nats.JetStreamContext) {
	t.Helper()
	for _, stream := range []*nats.StreamConfig{
		{Name: NotificationsStream, Subjects: notificationsSubjects, Storage: nats.FileStorage},
		{Name: CIStream, Subjects: []string{CIFilter}, Storage: nats.FileStorage},
	} {
		if err := js.DeleteStream(stream.Name); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("delete stream %s: %v", stream.Name, err)
		}
		if _, err := js.AddStream(stream); err != nil {
			t.Fatalf("make stream %s: %v", stream.Name, err)
		}
	}
	durable := func(name string, filters []string) *nats.ConsumerConfig {
		return &nats.ConsumerConfig{
			Durable:        name,
			FilterSubjects: filters,
			AckPolicy:      nats.AckExplicitPolicy,
			DeliverPolicy:  nats.DeliverAllPolicy,
			ReplayPolicy:   nats.ReplayInstantPolicy,
			MaxDeliver:     -1,
			MaxAckPending:  10_000,
			AckWait:        60 * time.Second,
		}
	}
	if _, err := js.AddConsumer(NotificationsStream, durable(NotificationsConsumer, NotificationsFilters)); err != nil {
		t.Fatalf("make durable %s: %v", NotificationsConsumer, err)
	}
	if _, err := js.AddConsumer(CIStream, durable(CIConsumer, []string{CIFilter})); err != nil {
		t.Fatalf("make durable %s: %v", CIConsumer, err)
	}
}

// natsAlias is the NATS container's name on the store's network, where ClickHouse reaches it.
const natsAlias = "nats"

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
	natsContainer, err := tcnats.Run(ctx, natsImage, network.WithNetwork([]string{natsAlias}, bridge))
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
		testcontainers.WithHostConfigModifier(func(host *container.HostConfig) { host.Memory = memoryLimit }),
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

// Settle waits until ClickHouse has taken and acknowledged every message each durable's stream
// holds, so each row those messages make is in its table: the NATS table acknowledges a message
// only once the insert into its views has returned. Its bound is the test binary's deadline less
// testwait's margin (testwait.Until).
func (s *Store) Settle(t testing.TB) {
	t.Helper()
	for _, durable := range []struct{ stream, name string }{{NotificationsStream, NotificationsConsumer}, {CIStream, CIConsumer}} {
		testwait.Until(t, "ClickHouse to take and acknowledge every message of "+durable.name, func() (*nats.ConsumerInfo, bool) {
			info, err := s.JS.ConsumerInfo(durable.stream, durable.name)
			if err != nil {
				t.Fatalf("read durable %s: %v", durable.name, err)
			}
			return info, info.NumPending == 0 && info.NumAckPending == 0
		})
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

func (m Message) String() string { return fmt.Sprintf("%s: %s", m.Subject, m.Data) }
