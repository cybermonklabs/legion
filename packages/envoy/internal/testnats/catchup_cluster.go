//go:build unix

package testnats

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// notificationsStream is bus.Stream, which testnats cannot import: the bus package's own tests
// import testnats.
const notificationsStream = "ENVOY_NOTIFICATIONS"

// fanoutBucket is fanoutready.Bucket, fan-out's bucket that holds its readiness entry, which
// testnats cannot import: fanoutready imports the bus, whose own tests import testnats.
const fanoutBucket = "envoy_fanout"

// catchupSendSubjects are the direct subjects of every session, which the store account exports
// to the session account for its sends.
const catchupSendSubjects = "notifications.agent.>"

// catchupSessionRequests is the session-kind request subject of every verb up to its session id,
// envoy.catchup.v1.<verb>.session. (native.SessionServiceSubject): a session user publishes under
// it for its own session id alone, and the operator under it for none. Neither grant follows the
// export list, so a test of what the exports let through runs under the same grants whatever the
// list holds.
const catchupSessionRequests = native.CatchupPrefix + "*.session."

// The two accounts of a catch-up cluster (StartCatchupCluster), as the native path lays a hub out:
// a session reaches the store account only through what that account exports, so a reply a
// session aims at a store's subject lands in the session account, where no store is.
const (
	// CatchupStoreAccount has JetStream and holds every store and every trusted user: each
	// daemon, the operator, the test writer, the callout's service user, and every user the
	// callout admits as a catch-up kind.
	CatchupStoreAccount = "STORE"
	// CatchupSessionAccount has JetStream disabled and holds every session user.
	CatchupSessionAccount = "SESSION"
)

// The reply families of the store account's users.
const (
	// catchupImportReplies is where nats-server sends the answer to a request that crossed a service
	// import: it gives the request a reply subject under the importing account's reply prefix, _R_.,
	// in the exporting account, so the answering user answers an imported request there.
	catchupImportReplies = "_R_.>"
	// envoyInboxes holds each direct store-account caller's own reply prefix,
	// _INBOX_envoy.<kind>.<identity> (native.DaemonReplyPrefix for a daemon), where the answering
	// user answers a direct request.
	envoyInboxes = "_INBOX_envoy.>"
	// jetStreamInboxes is nats.go's own inbox family, where JetStream answers a store-account
	// client that sets no inbox prefix of its own.
	jetStreamInboxes = "_INBOX.>"
)

// CatchupIdentity is the catch-up identity the cluster's answering grant names.
const CatchupIdentity = "catchup-rig"

// CatchupReplyPrefix is the reply prefix of CatchupIdentity's own requests, which listenerwire/native
// builds, under which a sending connection reads its own user ($SYS.REQ.USER.INFO).
var CatchupReplyPrefix = mustCatchupReplyPrefix()

func mustCatchupReplyPrefix() string {
	prefix, err := native.RoleChainReplyPrefix(native.RoleChainCallerCatchup, CatchupIdentity)
	if err != nil {
		panic(err)
	}
	return prefix
}

// CatchupClusterConfig is what a catch-up cluster holds beyond its fixed users.
type CatchupClusterConfig struct {
	// ResponseThreshold is the response threshold of each service export the session account
	// imports: the setting each export of listenerwire.CatchupSessionExports names
	// (listenerwire.CatchupResponseThresholdSetting, R), which a test shortens to see an answer
	// given after it dropped.
	ResponseThreshold time.Duration
	// DaemonTokens are the Legion project tokens each given a daemon user in the store account.
	DaemonTokens []string
	// DispatchIdentities are Dispatch's identities, each a machine id already in the listener's
	// spelling (bus.ListenerSpelling, which testnats cannot import), each given a Dispatch user in
	// the store account.
	DispatchIdentities []string
	// SessionIDs are the session ids each given a session user in the session account that holds
	// every context of its session, a grant wider than production's: a session with a context in
	// SessionContexts keeps no such user.
	SessionIDs []string
	// SessionContexts are the contexts each given a session user of its own in the session account,
	// with production's grant of a native session (INFRA-7057 v118): it publishes only its
	// context's requests, envoy.catchup.v1.*.session.<sid>.<ctx>, and its session's direct
	// subjects, and subscribes only to its context's live subject and reply prefix.
	SessionContexts []SessionContext
	// StoreRoom is the room, in bytes, that the three members' stores need free under /dev/shm for
	// the test's writes, which StartCatchupCluster checks before it starts a member
	// (requireMemoryRoom): 1.5 times the largest size of the test's stores, sampled each second
	// with the test alone, rounded up to 8 MiB; the margin covers growth between samples and the
	// Raft logs, which nats-server compacts only at 8 MiB a group or on a timer. A test the
	// sampling did not measure leaves it 0, which states the largest measured room
	// (largestCatchupStoreRoom). Tests that run beside it share that room.
	StoreRoom uint64
	// Callout is the cluster's auth callout, through which catch-up's two kinds connect; nil is
	// &CatchupCallout{}.
	Callout *CatchupCallout
	// TokenLife is how long the cluster's token lives from its write (TokenFile, RenewToken); 0
	// is one hour.
	TokenLife       time.Duration
	MemberProcesses bool
	// Image, when not empty, is the NATS image the cluster's three members run as containers,
	// such as HubImage, routed as one cluster on a Docker network of their own, with the same
	// accounts, users and auth callout; empty keeps three servers in this process, which link the
	// module's nats-server and its replace. An image cluster needs Docker and a build with the
	// natslive tag, and answers what the image's servers do of Connect, ConnectCatchup, URLs, URL,
	// Name, AwaitReady, AwaitAccountInterest and AwaitStreamApplied, which read its members'
	// monitoring endpoints; every other method of Cluster reads servers in this process.
	Image string
	// NativeSessions are sessions of SessionIDs, none with a context in SessionContexts, whose
	// session user the cluster also grants what a native session's connection reaches beyond
	// catch-up (NativeSession). They stand in for the session grant that the deployment renders;
	// with none, each session reaches catch-up alone.
	NativeSessions []NativeSession
}

// NativeSession is a session of a catch-up cluster whose user may also write its own presence
// key and each of its contexts' position keys, read each of those position keys by its exact-key
// direct get, send each context's ordered role reads, role receipts and lease reads, and subscribe
// to the session's agent-stream control subject. The store account exports what these reach as
// services (nativeServices), which the session account imports, each as a same-name import; its
// sends go through the import every session has. It stands in for the session grant that the
// deployment renders.
type NativeSession struct {
	SessionID string
	// Contexts are the session's contexts the grant names.
	Contexts []string
	// ClientInstanceID is the client instance whose presence key the grant names, "" for the
	// missing-instance key.
	ClientInstanceID string
}

// nativeDirectGet is the positions stream's direct get, which a native session's grant reaches
// for its own position keys.
const nativeDirectGet = "$JS.API.DIRECT.GET.KV_" + native.PositionsBucket + "."

// nativeServices are the store account's service exports a native session reaches beyond
// catch-up: the positions and presence buckets' key subjects, the positions stream's direct get
// and the role service.
func nativeServices() []string {
	return []string{
		"$KV." + native.PositionsBucket + ".>",
		"$KV." + native.PresenceBucket + ".>",
		nativeDirectGet + ">",
		native.RoleServicePrefix + ">",
	}
}

// grant is what n's user may publish and subscribe to beyond catch-up, each subject from the
// builders of listenerwire/native.
func (n NativeSession) grant(t testing.TB) (publish, subscribe []string) {
	t.Helper()
	presence, err := native.PresenceKeySubject(n.SessionID, n.ClientInstanceID)
	if err != nil {
		t.Fatalf("a catch-up cluster's native session: %v", err)
	}
	publish = append(publish, presence)
	for _, ctx := range n.Contexts {
		position, err := native.NativePositionKeySubject(n.SessionID, ctx)
		if err != nil {
			t.Fatalf("a catch-up cluster's native session: %v", err)
		}
		publish = append(publish, position, nativeDirectGet+position)
		read, err := native.RoleCatchupSubject(n.SessionID, ctx)
		if err != nil {
			t.Fatalf("a catch-up cluster's native session: %v", err)
		}
		publish = append(publish, read)
		for _, verb := range []native.RoleSessionVerb{native.RoleSessionVerbReceipt, native.RoleSessionVerbRead} {
			subject, err := native.RoleSessionSubject(verb, n.SessionID, ctx)
			if err != nil {
				t.Fatalf("a catch-up cluster's native session: %v", err)
			}
			publish = append(publish, subject)
		}
	}
	return publish, []string{contracts.AgentStreamControlSubject(n.SessionID)}
}

// SessionContext is a context ContextID of the native session SessionID.
type SessionContext struct {
	SessionID, ContextID string
}

// largestCatchupStoreRoom is the largest room the sampling of CatchupClusterConfig.StoreRoom
// measured: the thousand-cycle collection test's 112 MiB.
const largestCatchupStoreRoom = 112 << 20

// CatchupUser is one nkey user of a catch-up cluster, with the inbox prefix its grant lets it take
// replies on.
type CatchupUser struct {
	// Seed signs the user's connections: Options passes it, and a process takes it as its
	// NATS_NKEY_SEED (SeedOnly).
	Seed string
	// Public is the user's public key, which the cluster's configuration names.
	Public string
	// InboxPrefix is the inbox prefix of the user's connections, or "" for nats.go's own _INBOX.
	InboxPrefix string
}

// Options are the connect options of a connection as u: signed with u's seed, and taking u's inbox
// prefix when it has one, since its grant lets it subscribe to its replies there alone.
func (u CatchupUser) Options(t testing.TB) []natsgo.Option {
	t.Helper()
	options := seedOptions(t, u.Seed)
	if u.InboxPrefix != "" {
		options = append(options, natsgo.CustomInboxPrefix(u.InboxPrefix))
	}
	return options
}

// CatchupCluster is a three-server cluster with the two accounts of the native path
// (StartCatchupCluster), its users, its auth callout and its token: in this process, or in
// containers of CatchupClusterConfig.Image.
type CatchupCluster struct {
	*Cluster
	// images are the members of an image cluster, nil for one in this process.
	images         []catchupImage
	processMembers []CatchupMemberProcess
	// Operator may subscribe to anything and publish anything but a session's requests
	// (catchupSessionRequests), so no store-account identity forges a request that the service
	// takes as a session's: the one store-account user that may subscribe to catchupImportReplies
	// or >.
	Operator CatchupUser
	// Writer is the test's writer of stored state: it publishes into every store, ENVOY_NOTIFICATIONS
	// and ENVOY_MAILBOXES under notifications., the queue subjects and the KV subjects, and to
	// JetStream's API, and subscribes only to JetStream's answers.
	Writer CatchupUser
	// UnboundSession is a user of the session account whose grant publishes every catch-up subject
	// and subscribes to nothing: what it sends reaches the store account through the session
	// account's imports alone, so a test sees what the imports let through where a session's grant
	// would refuse the publish first.
	UnboundSession CatchupUser
	// daemons are the daemon users, by project token, each with its reply prefix as its inbox
	// prefix.
	daemons map[string]CatchupUser
	// dispatches are the Dispatch users, by identity, each with its reply prefix as its inbox prefix.
	dispatches map[string]CatchupUser
	// sessions are the session users, by session id.
	sessions map[string]CatchupUser
	contexts map[SessionContext]CatchupUser
	// ready is the public key of no_auth_user's user, which AwaitReady connects as.
	ready string
	// config is what the cluster was started with, which a reload renders again.
	config CatchupClusterConfig
	// keys are the callout's keys, callout its responder, and tokenFile, tokenLife, liveToken and
	// tokenExpiry the token it admits, which tokenMu guards.
	keys        CalloutKeys
	callout     *CatchupCallout
	tokenFile   string
	tokenLife   time.Duration
	tokenMu     sync.Mutex
	liveToken   string
	tokenExpiry time.Time
}

// StartCatchupCluster starts three in-process servers routed as one cluster (StartClusterConfig),
// each with the same two accounts, and returns once the cluster is ready (AwaitReady):
//
//   - CatchupStoreAccount, with JetStream, holds the operator, the writer, the callout's service
//     user, one daemon user for each of config.DaemonTokens, which publishes only its
//     trusted read (native.DaemonReadSubject) and subscribes only to its reply prefix
//     (native.DaemonReplyPrefix), one Dispatch user for each of config.DispatchIdentities, which
//     publishes only its removal endpoint and its followers read
//     (listenerwire.CatchupDispatchUnfollowSubject, listenerwire.CatchupDispatchFollowsSubject) and
//     subscribes only to its reply prefix (listenerwire.CatchupDispatchReplyPrefix), and the
//     no_auth_user AwaitReady connects as, which may only ask JetStream for the account's
//     information. No user of it but the operator may subscribe to catchupImportReplies or >, and
//     the operator may publish no session request (catchupSessionRequests). It exports each
//     subject of listenerwire.CatchupSessionExports as a service whose response threshold is
//     config.ResponseThreshold, the sessions' direct subjects (catchupSendSubjects) as a service,
//     and each subject of listenerwire.CatchupSessionStreamExports, the live subjects, as a stream.
//   - CatchupSessionAccount, with JetStream disabled, holds one session user for each of
//     config.SessionContexts, which publishes only its own context's requests
//     (envoy.catchup.v1.*.session.<sid>.<ctx>) and its own direct subjects
//     (notifications.agent.*.<sid>), and subscribes only to its own live subject
//     (native.SessionLiveSubject) and its own reply prefix (native.SessionReplyPrefix, then .>);
//     one session user for each of config.SessionIDs with no context listed there, which
//     publishes every context's requests of its session (envoy.catchup.v1.*.session.<sid>.>) and
//     its own direct subjects, and subscribes to every context's live subject and reply prefix of
//     its session (native.SessionLivePrefix and native.SessionInboxPrefix, then <sid>.>); and the
//     UnboundSession user. It imports each service export as a same-name wildcard service import,
//     its local subject (to) the export's own, and each stream export as a same-name stream
//     import. The session user of a session of config.NativeSessions also takes NativeSession's
//     grant, through the services nativeServices names.
//
// Each static user authenticates with an nkey of its own, and every one of them is in the auth
// callout's auth_users, so the member never asks the callout about it. The callout
// (config.Callout) admits catch-up's two kinds, natscred.CatchupStoreUser and
// natscred.CatchupAnswerUser, each with the cluster's token as its password (TokenFile), into
// CatchupStoreAccount with CatchupStorageGrant or CatchupAnswererGrant, and refuses every other
// user. A test opens a connection as a static user with Connect or the user's Options, and as a
// kind with ConnectCatchup.
//
// Each member's directory, and with it its JetStream store, is under /dev/shm, with the filesystem
// check of StartClusterOnMemoryFilesystem and the room check of config.StoreRoom: a member's
// shutdown waits for each replicated consumer to write its last Raft snapshot, which on a loaded
// node's disk can outlast the stop's bound (Server.stop), and on a memory filesystem waits on no
// disk. At the test's end it fails the test for each running member whose JetStream is shut down
// (reportOutOfRoom). An image cluster (config.Image) keeps its stores in its containers, and runs
// neither check.
func StartCatchupCluster(t testing.TB, config CatchupClusterConfig) *CatchupCluster {
	t.Helper()
	if config.ResponseThreshold <= 0 {
		t.Fatalf("a catch-up cluster's response threshold is a duration above 0, not %v", config.ResponseThreshold)
	}
	if config.MemberProcesses && config.Image != "" {
		t.Fatal("a catch-up cluster cannot use member processes and an image together")
	}
	if config.StoreRoom == 0 {
		config.StoreRoom = largestCatchupStoreRoom
	}
	_, ready := User(t)
	c := &CatchupCluster{
		Operator:       newCatchupUser(t, ""),
		Writer:         newCatchupUser(t, ""),
		UnboundSession: newCatchupUser(t, ""),
		daemons:        map[string]CatchupUser{},
		dispatches:     map[string]CatchupUser{},
		sessions:       map[string]CatchupUser{},
		contexts:       map[SessionContext]CatchupUser{},
		ready:          ready,
		config:         config,
		keys:           NewCalloutKeys(t),
		callout:        config.Callout,
		tokenFile:      filepath.Join(t.TempDir(), "catchup-token"),
		tokenLife:      config.TokenLife,
	}
	if c.callout == nil {
		c.callout = &CatchupCallout{}
	}
	if c.tokenLife == 0 {
		c.tokenLife = time.Hour
	}
	c.RenewToken(t)
	for _, token := range config.DaemonTokens {
		prefix, err := native.DaemonReplyPrefix(token)
		if err != nil {
			t.Fatalf("a catch-up cluster's daemon: %v", err)
		}
		if _, ok := c.daemons[token]; ok {
			t.Fatalf("a catch-up cluster's daemon tokens name %q twice", token)
		}
		c.daemons[token] = newCatchupUser(t, prefix)
	}
	for _, identity := range config.DispatchIdentities {
		prefix, err := listenerwire.CatchupDispatchReplyPrefix(identity)
		if err != nil {
			t.Fatalf("a catch-up cluster's Dispatch user: %v", err)
		}
		if _, ok := c.dispatches[identity]; ok {
			t.Fatalf("a catch-up cluster's Dispatch identities name %q twice", identity)
		}
		c.dispatches[identity] = newCatchupUser(t, prefix)
	}
	for _, pair := range config.SessionContexts {
		prefix, err := native.SessionReplyPrefix(pair.SessionID, pair.ContextID)
		if err != nil {
			t.Fatalf("a catch-up cluster's session context: %v", err)
		}
		if _, ok := c.contexts[pair]; ok {
			t.Fatalf("a catch-up cluster's session contexts name session %q's context %s twice", pair.SessionID, pair.ContextID)
		}
		c.contexts[pair] = newCatchupUser(t, prefix)
	}
	for i, sid := range config.SessionIDs {
		if !native.ValidNativeSessionID(sid) {
			t.Fatalf("a catch-up cluster's session: %q is not a session id of the native path", sid)
		}
		if slices.Contains(config.SessionIDs[:i], sid) {
			t.Fatalf("a catch-up cluster's session ids name %q twice", sid)
		}
		if !c.listed(sid) {
			c.sessions[sid] = newCatchupUser(t, "")
		}
	}
	if config.Image != "" {
		if startCatchupImages == nil {
			t.Fatalf("a catch-up cluster of the image %s needs a build with the natslive tag", config.Image)
		}
		c.images = startCatchupImages(t, config.Image, c.authorization(t, config))
		c.AwaitReady(t)
		c.callout.serve(t, c)
		return c
	}
	requireMemoryFilesystem(t, memoryRoot)
	requireMemoryRoom(t, memoryRoot, config.StoreRoom)
	if config.MemberProcesses {
		c.Cluster = &Cluster{}
		c.startMemberProcesses(t, c.authorization(t, config))
		c.AwaitReady(t)
	} else {
		c.Cluster = noFileStoreLimit.startCluster(t, memoryRoot, 3, c.authorization(t, config))
		c.Cluster.awaitInitial(t)
	}
	t.Cleanup(func() { c.reportOutOfRoom(t) })
	c.callout.serve(t, c)
	return c
}

// reportOutOfRoom fails t for each running member whose JetStream is shut down, naming /dev/shm
// and its free bytes. nats-server shuts a member's JetStream down when its store cannot write for
// want of room (handleOutOfSpace), and the test's own waits then see only refusals until their
// bounds, so without this the failure would not name its cause. It runs before the members stop,
// since the cluster registered their stops before it.
func (c *CatchupCluster) reportOutOfRoom(t testing.TB) {
	t.Helper()
	for _, member := range c.processMembers {
		var varz struct {
			JetStream *struct {
				Stats *struct{} `json:"stats"`
			} `json:"jetstream"`
		}
		if err := monitorRead(t, member.MonitorURL, "/varz", nil, &varz); err != nil {
			t.Errorf("read member %s before shutdown: %v", member.Name, err)
		} else if varz.JetStream == nil || varz.JetStream.Stats == nil {
			free, err := memoryFree(memoryRoot)
			t.Errorf("member %s has shut JetStream down; %s has %d bytes free: %v", member.Name, memoryRoot, free, err)
		}
	}
	for _, s := range c.Servers {
		if srv := s.natsServer(); srv != nil && !srv.JetStreamEnabled() {
			free, err := memoryFree(memoryRoot)
			t.Errorf("testnats: the catch-up cluster's member %s (store %s) runs with its JetStream shut down, as nats-server does when its store runs out of room; %s has %d bytes free (%v)", s.name, s.store, memoryRoot, free, err)
		}
	}
}

// CatchupAnswererGrant is the grant the catch-up cluster's callout gives an answering user
// (natscred.CatchupAnswerUser): it publishes answers, on catchupImportReplies and envoyInboxes,
// the frames of a sending connection on the session live subjects, the request for its own user on
// $SYS.REQ.USER.INFO and the ping of catch-up's replicas on $SRV.PING.envoy-catchup, and
// subscribes only to the catch-up endpoints, the NATS Services discovery subjects ($SRV.>) and its
// identity's own replies (CatchupReplyPrefix), where those requests' answers come.
func CatchupAnswererGrant() Grant {
	return Grant{
		Publish:   GrantRules{Allow: []string{catchupImportReplies, envoyInboxes, native.SessionLivePrefix + ">", "$SYS.REQ.USER.INFO", catchupPing}},
		Subscribe: GrantRules{Allow: []string{native.CatchupPrefix + ">", "$SRV.>", CatchupReplyPrefix + ".>"}},
	}
}

// catchupPing is the NATS Services ping of the catch-up service, envoy-catchup, through which a
// replica counts the replicas that share the rate slots.
const catchupPing = "$SRV.PING.envoy-catchup"

// CatchupStorageGrant is the grant the catch-up cluster's callout gives a storage user
// (natscred.CatchupStoreUser): it publishes the queue subjects of
// topology.CatchupRequestsStream with the acknowledgements of its durable, the
// context and dead-letter records, the dead-letter notice on the notice lane, catch-up's
// witness and confirmation record in ENVOY_CONTROL, the JetStream API calls catch-up makes on its
// stores and the KV subjects it writes, and only the direct get of envoy_fanout's readiness key,
// and subscribes to JetStream's answers and under
// notifications.: a stored read's event-driven wait subscribes the one subject it reads, never a
// wildcard, so a publish there tells it to read the store again.
func CatchupStorageGrant() Grant {
	return Grant{
		Publish: GrantRules{Allow: []string{
			topology.CatchupRequestsSubjects,
			// The acknowledgements of the queue's durable and of catchup-retirements, each in the
			// two forms nats-server's consumer takes them on (server/consumer.go in v2.15.4):
			// $JS.ACK.<stream>.<consumer> and five fields, and the form its ack format v2 feature
			// flag turns on (FeatureFlagJsAckFormatV2), which puts the domain and the account's
			// hash first and takes five fields or more. Neither form matches an acknowledgement of
			// another stream's consumer, whatever that stream is named.
			"$JS.ACK." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".*.*.*.*.*",
			"$JS.ACK.*.*." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".*.*.*.*.>",
			"$JS.ACK." + notificationsStream + "." + topology.CatchupRetirementsDurable + ".*.*.*.*.*",
			"$JS.ACK.*.*." + notificationsStream + "." + topology.CatchupRetirementsDurable + ".*.*.*.*.>",
			native.ContextPrefix + ">",
			native.DeadLetterPrefix + ">",
			// The dead-letter notice goes to the sender's notice lane,
			// notifications.envoy.notice.<project>.<sender sid>.
			native.NoticePrefix + ">",
			native.CatchupWitnessSubject,
			native.CatchupVisibilitySubject,
			// The JetStream API calls of internal/bus that catch-up makes, stream by stream: a
			// stream's state (StreamStatus, and a stored publish's read of the stream it expects)
			// is STREAM.INFO, and a message read (LastBySubject, NextBySubject, MessageAt) is
			// STREAM.MSG.GET.
			"$JS.API.STREAM.INFO." + notificationsStream,
			"$JS.API.STREAM.MSG.GET." + notificationsStream,
			// The consumption of catchup-retirements binds the durable (CONSUMER.INFO) and pulls
			// from it (CONSUMER.MSG.NEXT).
			"$JS.API.CONSUMER.INFO." + notificationsStream + "." + topology.CatchupRetirementsDurable,
			"$JS.API.CONSUMER.MSG.NEXT." + notificationsStream + "." + topology.CatchupRetirementsDurable,
			"$JS.API.STREAM.INFO." + native.MailboxStream,
			"$JS.API.STREAM.MSG.GET." + native.MailboxStream,
			// ENVOY_CONTROL is read at its leader alone, for the walk of the copies and the
			// witness's and the confirmation record's reads: no direct get of it, which any replica
			// of the stream answers.
			"$JS.API.STREAM.INFO." + native.ControlStream,
			"$JS.API.STREAM.MSG.GET." + native.ControlStream,
			// A capture's reader (bus.Client.OpenReader) is an ephemeral consumer of a name of its
			// own: created with its one filter in the subject, or with more filters without it,
			// read, pulled from and deleted.
			"$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".*",
			"$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".*.>",
			"$JS.API.CONSUMER.INFO." + native.MailboxStream + ".*",
			"$JS.API.CONSUMER.MSG.NEXT." + native.MailboxStream + ".*",
			"$JS.API.CONSUMER.DELETE." + native.MailboxStream + ".*",
			"$JS.API.STREAM.INFO.KV_" + native.ContextRecordsBucket,
			"$JS.API.STREAM.MSG.GET.KV_" + native.ContextRecordsBucket,
			"$JS.API.STREAM.INFO." + topology.CatchupRequestsStream,
			// The endpoint reads a context's queue subject that refused its store as held, to find a
			// request the stream's leader lists but cannot read.
			"$JS.API.STREAM.MSG.GET." + topology.CatchupRequestsStream,
			"$JS.API.CONSUMER.INFO." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable,
			"$JS.API.CONSUMER.MSG.NEXT." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable,
			"$JS.API.STREAM.INFO.KV_" + native.TransfersBucket,
			"$JS.API.STREAM.MSG.GET.KV_" + native.TransfersBucket,
			"$JS.API.STREAM.INFO.KV_" + native.PositionsBucket,
			"$JS.API.STREAM.MSG.GET.KV_" + native.PositionsBucket,
			"$JS.API.STREAM.INFO.KV_" + topology.SenderBudgetBucket,
			"$JS.API.STREAM.MSG.GET.KV_" + topology.SenderBudgetBucket,
			// A stored publish that no stream answered asks which stream holds its subject.
			"$JS.API.STREAM.NAMES",
			"$KV." + native.PositionsBucket + "." + native.PredecessorProgressKeyToken + ".*",
			"$KV." + topology.SenderBudgetBucket + ".*",
			// A stream message get would also expose fan-out's secret wake-key.
			"$JS.API.DIRECT.GET.KV_" + fanoutBucket + ".$KV." + fanoutBucket + ".readiness",
			"$KV." + native.ContextRecordsBucket + ".>",
		}},
		Subscribe: GrantRules{Allow: []string{jetStreamInboxes, "notifications.>"}},
	}
}

// CatchupFanoutStore is a fixture of fan-out's bucket: one version per key, no age limit and direct
// gets enabled, as nats.go creates a bucket's stream.
func CatchupFanoutStore() topology.Store {
	return topology.Store{
		Stream: &natsgo.StreamConfig{
			Name:              "KV_" + fanoutBucket,
			Subjects:          []string{"$KV." + fanoutBucket + ".>"},
			Retention:         natsgo.LimitsPolicy,
			MaxMsgsPerSubject: 1,
			MaxMsgs:           -1,
			MaxBytes:          -1,
			MaxMsgSize:        -1,
			Discard:           natsgo.DiscardNew,
			AllowRollup:       true,
			AllowDirect:       true,
			DenyDelete:        true,
			Duplicates:        2 * time.Minute,
			Storage:           natsgo.FileStorage,
			Replicas:          3,
		},
		Owner:  "test fixture",
		Source: "fan-out's envoy_fanout: one version for each key and no age limit, as nats.go makes a bucket's stream",
	}
}

// newCatchupUser is a fresh nkey user whose connections take inboxPrefix.
func newCatchupUser(t testing.TB, inboxPrefix string) CatchupUser {
	t.Helper()
	seed, public := User(t)
	return CatchupUser{Seed: seed, Public: public, InboxPrefix: inboxPrefix}
}

// Daemon is the daemon user of project token, whose connections take its reply prefix.
func (c *CatchupCluster) Daemon(t testing.TB, token string) CatchupUser {
	t.Helper()
	daemon, ok := c.daemons[token]
	if !ok {
		t.Fatalf("the catch-up cluster has no daemon user for project token %q", token)
	}
	return daemon
}

// Dispatch is the Dispatch user of identity, a machine id in the listener's spelling, whose
// connections take its reply prefix.
func (c *CatchupCluster) Dispatch(t testing.TB, identity string) CatchupUser {
	t.Helper()
	dispatch, ok := c.dispatches[identity]
	if !ok {
		t.Fatalf("the catch-up cluster has no Dispatch user for identity %q", identity)
	}
	return dispatch
}

// Session is the session user of sid for its context ctx, whose connection takes the context's
// reply prefix (native.SessionReplyPrefix), as a native client sets it: the context's own user
// where config.SessionContexts lists it, else the session's one user of config.SessionIDs. It fails
// the test on a context that config.SessionContexts does not list of a session it lists another
// context of.
func (c *CatchupCluster) Session(t testing.TB, sid, ctx string) CatchupUser {
	t.Helper()
	if user, ok := c.contexts[SessionContext{SessionID: sid, ContextID: ctx}]; ok {
		return user
	}
	if c.listed(sid) {
		t.Fatalf("the catch-up cluster lists no context %s of session %q, whose session users are its listed contexts'", ctx, sid)
	}
	session, ok := c.sessions[sid]
	if !ok {
		t.Fatalf("the catch-up cluster has no session user for session %q", sid)
	}
	prefix, err := native.SessionReplyPrefix(sid, ctx)
	if err != nil {
		t.Fatalf("the reply prefix of session %q's context: %v", sid, err)
	}
	session.InboxPrefix = prefix
	return session
}

func (c *CatchupCluster) listed(sid string) bool {
	return slices.ContainsFunc(c.config.SessionContexts, func(pair SessionContext) bool { return pair.SessionID == sid })
}

// Connect is a connection to member's client URL as user, with opts after the user's own options,
// closed when the test ends. It waits for the member's answer as AwaitConnectSeed does, and fails
// the test on a refusal.
func (c *CatchupCluster) Connect(t testing.TB, member int, user CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	uri := c.URLs()[member]
	conn, err := AwaitConnectSeed(t, uri, "", append(user.Options(t), opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as %s: %v", c.Name(member), user.Public, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// authorization is the accounts block, the auth callout and the no_auth_user every member of c
// takes (StartCatchupCluster), with extra, the public keys of further users of the store account
// that may do nothing and are no auth user of the callout's.
func (c *CatchupCluster) authorization(t testing.TB, config CatchupClusterConfig, extra ...string) string {
	t.Helper()
	var exports, imports []string
	for _, export := range listenerwire.CatchupSessionExports {
		if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
			t.Fatalf("the session export %s takes its response threshold from %s, which a catch-up cluster is not given", export.Subject, export.ResponseThresholdSetting)
		}
		exports = append(exports, fmt.Sprintf("{ service: %q, response_threshold: %q }", export.Subject, config.ResponseThreshold.String()))
		imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, export.Subject, export.Subject))
	}
	for _, subject := range listenerwire.CatchupSessionStreamExports {
		exports = append(exports, fmt.Sprintf("{ stream: %q }", subject))
		imports = append(imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", CatchupStoreAccount, subject))
	}
	// Sends: a session stores on its own direct subjects through this service import, and the
	// stream's answer comes back across it, as the parent design's two-account layout has it.
	exports = append(exports, fmt.Sprintf("{ service: %q }", catchupSendSubjects))
	imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, catchupSendSubjects, catchupSendSubjects))

	static := []string{c.keys.ServicePublic, c.Operator.Public, c.Writer.Public, c.ready, c.UnboundSession.Public}
	store := []string{
		userEntry(c.keys.ServicePublic, []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"}),
		fmt.Sprintf("{ nkey: %q, permissions: { publish: { deny: [%q] } } }", c.Operator.Public, catchupSessionRequests+">"),
		userEntry(c.Writer.Public,
			[]string{"notifications.>", topology.CatchupRequestsSubjects, "$KV.>", "$JS.API.>"},
			[]string{jetStreamInboxes}),
		userEntry(c.ready, []string{"$JS.API.INFO"}, []string{jetStreamInboxes}),
	}
	for _, public := range extra {
		store = append(store, fmt.Sprintf("{ nkey: %q, permissions: { publish: { deny: [%q] }, subscribe: { deny: [%q] } } }", public, ">", ">"))
	}
	for _, token := range config.DaemonTokens {
		read, err := native.DaemonReadSubject(token)
		if err != nil {
			t.Fatalf("a catch-up cluster's daemon: %v", err)
		}
		daemon := c.daemons[token]
		store = append(store, userEntry(daemon.Public, []string{read}, []string{daemon.InboxPrefix + ".>"}))
		static = append(static, daemon.Public)
	}
	for _, identity := range config.DispatchIdentities {
		var endpoints []string
		for _, build := range []func(string) (string, error){listenerwire.CatchupDispatchUnfollowSubject, listenerwire.CatchupDispatchFollowsSubject} {
			endpoint, err := build(identity)
			if err != nil {
				t.Fatalf("a catch-up cluster's Dispatch user: %v", err)
			}
			endpoints = append(endpoints, endpoint)
		}
		dispatch := c.dispatches[identity]
		store = append(store, userEntry(dispatch.Public, endpoints, []string{dispatch.InboxPrefix + ".>"}))
		static = append(static, dispatch.Public)
	}
	natives := map[string]NativeSession{}
	for _, n := range config.NativeSessions {
		if _, ok := c.sessions[n.SessionID]; !ok {
			t.Fatalf("the catch-up cluster's native session %q has no session user: it is none of its session ids, or SessionContexts lists a context of it", n.SessionID)
		}
		if _, ok := natives[n.SessionID]; ok {
			t.Fatalf("a catch-up cluster's native sessions name %q twice", n.SessionID)
		}
		natives[n.SessionID] = n
	}
	if len(natives) > 0 {
		for _, service := range nativeServices() {
			exports = append(exports, fmt.Sprintf("{ service: %q }", service))
			imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, service, service))
		}
	}
	sessions := []string{fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { deny: [%q] } } }", c.UnboundSession.Public, native.CatchupPrefix+">", ">")}
	for _, sid := range config.SessionIDs {
		session, ok := c.sessions[sid]
		if !ok {
			continue
		}
		publish := []string{catchupSessionRequests + sid + ".>", contracts.AgentSubject("*", sid)}
		subscribe := []string{native.SessionLivePrefix + sid + ".>", native.SessionInboxPrefix + sid + ".>"}
		if n, ok := natives[sid]; ok {
			more, also := n.grant(t)
			publish, subscribe = append(publish, more...), append(subscribe, also...)
		}
		sessions = append(sessions, userEntry(session.Public, publish, subscribe))
		static = append(static, session.Public)
	}
	for _, pair := range config.SessionContexts {
		live, err := native.SessionLiveSubject(pair.SessionID, pair.ContextID)
		if err != nil {
			t.Fatalf("a catch-up cluster's session context: %v", err)
		}
		user := c.contexts[pair]
		sessions = append(sessions, userEntry(user.Public,
			[]string{catchupSessionRequests + pair.SessionID + "." + pair.ContextID, contracts.AgentSubject("*", pair.SessionID)},
			[]string{live, user.InboxPrefix + ".>"}))
		static = append(static, user.Public)
	}
	authUsers := make([]string, len(static))
	for i, public := range static {
		authUsers[i] = fmt.Sprintf("%q", public)
	}
	return fmt.Sprintf(`accounts {
  %q {
    jetstream: enabled
    users = [
      %s
    ]
    exports: [
      %s
    ]
  }
  %q {
    jetstream: disabled
    users = [
      %s
    ]
    imports: [
      %s
    ]
  }
}
authorization {
  timeout: %d
  auth_callout {
    issuer: %q
    account: %q
    auth_users: [ %s ]
    xkey: %q
  }
}
no_auth_user: %q
`, CatchupStoreAccount, strings.Join(store, "\n      "), strings.Join(exports, "\n      "),
		CatchupSessionAccount, strings.Join(sessions, "\n      "), strings.Join(imports, "\n      "),
		CalloutAuthTimeout, c.keys.IssuerPublic, CatchupStoreAccount, strings.Join(authUsers, ", "), c.keys.XKeyPublic, c.ready)
}
