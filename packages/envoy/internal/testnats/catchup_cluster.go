//go:build unix

package testnats

import (
	"fmt"
	"strings"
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
	// CatchupStoreAccount has JetStream and holds every store and every trusted user: the catch-up
	// service's answering and storage users, each daemon, the operator and the test writer.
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
	// SessionIDs are the session ids each given a session user in the session account.
	SessionIDs []string
	// StoreUsers are further users of the store account, each held to exactly its grant: the users
	// of another service a test runs beside catch-up on the same accounts, fan-out's among them.
	// None by default.
	StoreUsers []StoreUser
	// StoreRoom is the room, in bytes, that the three members' stores need free under /dev/shm for
	// the test's writes, which StartCatchupCluster checks before it starts a member
	// (requireMemoryRoom), or 0 for none. Tests that run beside it share that room.
	StoreRoom uint64
}

// StoreUser is a user of a catch-up cluster's store account beyond its fixed users
// (CatchupClusterConfig.StoreUsers).
type StoreUser struct {
	// User is the user's nkey and the inbox prefix of its connections.
	User CatchupUser
	// Publish and Subscribe are the only subjects the user may publish and subscribe to.
	Publish, Subscribe []string
}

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

// CatchupCluster is a three-server cluster in this process with the two accounts of the native path
// (StartCatchupCluster), and its users.
type CatchupCluster struct {
	*Cluster
	// Answerer is the catch-up service's answering user, held to CatchupAnswererGrant.
	Answerer CatchupUser
	// Storage is the catch-up service's storage user, which reads and writes the stores, held to
	// CatchupStorageGrant.
	Storage CatchupUser
	// Operator may subscribe to anything and publish anything but a session's requests
	// (catchupSessionRequests), so no store-account identity forges a request that the service
	// takes as a session's.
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
}

// StartCatchupCluster starts three in-process servers routed as one cluster (StartClusterConfig),
// each with the same two accounts, and returns once the cluster is ready (AwaitReady):
//
//   - CatchupStoreAccount, with JetStream, holds the users of CatchupCluster's fields but
//     UnboundSession, each of config.StoreUsers, held to its grant, one daemon user for each of
//     config.DaemonTokens, which publishes only its trusted read (native.DaemonReadSubject) and
//     subscribes only to its reply prefix (native.DaemonReplyPrefix), one Dispatch user for each of
//     config.DispatchIdentities, which publishes only its removal endpoint
//     (listenerwire.CatchupDispatchUnfollowSubject) and subscribes only to its reply prefix
//     (listenerwire.CatchupDispatchReplyPrefix), and the no_auth_user AwaitReady connects as, which
//     may only ask JetStream for the account's information. No user of it but the operator, and a
//     store user whose grant names them, may subscribe to catchupImportReplies or >, and the
//     operator may publish no session request (catchupSessionRequests). It exports each subject of
//     listenerwire.CatchupSessionExports as a service whose response threshold is
//     config.ResponseThreshold, the sessions' direct subjects (catchupSendSubjects) as a service,
//     and the live subjects (native.SessionLivePrefix) as a stream.
//   - CatchupSessionAccount, with JetStream disabled, holds one session user for each of
//     config.SessionIDs, which publishes only its own requests (envoy.catchup.v1.*.session.<sid>.>)
//     and its own direct subjects (notifications.agent.*.<sid>), and subscribes only to its own
//     live subjects and its own reply prefixes (native.SessionLivePrefix and
//     native.SessionInboxPrefix, then <sid>.>), and the UnboundSession user. It imports each
//     service export as a same-name wildcard service import, its local subject (to) the export's
//     own, and the live subjects as a stream.
//
// Each user authenticates with an nkey of its own. A test opens a connection as any of them with
// Connect, or with the user's Options.
//
// Each member's directory, and with it its JetStream store, is under /dev/shm, with the filesystem
// check of StartClusterOnMemoryFilesystem and the room check of config.StoreRoom: a member's
// shutdown waits for each replicated consumer to write its last Raft snapshot, which on a loaded
// node's disk can outlast the stop's bound (Server.stop), and on a memory filesystem waits on no
// disk. At the test's end it fails the test for each running member whose JetStream is shut down
// (reportOutOfRoom).
func StartCatchupCluster(t testing.TB, config CatchupClusterConfig) *CatchupCluster {
	t.Helper()
	if config.ResponseThreshold <= 0 {
		t.Fatalf("a catch-up cluster's response threshold is a duration above 0, not %v", config.ResponseThreshold)
	}
	c := &CatchupCluster{
		Answerer:       newCatchupUser(t, ""),
		Storage:        newCatchupUser(t, ""),
		Operator:       newCatchupUser(t, ""),
		Writer:         newCatchupUser(t, ""),
		UnboundSession: newCatchupUser(t, ""),
		daemons:        map[string]CatchupUser{},
		dispatches:     map[string]CatchupUser{},
		sessions:       map[string]CatchupUser{},
	}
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
	for _, sid := range config.SessionIDs {
		if !native.ValidNativeSessionID(sid) {
			t.Fatalf("a catch-up cluster's session: %q is not a session id of the native path", sid)
		}
		if _, ok := c.sessions[sid]; ok {
			t.Fatalf("a catch-up cluster's session ids name %q twice", sid)
		}
		c.sessions[sid] = newCatchupUser(t, "")
	}
	for _, user := range config.StoreUsers {
		if user.User.Public == "" {
			t.Fatalf("a catch-up cluster's store user names no nkey: %+v", user)
		}
	}
	requireMemoryFilesystem(t, memoryRoot)
	requireMemoryRoom(t, memoryRoot, config.StoreRoom)
	c.Cluster = noFileStoreLimit.startCluster(t, memoryRoot, 3, c.authorization(t, config))
	c.Cluster.awaitInitial(t)
	t.Cleanup(func() { c.reportOutOfRoom(t) })
	return c
}

// reportOutOfRoom fails t for each running member whose JetStream is shut down, naming /dev/shm
// and its free bytes. nats-server shuts a member's JetStream down when its store cannot write for
// want of room (handleOutOfSpace), and the test's own waits then see only refusals until their
// bounds, so without this the failure would not name its cause. It runs before the members stop,
// since the cluster registered their stops before it.
func (c *CatchupCluster) reportOutOfRoom(t testing.TB) {
	t.Helper()
	for _, s := range c.Servers {
		if srv := s.natsServer(); srv != nil && !srv.JetStreamEnabled() {
			free, err := memoryFree(memoryRoot)
			t.Errorf("testnats: the catch-up cluster's member %s (store %s) runs with its JetStream shut down, as nats-server does when its store runs out of room; %s has %d bytes free (%v)", s.name, s.store, memoryRoot, free, err)
		}
	}
}

// CatchupAnswererGrant is the grant of a catch-up cluster's answering user
// (CatchupCluster.Answerer), from which the cluster's configuration renders that user: it publishes
// only answers, on catchupImportReplies and envoyInboxes, and subscribes only to the catch-up
// endpoints and the NATS Services discovery subjects ($SRV.>).
func CatchupAnswererGrant() Grant {
	return Grant{
		Publish:   GrantRules{Allow: []string{catchupImportReplies, envoyInboxes}},
		Subscribe: GrantRules{Allow: []string{native.CatchupPrefix + ">", "$SRV.>"}},
	}
}

// CatchupStorageGrant is the grant of a catch-up cluster's storage user (CatchupCluster.Storage),
// from which the cluster's configuration renders that user: it publishes the live subjects, the
// queue subjects of topology.CatchupRequestsStream with the acknowledgements of its durable, the
// context and dead-letter records, the dead-letter notice on a sender's direct subject, the
// JetStream API calls catch-up makes on its stores and the KV subjects it writes, and subscribes
// to JetStream's answers and under notifications.: a stored read's event-driven wait subscribes the
// one subject it reads, never a wildcard, so a publish there tells it to read the store again.
func CatchupStorageGrant() Grant {
	return Grant{
		Publish: GrantRules{Allow: []string{
			native.SessionLivePrefix + ">",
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
			// The dead-letter notice goes to the sender's direct subject,
			// notifications.agent.<project>.<sender sid>.
			contracts.AgentSubject("*", "*"),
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
			"$KV." + native.ContextRecordsBucket + ".>",
		}},
		Subscribe: GrantRules{Allow: []string{jetStreamInboxes, "notifications.>"}},
	}
}

// grantEntry is the nkey user public of a configuration, held to grant.
func grantEntry(public string, grant Grant) string {
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: %s, subscribe: %s } }",
		public, grantRulesConfig(grant.Publish), grantRulesConfig(grant.Subscribe))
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

// Session is the session user of sid for its context ctx: the session's one user, whose
// connection takes the context's reply prefix (native.SessionReplyPrefix), as a native client
// sets it.
func (c *CatchupCluster) Session(t testing.TB, sid, ctx string) CatchupUser {
	t.Helper()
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

// Connect is a connection to member's client URL as user, with opts after the user's own options,
// closed when the test ends. It waits for the member's answer as AwaitConnectSeed does, and fails
// the test on a refusal.
func (c *CatchupCluster) Connect(t testing.TB, member int, user CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	uri := c.Servers[member].URL()
	conn, err := AwaitConnectSeed(t, uri, "", append(user.Options(t), opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as %s: %v", c.Name(member), user.Public, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// authorization is the accounts block, and the no_auth_user, every member of c takes
// (StartCatchupCluster).
func (c *CatchupCluster) authorization(t testing.TB, config CatchupClusterConfig) string {
	t.Helper()
	live := native.SessionLivePrefix + ">"
	var exports, imports []string
	for _, export := range listenerwire.CatchupSessionExports {
		if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
			t.Fatalf("the session export %s takes its response threshold from %s, which a catch-up cluster is not given", export.Subject, export.ResponseThresholdSetting)
		}
		exports = append(exports, fmt.Sprintf("{ service: %q, response_threshold: %q }", export.Subject, config.ResponseThreshold.String()))
		imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, export.Subject, export.Subject))
	}
	exports = append(exports, fmt.Sprintf("{ stream: %q }", live))
	imports = append(imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", CatchupStoreAccount, live))
	// Sends: a session stores on its own direct subjects through this service import, and the
	// stream's answer comes back across it, as the parent design's two-account layout has it.
	exports = append(exports, fmt.Sprintf("{ service: %q }", catchupSendSubjects))
	imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, catchupSendSubjects, catchupSendSubjects))

	_, ready := User(t)
	store := []string{
		grantEntry(c.Answerer.Public, CatchupAnswererGrant()),
		grantEntry(c.Storage.Public, CatchupStorageGrant()),
		fmt.Sprintf("{ nkey: %q, permissions: { publish: { deny: [%q] } } }", c.Operator.Public, catchupSessionRequests+">"),
		userEntry(c.Writer.Public,
			[]string{"notifications.>", topology.CatchupRequestsSubjects, "$KV.>", "$JS.API.>"},
			[]string{jetStreamInboxes}),
		userEntry(ready, []string{"$JS.API.INFO"}, []string{jetStreamInboxes}),
	}
	for _, token := range config.DaemonTokens {
		read, err := native.DaemonReadSubject(token)
		if err != nil {
			t.Fatalf("a catch-up cluster's daemon: %v", err)
		}
		daemon := c.daemons[token]
		store = append(store, userEntry(daemon.Public, []string{read}, []string{daemon.InboxPrefix + ".>"}))
	}
	for _, user := range config.StoreUsers {
		store = append(store, userEntry(user.User.Public, user.Publish, user.Subscribe))
	}
	for _, identity := range config.DispatchIdentities {
		endpoint, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
		if err != nil {
			t.Fatalf("a catch-up cluster's Dispatch user: %v", err)
		}
		dispatch := c.dispatches[identity]
		store = append(store, userEntry(dispatch.Public, []string{endpoint}, []string{dispatch.InboxPrefix + ".>"}))
	}
	sessions := []string{fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { deny: [%q] } } }", c.UnboundSession.Public, native.CatchupPrefix+">", ">")}
	for _, sid := range config.SessionIDs {
		sessions = append(sessions, userEntry(c.sessions[sid].Public,
			[]string{catchupSessionRequests + sid + ".>", contracts.AgentSubject("*", sid)},
			[]string{native.SessionLivePrefix + sid + ".>", native.SessionInboxPrefix + sid + ".>"}))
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
no_auth_user: %q
`, CatchupStoreAccount, strings.Join(store, "\n      "), strings.Join(exports, "\n      "),
		CatchupSessionAccount, strings.Join(sessions, "\n      "), strings.Join(imports, "\n      "), ready)
}
