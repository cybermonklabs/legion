// Package telemetrytest runs Legion's event store for a test: a NATS server holding the two streams
// the reader reads and their two durables, which testnatsstream.ProvisionNotifications and
// ProvisionCI make outside Dispatch's trees (the notification stream as the listener makes it); a
// ClickHouse server with an empty events database and the logins a deployment gives the store; and,
// once the migrations apply, the reader, Redpanda Connect on the configuration the schema ships
// (StartReader). It publishes recorded owner events through each producer's ordinary route
// (Route), a case directory at a time (Case), and waits until the reader has stored every message.
//
// By default both servers run in containers of the test's own, on a Docker network of their own,
// and the reader in a third, which a helper process runs for the test binary (storeimage.go). A
// test given running servers (Options) uses those instead, as a builds Job's sidecars are, and a
// test given a reader binary runs the reader as a subprocess.
package telemetrytest

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storeimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The ClickHouse server's configuration (clickhouse/legion.xml) and its administrator
// (clickhouse/users.xml), which the store image helper's ClickHouse takes. A builds Job that runs
// ClickHouse as a sidecar mounts the same two files.
var (
	//go:embed clickhouse/legion.xml
	serverConfig string
	//go:embed clickhouse/users.xml
	usersConfig string
)

// The logins of the test server: its administrator, the schema login the migrations run as, and a
// user of each reader role. The reader's own login is Connect.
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
}

// Options names servers already running, or the images Start runs. All empty, Start runs the
// images the store image helper names (cmd/storeimage's Image and testnats.HubImage), and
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
	// ReaderConfig is the configuration StartReader runs the reader on; empty, the one the schema
	// ships (telemetry.ReaderConfig). A control that needs a reader without one of its rules gives
	// a copy of it here.
	ReaderConfig []byte
	// WithoutCI starts the store with no CI stream and no clickhouse-ci durable, as a deployment
	// is until its CI lane is switched on; Store.ProvisionCI makes them later.
	WithoutCI bool
}

// EnvOptions are the Options the environment names, so every package whose tests run the store
// reads the same settings: a running store (a builds Job's sidecars: TELEMETRY_CLICKHOUSE_URL,
// TELEMETRY_CLICKHOUSE_NATIVE, TELEMETRY_NATS_URL), a reader binary (TELEMETRY_READER_BIN), or the
// images a Bazel target loads (TELEMETRY_CLICKHOUSE_IMAGE, TELEMETRY_NATS_IMAGE,
// TELEMETRY_READER_IMAGE). With none set, Start runs its own servers from the images the store
// image helper names, and StartReader runs its reader image.
func EnvOptions() Options {
	return Options{
		ClickHouseURL:    os.Getenv("TELEMETRY_CLICKHOUSE_URL"),
		ClickHouseNative: os.Getenv("TELEMETRY_CLICKHOUSE_NATIVE"),
		NATSURL:          os.Getenv("TELEMETRY_NATS_URL"),
		ReaderBinary:     os.Getenv("TELEMETRY_READER_BIN"),
		ClickHouseImage:  os.Getenv("TELEMETRY_CLICKHOUSE_IMAGE"),
		NATSImage:        os.Getenv("TELEMETRY_NATS_IMAGE"),
		ReaderImage:      os.Getenv("TELEMETRY_READER_IMAGE"),
	}
}

// Store is a running event store: ClickHouse at URL, its database made and the logins granted,
// and the NATS server at NATSURL that the reader reads. Carried is the notification lanes the
// stream captures (testnatsstream.EventStore.Carried), and durables the reader's durables the
// server has, by stream; reader is how the store runs its reader, and running the reader that
// runs now, if one does.
type Store struct {
	URL      string
	NATSURL  string
	JS       nats.JetStreamContext
	Carried  []string
	durables map[string]string
	reader   readerSetup
	running  *runningReader
}

// Start makes an event store for t with no migration applied and no reader running: the streams
// and the durables anew (testnatsstream.ProvisionNotifications, then ProvisionCI unless options
// say WithoutCI), the events database anew (a Replicated database under a Keeper path of its own,
// as a deployment makes it), the schema login with its grants, and no reader role or user, which
// the migrations, GrantReaders and StartReader make. A test given running servers shares them with
// the tests after it, so Start first removes what an earlier test left there: the databases events
// and control, the logins, the roles and the profile.
func Start(t testing.TB, options Options) *Store {
	t.Helper()
	ctx := t.Context()
	clickHouse, natsURL := options.ClickHouseURL, options.NATSURL
	reader := readerSetup{binary: options.ReaderBinary, image: options.ReaderImage, config: options.ReaderConfig,
		natsURL: natsURL, clickHouseNative: options.ClickHouseNative, log: filepath.Join(t.TempDir(), "reader.log")}
	if clickHouse == "" || natsURL == "" {
		servers := startContainers(t, helper.StartArgs{Kind: helper.KindStore,
			ClickHouseImage: options.ClickHouseImage, ServerConfig: serverConfig, UsersConfig: usersConfig,
			NATSImage: options.NATSImage, NATSConfig: natsConfig}, "the store's servers")
		t.Cleanup(func() { stopContainers(t, servers.ID, "the store's servers") })
		clickHouse, natsURL = servers.ClickHouseURL, servers.NATSURL
		reader.natsURL, reader.clickHouseNative = servers.NATSURL, servers.ClickHouseNative
		if reader.binary == "" {
			reader.store = servers.ID
			reader.natsURL, reader.clickHouseNative = servers.NetworkNATSURL, servers.NetworkClickHouse
		}
	}
	admin := telemetry.NewClient(clickHouse, Admin)
	for _, statement := range []string{
		"DROP DATABASE IF EXISTS control SYNC",
		"DROP DATABASE IF EXISTS events SYNC",
		"DROP USER IF EXISTS " + Schema.User + ", " + Reader.User + ", " + DispatchReader.User + ", " + Connect.User,
		"DROP ROLE IF EXISTS legion_reader, legion_dispatch_reader, legion_bus_writer",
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
	store := &Store{URL: clickHouse, NATSURL: natsURL, JS: js, Carried: provisioned.Carried, reader: reader,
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

// Migrate applies the store's migrations as the schema login, holding no key (a test that runs one
// runner needs none), then starts the store's reader (StartReader).
func (s *Store) Migrate(t testing.TB) []int {
	t.Helper()
	applied, err := telemetry.Migrate(t.Context(), s.Client(Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	if err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	s.StartReader(t)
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
	for stream, name := range s.durables {
		testwait.Until(t, "the reader to take and acknowledge every message of "+name, func() (*nats.ConsumerInfo, bool) {
			info, err := s.JS.ConsumerInfo(stream, name)
			if err != nil {
				t.Fatalf("read durable %s: %v", name, err)
			}
			return info, info.NumPending == 0 && info.NumAckPending == 0
		})
	}
}

// HoldAcks makes the reader hold each message on subjects unacknowledged past its durable's
// acknowledgement wait, so the stream delivers it again while the reader still inserts it, as it
// does when the reader stops between an insert and its acknowledgement: each durable that reads a
// subject (testnatsstream.DurableOf) waits wait for each acknowledgement, and a view of the test's
// own on events.bus sleeps hold once for each block that holds a row on a subject, which the
// reader's insert, and so its acknowledgement, waits on. A subject no durable reads fails t: no
// hold could make the stream deliver it again. The sleep is once a block, not once a row:
// ClickHouse caps a sleep at 3 s a block and fails the insert past it, and a failed insert stops
// before the views after the failing one, so a block of the copies the stream delivered again
// would reach events.bus and no typed table. The view runs as its definer, the administrator,
// since the reader's login may insert into the bus and read nothing. release, which runs once
// however often it is called, drops the view and gives each durable back its own wait.
func (s *Store) HoldAcks(t testing.TB, subjects []string, wait, hold time.Duration) (release func()) {
	t.Helper()
	held := map[durable]time.Duration{}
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
		held[d] = info.Config.AckWait
	}
	for _, statement := range []string{
		"CREATE DATABASE IF NOT EXISTS control ENGINE = Atomic",
		"CREATE TABLE control.held (slept UInt8) ENGINE = Null",
		fmt.Sprintf("CREATE MATERIALIZED VIEW control.hold_acks TO control.held DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(%g) AS slept FROM events.bus WHERE subject IN (%s)", hold.Seconds(), strings.Join(quoted, ", ")),
	} {
		s.exec(t, statement)
	}
	urls := []string{s.NATSURL}
	for d := range held {
		if err := testnatsstream.SetAckWait(urls, d.stream, d.name, wait); err != nil {
			t.Fatal(err)
		}
	}
	released := false
	return func() {
		t.Helper()
		if released {
			return
		}
		released = true
		for d, before := range held {
			if err := testnatsstream.SetAckWait(urls, d.stream, d.name, before); err != nil {
				t.Fatal(err)
			}
		}
		for _, statement := range []string{"DROP VIEW control.hold_acks SYNC", "DROP TABLE control.held SYNC"} {
			s.exec(t, statement)
		}
	}
}

// Direct is the direct sender: it builds each message of p with its route's own function
// (Publish.Messages), publishes it on its subject under the Nats-Msg-Id its producer sends
// (ProducerMsgID), so the stream and the reader judge it as they judge the producer's, and reads
// back what the stream stored.
func Direct(t testing.TB, s *Store, p Publish) Sent {
	t.Helper()
	messages, err := p.Messages()
	if err != nil {
		t.Fatalf("%s: %v", p.Path, err)
	}
	sent := Sent{Duplicate: len(messages) > 0}
	for _, message := range messages {
		msg := &nats.Msg{Subject: message.Subject, Data: message.Data}
		if id := ProducerMsgID(message.Subject, message.Data); id != "" {
			msg.Header = nats.Header{nats.MsgIdHdr: []string{id}}
		}
		ack, err := s.JS.PublishMsg(msg)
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

// ProducerMsgID is the Nats-Msg-Id the producer of a message with data on subject sends, which the
// reader's rules require (reader/redpanda-connect.yaml): on the CI lane, the envelope's source event
// id (bus.Client.PublishCI); on the notification stream, bus.envelopeMsgID's key, the dedupe key
// where it names its event (contracts.DedupeKeyNamesTheUpstreamEvent) and else the event id, with
// the subject (bus.ForwardMsgID). That is bus.envelopeMsgID itself for an envelope on its own topic,
// and Dispatch's outbox's id for its copy on the project's form of an issue's subject
// (outbox.OwnerSubjects). A delivery exception, an envelope with neither key and a body that is no
// envelope have none. The routes' own tests (cmd/listener's TestOneRecordThroughTheListener,
// cmd/dispatch's event store boot test) hold the producers to the same ids through the reader.
func ProducerMsgID(subject string, data []byte) string {
	var item contracts.Envelope
	if json.Unmarshal(data, &item) != nil {
		return ""
	}
	if strings.HasPrefix(subject, contracts.CITopicPrefix) {
		return item.SourceEventID
	}
	if strings.HasPrefix(item.Topic, bus.ExceptionTopicPrefix) {
		return ""
	}
	if contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		return bus.ForwardMsgID(item.DedupeKey, subject)
	}
	if strings.TrimSpace(item.EventID) == "" {
		return ""
	}
	return bus.ForwardMsgID(item.EventID, subject)
}

// Message is one NATS message: its subject and its bytes.
type Message struct {
	Subject string
	Data    []byte
}
