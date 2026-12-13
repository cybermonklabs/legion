//go:build unix

// Package fanouttest is the rig every fan-out test starts from: fan-out's stores, made on a
// cluster through the applier production's provisioning uses (Stores); a cluster of the native
// path's two accounts that holds fan-out's storage user beside catch-up's users, a role-service
// stand-in, the daemons, the operator and the test writer (StartRig); a connection as fan-out's
// storage user through a proxy that records every subject it publishes (Rig.ConnectFanout); and,
// under the natslive tag, the three-server cluster a fence-proof test runs on (Cluster).
package fanouttest

import (
	"cmp"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
}

// declared are the stores Stores makes, in the order it makes them, with options applied:
//
//   - ENVOY_NOTIFICATIONS: internal/bus's stream, its subjects (bus.StreamCarriedSubjects), its
//     72-hour age and duplicate window, discard new and three file copies, with the native control
//     families the provisioning table's row adds (the copy fences, the context heads, the
//     retirement requests, the authority and dead-letter records and the agent-input cut) and the
//     private wake lane, and a stream identity of its own.
//   - ENVOY_MAILBOXES, as topology.MailboxFixedSettings declares it, with a stream identity.
//   - envoy_fanout and its liveness bucket, as topology.FanoutStateFixedSettings and
//     topology.FanoutLivenessFixedSettings declare them.
//   - envoy_presence, envoy_session_positions and envoy_transfers, as their owners' fixed settings
//     declare them (topology.PresenceFixedSettings, SessionPositionsFixedSettings and
//     TransfersFixedSettings).
func declared(options Options) []topology.Store {
	age := cmp.Or(options.NotificationsAge, contracts.DeliveryDuplicateWindow)
	notifications := topology.Store{
		Stream: &natsgo.StreamConfig{
			Name: bus.Stream,
			Subjects: append(bus.StreamCarriedSubjects(),
				native.CopyFencePrefix+">",
				native.ContextPrefix+">",
				native.RetirePrefix+">",
				native.AuthorityRecordPrefix+">",
				native.AuthorityPassSubject,
				native.DeadLetterPrefix+">",
				native.AgentInputCutSubject,
				nativeaccounts.PrivateWakeLane,
			),
			Retention:  natsgo.LimitsPolicy,
			MaxAge:     age,
			Duplicates: age,
			MaxBytes:   options.NotificationsMaxBytes,
			Discard:    natsgo.DiscardNew,
			Storage:    natsgo.FileStorage,
			Replicas:   3,
			Metadata:   map[string]string{bus.StreamIDMetadataKey: id.New()},
		},
		Owner:  "test fixture",
		Source: "internal/bus's stream with the native control families and the private wake lane the provisioning table's row of ENVOY_NOTIFICATIONS adds",
	}
	mailboxes := topology.MailboxFixedSettings()
	mailboxes.Stream.MaxBytes = options.MailboxesMaxBytes
	mailboxes.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	return []topology.Store{
		notifications,
		mailboxes,
		topology.FanoutStateFixedSettings(),
		topology.FanoutLivenessFixedSettings(),
		topology.PresenceFixedSettings(),
		topology.SessionPositionsFixedSettings(),
		topology.TransfersFixedSettings(),
	}
}

// Stores makes fan-out's stores (declared, with options) on the cluster conn reaches, which holds
// none of them, through internal/topology's Apply, the applier production's provisioning makes
// every store with, so no store of a fan-out test is made another way, and returns their rows once
// each holds its three copies settled. conn's user may ask anything of JetStream's API: the
// operator, the writer, or an anonymous client of a cluster with no users. Apply makes a store
// whose row declares atomic batch publishes with them allowed, envoy_fanout's and ENVOY_MAILBOXES'.
// A store the cluster held already would be updated rather than made, which is no part of a rig,
// so it fails the test.
func Stores(t testing.TB, conn *natsgo.Conn, options Options) []topology.Store {
	t.Helper()
	stores := declared(options)
	changes, err := reconcile.Apply(testnats.Context(t), conn, stores, reconcile.FixedNames)
	if err != nil {
		t.Fatalf("make fan-out's stores through the applier: %v", err)
	}
	for _, store := range stores {
		if !slices.Contains(changes, reconcile.Change{Stream: store.Name()}) {
			t.Fatalf("the applier did not make %s, which the cluster held already: its changes are %v", store.Name(), changes)
		}
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, store := range stores {
		testnats.AwaitStreamCopies(t, js, store.Name(), store.Config().Replicas)
	}
	return stores
}

// Rig is a three-server cluster in this process with the native path's two accounts
// (testnats.StartCatchupCluster) that holds, beside catch-up's users, the daemons, the operator and
// the test writer, fan-out's storage user and a role-service stand-in.
type Rig struct {
	*testnats.CatchupCluster
	// Fanout is fan-out's storage user, held to exactly the grant nativeaccounts.FanoutGrant gives
	// it, whose connections take nativeaccounts.FanoutInboxPrefix.
	Fanout testnats.CatchupUser
	// RoleService stands in for the role service, held to nativeaccounts.RoleServiceGrant.
	RoleService testnats.CatchupUser
}

// RigConfig is what a rig holds beyond its fixed users.
type RigConfig struct {
	// Durables are the names of fan-out's durables on ENVOY_NOTIFICATIONS, by their canonical
	// names, that the storage user reads through: a scan arm's one for each partition, or the
	// router's one.
	Durables []string
	// DaemonTokens and SessionIDs are testnats.CatchupClusterConfig's: a daemon user for each
	// project token, and a session user for each session id.
	DaemonTokens, SessionIDs []string
}

// StartRig starts a rig of config, whose catch-up exports take the response threshold catch-up
// deploys with (listenerwire.CatchupResponseThresholdDefaultMs), and returns once it is ready.
func StartRig(t testing.TB, config RigConfig) *Rig {
	t.Helper()
	fanoutSeed, fanoutPublic := testnats.User(t)
	roleSeed, rolePublic := testnats.User(t)
	rig := &Rig{
		Fanout:      testnats.CatchupUser{Seed: fanoutSeed, Public: fanoutPublic, InboxPrefix: nativeaccounts.FanoutInboxPrefix},
		RoleService: testnats.CatchupUser{Seed: roleSeed, Public: rolePublic},
	}
	publish, subscribe := nativeaccounts.FanoutGrant(config.Durables)
	rolePublish, roleSubscribe := nativeaccounts.RoleServiceGrant()
	rig.CatchupCluster = testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: listenerwire.CatchupResponseThresholdDefaultMs * time.Millisecond,
		DaemonTokens:      config.DaemonTokens,
		SessionIDs:        config.SessionIDs,
		StoreUsers: []testnats.StoreUser{
			{User: rig.Fanout, Publish: publish, Subscribe: subscribe},
			{User: rig.RoleService, Publish: rolePublish, Subscribe: roleSubscribe},
		},
	})
	return rig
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
