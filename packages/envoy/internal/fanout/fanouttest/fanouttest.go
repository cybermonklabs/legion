//go:build unix

// Package fanouttest is the rig every fan-out test starts from: fan-out's stores, each made in its
// store account through the applier production's provisioning uses (Stores); a cluster of the
// account layout nativeaccounts renders, whose users are fan-out's storage user, alone in a
// JetStream-disabled serving account, a role-service stand-in, the test writer and an operator in
// each store account (StartRig), and, on a rig of RigConfig.Clients, ClientsAccount under an auth
// callout the rig answers (Rig.ConnectClient); a connection as fan-out's storage user through a
// proxy that records every subject it publishes (Rig.ConnectFanout), or one dialled as a
// deployment dials it through a proxy of its own (Rig.DialStorage); a writer hold of a store
// account (Rig.HoldWriters); and, under the natslive tag, the three-server cluster of the same
// layout a fence-proof test runs on (Cluster).
package fanouttest

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// Options shorten fan-out's streams for a test, as its check asks; the zero value is the
// declared settings.
type Options struct {
	// NotificationsAge is ENVOY_NOTIFICATIONS' age and duplicate window, which the copy fence
	// expires by; 0 for the bus's own, contracts.DeliveryDuplicateWindow.
	NotificationsAge time.Duration
	// NotificationsMaxBytes and MailboxesMaxBytes are each stream's byte limit, which a test of a
	// soft limit sets small; 0 for none, as the fixed settings declare none.
	NotificationsMaxBytes, MailboxesMaxBytes int64
	// Partitions is the partition count whose reader durables of envoy_presence and
	// envoy_session_positions Stores makes (ProvisionReaders); 0 makes none.
	Partitions uint32
	// NotificationsAllowDeletes makes ENVOY_NOTIFICATIONS without deny_delete and deny_purge. A case
	// that deletes from its middle to stand for damage (a server that repairs a damaged block loses
	// the messages past the damage, and the stream's deleted list names them though it refuses every
	// delete) denies both again once its delete is made (DenyNotificationsDeletes), before an owner
	// reads the stream, since under them no validation record's claim can be checked
	// (store.ErrClaimUnavailable) and no owner of partition 0 activates; a case that keeps them
	// allowed is one of a reader that must answer that unavailable.
	NotificationsAllowDeletes bool
	// NotificationsAllowPurges makes ENVOY_NOTIFICATIONS without deny_purge while it keeps
	// deny_delete, for a case of a reader that must refuse a stream from which a purge can take a
	// message other than by age.
	NotificationsAllowPurges bool
	// NotificationsAllowMsgTTL makes ENVOY_NOTIFICATIONS allow a per-message TTL (Nats-TTL), for a
	// case of a reader that must refuse a stream whose messages can leave other than by age.
	NotificationsAllowMsgTTL bool
	// ControlMaxBytes is ENVOY_CONTROL's byte limit, which a test of a full control store sets
	// small; 0 for none, as its fixed settings declare none (LiftControlByteLimit).
	ControlMaxBytes int64
	// ControlAge is ENVOY_CONTROL's age, which a test of a pass copy that ages out sets short; 0 for
	// its fixed settings' own.
	ControlAge time.Duration
	// LivenessAge is the liveness bucket's age, how long it keeps a key after its last write: short
	// where a test waits for a crashed or stopped owner's key to age out, long where an owner's key
	// must outlast a slow step, such as a cut connection across a restore; 0 for its fixed settings'
	// own. A test that sets it runs its owners at LivenessEvery.
	LivenessAge time.Duration
	// PresenceAge is envoy_presence's age, after which a presence its session does not write again
	// leaves the bucket with no marker, which a test of the presence rule sets short; 0 for its fixed
	// settings' own, which keep each presence until its key is deleted.
	PresenceAge time.Duration
	// StoreRoom is the room of the in-memory stores that a world built with these options gives
	// its rig (RigConfig.StoreRoom); 0 for MemoryStoreRoom (RigStoreRoom). Stores reads none of it.
	StoreRoom uint64
	// FileStore keeps every member's JetStream store on the pod's disk, under the test's temporary
	// directory, for a case whose claim rests on the file store, which it names; "" keeps the stores
	// in memory (RigStoreRoom).
	FileStore FileStoreClaim
}

// FileStoreClaim is why a case keeps its stores on disk (Options.FileStore): the four claims that
// rest on the file store. Every other case runs on memory, since a raft snapshot's rename that
// stalls on a Job pod's disk fails the clean-up of a case whose own checks passed.
type FileStoreClaim string

const (
	FileStoreRestart  FileStoreClaim = "a server restart that keeps its data"
	FileStoreSnapshot FileStoreClaim = "a snapshot or restore"
	FileStoreBackup   FileStoreClaim = "a backup"
	FileStoreDisk     FileStoreClaim = "a disk measurement"
)

// MemoryStoreRoom is the room of the in-memory stores of a world whose options name none: a case's
// largest fill, a stream's 1 MiB byte limit on three members, holds in it with margin.
const MemoryStoreRoom = 16 << 20

// RigStoreRoom is the RigConfig.StoreRoom of a world built with o: 0, the pod's disk, for a case
// that names its file-store claim, and otherwise o.StoreRoom or MemoryStoreRoom.
func (o Options) RigStoreRoom() uint64 {
	if o.FileStore != "" {
		return 0
	}
	return cmp.Or(o.StoreRoom, MemoryStoreRoom)
}

// LivenessEvery is the renewal interval (store.Config.LivenessEvery) of an owner whose liveness
// bucket Stores made with o: store.LivenessEvery in the proportion o's LivenessAge holds to the fixed
// age, so a renewal keeps the same share of the key's age; 0, the store's own, for the fixed age.
func (o Options) LivenessEvery() time.Duration {
	if o.LivenessAge == 0 {
		return 0
	}
	fixed := topology.FanoutLivenessFixedSettings().Bucket.TTL
	return time.Duration(float64(o.LivenessAge) * float64(store.LivenessEvery) / float64(fixed))
}

// declared are the stores Stores makes, in the order it makes them, with options applied:
//
//   - ENVOY_NOTIFICATIONS: its subjects as the provisioning table's row declares them
//     (nativeaccounts.NotificationsSubjects), its 72-hour age and duplicate window, discard new,
//     three file copies and a stream identity of its own; it refuses deletes and purges, so only age
//     takes a message from it, and per-message TTLs, so no writer's Nats-TTL is stored there.
//   - ENVOY_CONTROL, as topology.ControlFixedSettings declares it, with a stream identity, and a
//     duplicate window no longer than an age the options shorten.
//   - ENVOY_MAILBOXES, as topology.MailboxFixedSettings declares it, with a stream identity.
//   - envoy_fanout and its liveness bucket, as topology.FanoutStateFixedSettings and
//     topology.FanoutLivenessFixedSettings declare them, with a liveness age the options shorten.
//   - envoy_presence and envoy_session_positions, as their owners' fixed settings declare them
//     (topology.PresenceFixedSettings and SessionPositionsFixedSettings), each made as the stream
//     its bucket row declares with a stream identity of its own, under which an owner reads it,
//     which a bucket row cannot state, and envoy_presence with an age the options set.
//   - envoy_transfers, as topology.TransfersFixedSettings declares it.
func declared(options Options) []topology.Store {
	age := cmp.Or(options.NotificationsAge, contracts.DeliveryDuplicateWindow)
	notifications := topology.Store{
		Stream: &natsgo.StreamConfig{
			Name:        bus.Stream,
			Subjects:    nativeaccounts.NotificationsSubjects(),
			Retention:   natsgo.LimitsPolicy,
			MaxAge:      age,
			Duplicates:  age,
			MaxBytes:    options.NotificationsMaxBytes,
			Discard:     natsgo.DiscardNew,
			DenyDelete:  !options.NotificationsAllowDeletes,
			DenyPurge:   !options.NotificationsAllowDeletes && !options.NotificationsAllowPurges,
			AllowMsgTTL: options.NotificationsAllowMsgTTL,
			Storage:     natsgo.FileStorage,
			Replicas:    3,
			Metadata:    map[string]string{bus.StreamIDMetadataKey: id.New()},
		},
		Owner:  "test fixture",
		Source: "internal/bus's stream with the native control families and the private wake lane the provisioning table's row of ENVOY_NOTIFICATIONS adds",
	}
	control := topology.ControlFixedSettings()
	control.Stream.MaxBytes = options.ControlMaxBytes
	control.Stream.MaxAge = cmp.Or(options.ControlAge, control.Stream.MaxAge)
	control.Stream.Duplicates = min(control.Stream.Duplicates, control.Stream.MaxAge)
	control.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	mailboxes := topology.MailboxFixedSettings()
	mailboxes.Stream.MaxBytes = options.MailboxesMaxBytes
	mailboxes.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	state := topology.FanoutStateFixedSettings()
	stateConfig := state.Config()
	stateConfig.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	state.Stream, state.Bucket = &stateConfig, nil
	presence, positions := topology.PresenceFixedSettings(), topology.SessionPositionsFixedSettings()
	presence.Bucket.TTL = options.PresenceAge
	for _, row := range []*topology.Store{&presence, &positions} {
		config := row.Config()
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
		row.Stream, row.Bucket = &config, nil
	}
	liveness := topology.FanoutLivenessFixedSettings()
	liveness.Bucket.TTL = cmp.Or(options.LivenessAge, liveness.Bucket.TTL)
	return []topology.Store{
		notifications,
		control,
		mailboxes,
		state,
		liveness,
		presence,
		positions,
		topology.TransfersFixedSettings(),
	}
}

// Stores makes fan-out's stores (declared, with options) on the cluster ops reach, which holds
// none of them, each in its store account (the rig's placement) on that account's operator
// connection, through internal/topology's Apply, the applier production's provisioning makes every
// store with, so no store of a fan-out test is made another way, and returns their rows once each
// holds its three copies settled. Apply makes a store whose row declares atomic batch publishes with
// them allowed, envoy_fanout's and ENVOY_MAILBOXES'. A store the cluster held already would be
// updated rather than made, which is no part of a rig, so it fails the test.
func Stores(t testing.TB, ops Operators, options Options) []topology.Store {
	t.Helper()
	stores := declared(options)
	for _, account := range nativeaccounts.StoreAccounts {
		var rows []topology.Store
		for _, store := range stores {
			if ops.placement.Of(store.Name()) == account {
				rows = append(rows, store)
			}
		}
		if len(rows) == 0 {
			continue
		}
		conn := ops.conns[account]
		changes, err := reconcile.Apply(testnats.Context(t), conn, rows)
		if err != nil {
			t.Fatalf("make fan-out's stores of %s through the applier: %v", account, err)
		}
		for _, row := range rows {
			if !slices.Contains(changes, reconcile.Change{Stream: row.Name()}) {
				t.Fatalf("the applier did not make %s, which %s held already: its changes are %v", row.Name(), account, changes)
			}
		}
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open %s's JetStream: %v", account, err)
		}
		for _, row := range rows {
			testnats.AwaitStreamCopies(t, js, row.Name(), row.Config().Replicas)
		}
	}
	ProvisionReaders(t, ops, options.Partitions)
	return stores
}

// Users are the users of a rig's accounts, each held to the grant nativeaccounts.Accounts gives
// it.
type Users struct {
	// Fanout is fan-out's storage user, alone in nativeaccounts.FanoutAccount, whose connections
	// take nativeaccounts.FanoutInboxPrefix.
	Fanout testnats.CatchupUser
	// RoleService stands in for the role service, in nativeaccounts.RoleAccount.
	RoleService testnats.CatchupUser
	// Writer is the test writer, in nativeaccounts.ServingAccount: it stores the test sources and
	// the keys of the buckets it stands in for.
	Writer testnats.CatchupUser
	// operators are the operator users, one in each store account, by account.
	operators map[string]testnats.CatchupUser
	// ready is the public key of the no_auth_user a check of every member's JetStream connects as.
	ready string
	// durables are fan-out's durables on ENVOY_NOTIFICATIONS, which its grant names.
	durables []string
	// partitions is the partition count whose reader durables its grant names.
	partitions uint32
	// placement is the case's starting state of the stores (RigConfig.Placement).
	placement       nativeaccounts.Placement
	clients         *clients
	progressReaders []nativeaccounts.ProgressReader
}

// newUsers are fresh users of a layout of config.
func newUsers(t testing.TB, config RigConfig) Users {
	t.Helper()
	user := func(inboxPrefix string) testnats.CatchupUser {
		seed, public := testnats.User(t)
		return testnats.CatchupUser{Seed: seed, Public: public, InboxPrefix: inboxPrefix}
	}
	u := Users{
		Fanout:          user(nativeaccounts.FanoutInboxPrefix),
		RoleService:     user(""),
		Writer:          user(""),
		operators:       map[string]testnats.CatchupUser{},
		durables:        config.Durables,
		partitions:      config.Partitions,
		placement:       config.Placement,
		progressReaders: config.ProgressReaders,
	}
	for _, account := range nativeaccounts.StoreAccounts {
		u.operators[account] = user("")
	}
	_, u.ready = testnats.User(t)
	if config.Clients {
		u.clients = newClients(t)
	}
	return u
}

// Operator is the operator user of the store account that holds stream.
func (u Users) Operator(stream string) testnats.CatchupUser {
	return u.operators[u.placement.Of(stream)]
}

// authorization is the accounts block of u (nativeaccounts.Accounts) and its no_auth_user, which
// every member of a rig takes; on a rig of RigConfig.Clients, also ClientsAccount, written inside
// that block, and the auth callout into it, whose auth users are every static user of the layout
// and the callout's own. A layout the renderer refuses, fan-out's users in an account with
// JetStream among them, fails the test before any server starts.
func (u Users) authorization(t testing.TB) string {
	t.Helper()
	operators := map[string]string{}
	static := []string{u.Fanout.Public, u.RoleService.Public, u.Writer.Public, u.ready}
	for account, user := range u.operators {
		operators[account] = user.Public
	}
	for _, account := range nativeaccounts.StoreAccounts {
		static = append(static, u.operators[account].Public)
	}
	for _, reader := range u.progressReaders {
		static = append(static, reader.NKey)
	}
	layout := nativeaccounts.Layout{
		FanoutAccount:   nativeaccounts.FanoutAccount,
		Durables:        u.durables,
		Partitions:      u.partitions,
		Fanout:          []string{u.Fanout.Public},
		RoleService:     u.RoleService.Public,
		Writer:          u.Writer.Public,
		Operators:       operators,
		Ready:           u.ready,
		Placement:       u.placement,
		ProgressReaders: u.progressReaders,
	}
	if u.clients != nil {
		layout.MoveBackImporters = []string{ClientsAccount}
	}
	accounts, err := nativeaccounts.Accounts(layout)
	if err != nil {
		t.Fatalf("the rig refuses to start: %v", err)
	}
	noAuthUser := "no_auth_user: " + strconv.Quote(u.ready) + "\n"
	if u.clients == nil {
		return accounts + noAuthUser
	}
	return strings.TrimSuffix(accounts, "}\n") + u.clients.account() + "}\n" + u.clients.authorization(static) + noAuthUser
}

// Operators are the operator's connection to each store account, as the operator's tool opens one
// per account and picks the account by stream: each may ask anything of its account's JetStream.
// Operators a Move answers also name the member that restored each stream it moved, which
// MoveLeaders moves that stream's leader off.
type Operators struct {
	conns     map[string]*natsgo.Conn
	js        map[string]jetstream.JetStream
	leaders   map[string]*bus.Client
	placement nativeaccounts.Placement
	restorers map[string]string
}

// Conn is the operator's connection to the store account that holds stream.
func (o Operators) Conn(stream string) *natsgo.Conn {
	return o.conns[o.placement.Of(stream)]
}

// AccountConn is the operator's connection to account, one of nativeaccounts.StoreAccounts.
func (o Operators) AccountConn(account string) *natsgo.Conn {
	return o.conns[account]
}

// JetStream is the JetStream of the operator's connection to the store account that holds stream.
func (o Operators) JetStream(stream string) jetstream.JetStream {
	return o.js[o.placement.Of(stream)]
}

// AccountJetStream is the JetStream of the operator's connection to account.
func (o Operators) AccountJetStream(account string) jetstream.JetStream {
	return o.js[account]
}

// Leader makes the operator's reads at the leader of a stream of the store account that holds
// stream.
func (o Operators) Leader(stream string) *bus.Client {
	return o.leaders[o.placement.Of(stream)]
}

// connectOperators is a connection to url as each store account's operator, each closed when the
// test ends.
func (u Users) connectOperators(t testing.TB, url string) Operators {
	t.Helper()
	ops := Operators{conns: map[string]*natsgo.Conn{}, js: map[string]jetstream.JetStream{}, leaders: map[string]*bus.Client{}, placement: u.placement}
	for account, user := range u.operators {
		conn, err := testnats.AwaitConnectSeed(t, url, "", user.Options(t)...)
		if err != nil {
			t.Fatalf("connect to %s as %s's operator: %v", url, account, err)
		}
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open %s's JetStream: %v", account, err)
		}
		ops.conns[account], ops.js[account], ops.leaders[account] = conn, js, &bus.Client{Conn: conn}
	}
	return ops
}

// Rig is a three-server cluster in this process with the account layout nativeaccounts renders
// for its users.
type Rig struct {
	*testnats.Cluster
	Users
}

// RigConfig is what a rig holds beyond its fixed users.
type RigConfig struct {
	// Durables are the names of fan-out's durables on ENVOY_NOTIFICATIONS, by their canonical
	// names, that the storage user reads through: a scan arm's one for each partition, or the
	// router's one.
	Durables []string
	// Partitions is the partition count whose reader durables of envoy_presence and
	// envoy_session_positions the storage user reads through (nativeaccounts.Layout).
	Partitions uint32
	// Placement is a case's starting state of the stores, nil for nativeaccounts.AccountOf's: the
	// layout's crossings and every operator's pick of an account follow it.
	Placement nativeaccounts.Placement
	// StoreRoom, when nonzero, keeps every member's JetStream store under /dev/shm once it has
	// StoreRoom bytes free (testnats.StartClusterConfigOnMemoryFilesystem); 0 keeps each store
	// under the test's temporary directory.
	StoreRoom uint64
	// Clients adds ClientsAccount, written inside the layout's accounts block, under an auth
	// callout the rig answers on every member: it admits the operator entry of BROKER_NATS_SERVICES
	// (OperatorEntry) and a session's client (SessionClient), each holding the publish of fan-out's
	// move-back endpoint, and the account imports that endpoint from the fan-out account under its
	// own name with share, so a request's Nats-Request-Info names its sender, as Envoy's CLIENTS
	// does. Every static user of the layout is an auth user of the callout. A rig without it has no
	// callout.
	Clients bool
	// ProgressReaders are test-only identities limited to the progress barrier's exact reads.
	ProgressReaders []nativeaccounts.ProgressReader
}

// StartRig starts a rig of config and returns once it is ready, with its auth callout answering
// where config.Clients asks for one.
func StartRig(t testing.TB, config RigConfig) *Rig {
	t.Helper()
	users := newUsers(t, config)
	authorization := users.authorization(t)
	rig := &Rig{Users: users}
	if config.StoreRoom > 0 {
		rig.Cluster = testnats.StartClusterConfigOnMemoryFilesystem(t, 3, authorization, config.StoreRoom)
	} else {
		rig.Cluster = testnats.StartClusterConfig(t, 3, authorization)
	}
	if users.clients != nil {
		rig.serveClients(t)
	}
	return rig
}

// Connect is a connection to member's client URL as user, with opts after the user's own options,
// closed when the test ends. It fails the test on a refusal.
func (r *Rig) Connect(t testing.TB, member int, user testnats.CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, r.Servers[member].URL(), "", append(user.Options(t), opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as %s: %v", r.Name(member), user.Public, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// OperatorSeed is the seed of the operator user of the store account that holds stream, for a test
// that speaks the client protocol as that user itself (testnats.PublishHeaderBlock).
func (r *Rig) OperatorSeed(stream string) string {
	return r.operators[r.placement.Of(stream)].Seed
}

// ConnectOperators is a connection to member as each store account's operator.
func (r *Rig) ConnectOperators(t testing.TB, member int) Operators {
	t.Helper()
	return r.connectOperators(t, r.Servers[member].URL())
}

// ConnectFanout is a connection as fan-out's storage user to member, with opts after the user's own
// options, through a proxy started with testnats.ProxyRecordSubjects, so the proxy's TakeSubjects
// hands over the subject of every publish and request the connection sent. Both end with the test.
func (r *Rig) ConnectFanout(t testing.TB, member int, opts ...natsgo.Option) (*natsgo.Conn, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, r.Servers[member].URL(), testnats.ProxyRecordSubjects())
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", append(r.Fanout.Options(t), opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as fan-out's storage user: %v", r.Name(member), err)
	}
	t.Cleanup(conn.Close)
	return conn, proxy
}

// DialStorage is fan-out's storage connection to member as a deployment dials it
// (store.DialStorage), as fan-out's storage user, through a proxy of its own started with
// testnats.ProxyRecordSubjects, once it has connected. Both end with the test.
func (r *Rig) DialStorage(t testing.TB, member int) (*natsgo.Conn, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, r.Servers[member].URL(), testnats.ProxyRecordSubjects())
	conn, err := store.DialStorage(t.Name(), []string{proxy.URL()}, r.Fanout.Seed, slog.Default())
	if err != nil {
		t.Fatalf("dial fan-out's storage connection to member %s: %v", r.Name(member), err)
	}
	t.Cleanup(conn.Close)
	testwait.Until(t, "fan-out's storage connection to connect", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status == natsgo.CONNECTED
	})
	return conn, proxy
}

// KeepPinned is KeepPinnedLogging to the default logger.
func (u Users) KeepPinned(t testing.TB, urls ...string) *store.PinnedClient {
	t.Helper()
	return u.KeepPinnedLogging(t, slog.Default(), urls...)
}

// KeepPinnedLogging is a replica's pinned connection as fan-out's storage user to urls, kept as a
// deployment keeps it (store.KeepPinnedClient, which dials each client with store.DialPinned), once
// its first client is dialled, logging each dial that failed to log. It closes when the test ends.
func (u Users) KeepPinnedLogging(t testing.TB, log *slog.Logger, urls ...string) *store.PinnedClient {
	t.Helper()
	pinned := store.KeepPinnedClient(context.Background(), t.Name(), urls, u.Fanout.Seed, log, bustest.AnsweredOnTheWallClock(t, bus.WithRequestWait(store.StorageRequestWait))...)
	t.Cleanup(pinned.Close)
	testwait.Until(t, "the replica's first pinned connection", func() (bool, bool) {
		dialled := pinned.Client() != nil
		return dialled, dialled
	})
	return pinned
}

// HoldWriters stands in for the writer hold, whose own operation runs through the auth service's
// hold row and its callout, which this rig's servers do not run: on every running member it ends
// every connection of every account the layout declares but the operators', whose held operations
// a restore under the hold is, fan-out's serving-account connections among them. A connection that
// reconnects comes back at once, which a test holding a restore takes as the hold's release,
// writing nothing between the hold and the restore's end. It returns the server's id of each
// connection it ended, by member.
func (r *Rig) HoldWriters(t testing.TB) map[int][]uint64 {
	t.Helper()
	operators := map[string]bool{}
	for _, operator := range r.operators {
		operators[operator.Public] = true
	}
	ended := map[int][]uint64{}
	for member, server := range r.Servers {
		ended[member] = server.EndConnections(t, func(_, user string) bool { return !operators[user] })
	}
	return ended
}
