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
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/id"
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
	// Partitions is the partition count whose reader durables of envoy_presence and
	// envoy_session_positions Stores makes (ProvisionReaders); 0 makes none.
	Partitions uint32
}

// privateWakeLane is the private wake lane of every project,
// private.<project>.notifications.legion.<token>.wake (listenerwire.ProjectWakeSubject), which the
// provisioning table's row of ENVOY_NOTIFICATIONS captures and fan-out publishes a private
// project's wake on.
var privateWakeLane = "private.*." + contracts.LegionWakeSubject("*")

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
//     TransfersFixedSettings), envoy_presence and envoy_session_positions each with a stream
//     identity, under which an owner reads it.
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
				privateWakeLane,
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
	presence := topology.PresenceFixedSettings()
	presenceStream := presence.Config()
	presenceStream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	presence.Stream, presence.Bucket = &presenceStream, nil
	positions := topology.SessionPositionsFixedSettings()
	positions.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	return []topology.Store{
		notifications,
		mailboxes,
		topology.FanoutStateFixedSettings(),
		topology.FanoutLivenessFixedSettings(),
		presence,
		positions,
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
	ProvisionReaders(t, conn, options.Partitions)
	return stores
}

// Rig is a three-server cluster in this process with the native path's two accounts
// (testnats.StartCatchupCluster) that holds, beside catch-up's users, the daemons, the operator and
// the test writer, fan-out's storage user and a role-service stand-in.
type Rig struct {
	*testnats.CatchupCluster
	// Fanout is fan-out's storage user, held to exactly the grant fanoutGrant gives it, whose
	// connections take fanoutInboxPrefix.
	Fanout testnats.CatchupUser
	// RoleService stands in for the role service: it publishes role mailbox copies and sender
	// notices, the role service's writes fan-out reads or must leave alone, and asks JetStream's
	// API, and takes its answers on nats.go's own inbox.
	RoleService testnats.CatchupUser
}

// RigConfig is what a rig holds beyond its fixed users.
type RigConfig struct {
	// Durables are the names of fan-out's durables on ENVOY_NOTIFICATIONS, by their canonical
	// names, that the storage user reads through: a scan arm's one for each partition, or the
	// router's one.
	Durables []string
	// Partitions is the partition count whose reader durables of envoy_presence and
	// envoy_session_positions the storage user reads through (ReaderGrant).
	Partitions uint32
	// DaemonTokens and SessionIDs are testnats.CatchupClusterConfig's: a daemon user for each
	// project token, and a session user for each session id.
	DaemonTokens, SessionIDs []string
}

// fanoutInboxPrefix is the inbox prefix of fan-out's storage connections (router.InboxPrefix):
// every answer to one, JetStream's and a route request's, comes under it, the one reply family its
// grant lets it take.
const fanoutInboxPrefix = router.InboxPrefix

// fanoutRoutes are the router arm's route requests (router.RouteFamily), which a router publishes
// and a partition owner subscribes to, as the storage user.
const fanoutRoutes = router.RouteFamily

// jetStreamAPI is the prefix of every subject of JetStream's API.
const jetStreamAPI = "$JS.API."

// StartRig starts a rig of config, whose catch-up exports take the response threshold catch-up
// deploys with (listenerwire.CatchupResponseThresholdDefaultMs), and returns once it is ready.
func StartRig(t testing.TB, config RigConfig) *Rig {
	t.Helper()
	fanoutSeed, fanoutPublic := testnats.User(t)
	roleSeed, rolePublic := testnats.User(t)
	rig := &Rig{
		Fanout:      testnats.CatchupUser{Seed: fanoutSeed, Public: fanoutPublic, InboxPrefix: fanoutInboxPrefix},
		RoleService: testnats.CatchupUser{Seed: roleSeed, Public: rolePublic},
	}
	publish, subscribe := fanoutGrant(config.Durables, config.Partitions)
	rig.CatchupCluster = testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: listenerwire.CatchupResponseThresholdDefaultMs * time.Millisecond,
		DaemonTokens:      config.DaemonTokens,
		SessionIDs:        config.SessionIDs,
		StoreUsers: []testnats.StoreUser{
			{User: rig.Fanout, Publish: publish, Subscribe: subscribe},
			{
				User:      rig.RoleService,
				Publish:   []string{native.RoleMailboxPrefix + ">", bus.KeptTopicPrefix + "session.>", jetStreamAPI + ">"},
				Subscribe: []string{"_INBOX.>"},
			},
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

// fanoutGrant is fan-out's storage user's grant, the permissions a deployment gives fan-out's
// store-account identity, each the least its writes and reads need, with the durables of
// ENVOY_NOTIFICATIONS it reads through by their canonical names and the reader durables of
// partitions partitions. It publishes:
//
//   - session copies and markers, and mailbox fences, into ENVOY_MAILBOXES, and copy fences,
//     retirement requests, authority changes and pass records into ENVOY_NOTIFICATIONS;
//   - the stored-message reads of envoy_context_records' stream at its leader, by which the
//     head-record adapter reads a context's authority parts and topic texts, the stream's
//     information, and the conditional writes of its head keys, which fan-out makes for a
//     registration's confirmation alone;
//   - its readiness report on the shared wake lane (bus.LegionWakeTopic), and a project's wake on
//     its public lane, notifications.legion.<token>.wake, and its private one, privateWakeLane;
//   - deletes of single messages of both streams, by sequence, for the fence versions it replaces,
//     and their information and the stored-message reads a stream's leader answers;
//   - the information and next-message requests of each of its durables, and their
//     acknowledgements, in both of nats-server's acknowledgement subject forms;
//   - the information of envoy_presence's and envoy_session_positions' streams, and the
//     information, next-message requests and resets of each reader durable (ReaderGrant), and no
//     consumer create on either bucket;
//   - envoy_fanout's writes (compare-and-set puts and atomic batches), direct gets, information and
//     the stored-message reads its leader answers, the liveness bucket's writes, direct gets and
//     information, and the direct gets and information of envoy_private_projects;
//   - the router arm's route requests and their answers, under fanoutInboxPrefix.
//
// It subscribes to its own inbox prefix and to the route requests.
func fanoutGrant(durables []string, partitions uint32) (publish, subscribe []string) {
	notifications, mailboxes := bus.Stream, native.MailboxStream
	state := "KV_" + topology.FanoutStateBucket
	liveness := "KV_" + topology.FanoutLivenessBucket
	privateProjects := "KV_" + bus.PrivateProjectsBucket
	publish = []string{
		native.SessionMailboxPrefix + ">",
		native.MailboxFencePrefix + ">",
		native.CopyFencePrefix + ">",
		native.RetirePrefix + ">",
		native.AuthorityRecordPrefix + ">",
		native.AuthorityPassSubject,
		bus.LegionWakeTopic,
		contracts.LegionWakeSubject("*"),
		privateWakeLane,
		jetStreamAPI + "STREAM.MSG.DELETE." + mailboxes,
		jetStreamAPI + "STREAM.MSG.DELETE." + notifications,
		jetStreamAPI + "STREAM.INFO." + notifications,
		jetStreamAPI + "STREAM.INFO." + mailboxes,
		jetStreamAPI + "STREAM.MSG.GET." + notifications,
		jetStreamAPI + "STREAM.MSG.GET." + mailboxes,
		jetStreamAPI + "STREAM.MSG.GET.KV_" + native.ContextRecordsBucket,
		jetStreamAPI + "STREAM.INFO.KV_" + native.ContextRecordsBucket,
		"$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".>",
	}
	for _, durable := range durables {
		publish = append(publish,
			jetStreamAPI+"CONSUMER.INFO."+notifications+"."+durable,
			jetStreamAPI+"CONSUMER.MSG.NEXT."+notifications+"."+durable,
			// nats-server's acknowledgement subject, $JS.ACK.<stream>.<consumer>.…, and the form its
			// ack format v2 feature flag turns on, which puts the domain and the account's hash first.
			"$JS.ACK."+notifications+"."+durable+".>",
			"$JS.ACK.*.*."+notifications+"."+durable+".>",
		)
	}
	publish = append(publish, ReaderGrant(partitions)...)
	publish = append(publish,
		"$KV."+topology.FanoutStateBucket+".>",
		jetStreamAPI+"DIRECT.GET."+state,
		jetStreamAPI+"DIRECT.GET."+state+".>",
		jetStreamAPI+"STREAM.INFO."+state,
		jetStreamAPI+"STREAM.MSG.GET."+state,
		"$KV."+topology.FanoutLivenessBucket+".>",
		jetStreamAPI+"DIRECT.GET."+liveness,
		jetStreamAPI+"DIRECT.GET."+liveness+".>",
		jetStreamAPI+"STREAM.INFO."+liveness,
		jetStreamAPI+"DIRECT.GET."+privateProjects,
		jetStreamAPI+"DIRECT.GET."+privateProjects+".>",
		jetStreamAPI+"STREAM.INFO."+privateProjects,
		fanoutRoutes,
		fanoutInboxPrefix+".>",
	)
	return publish, []string{fanoutInboxPrefix + ".>", fanoutRoutes}
}
