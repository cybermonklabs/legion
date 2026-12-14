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
	// SessionIDs are the session ids each given a session user in the session account.
	SessionIDs []string
	// NativeSessions are sessions of SessionIDs whose user the cluster also grants what a native
	// session's connection reaches beyond catch-up (NativeSession). They stand in for the session
	// grant that the deployment renders; with none, each session reaches catch-up alone.
	NativeSessions []NativeSession
}

// NativeSession is a session of a catch-up cluster whose user may also write its own presence
// key and each of its contexts' position keys, read each of those position keys by its exact-key
// direct get, send each context's role receipts and lease reads, subscribe to the session's
// agent-stream control subject, and publish its sends into ENVOY_NOTIFICATIONS. The store account
// exports what these reach as services (nativeServices, and each send subject), which the session
// account imports, each as a same-name import. It stands in for the session grant that the
// deployment renders.
type NativeSession struct {
	SessionID string
	// Contexts are the session's contexts the grant names.
	Contexts []string
	// ClientInstanceID is the client instance whose presence key the grant names, "" for the
	// missing-instance key.
	ClientInstanceID string
	// Sends are the subjects the session may publish into ENVOY_NOTIFICATIONS, each one subject
	// with no wildcard; none where nil.
	Sends []string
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
		for _, verb := range []native.RoleSessionVerb{native.RoleSessionVerbReceipt, native.RoleSessionVerbRead} {
			subject, err := native.RoleSessionSubject(verb, n.SessionID, ctx)
			if err != nil {
				t.Fatalf("a catch-up cluster's native session: %v", err)
			}
			publish = append(publish, subject)
		}
	}
	return append(publish, n.Sends...), []string{contracts.AgentStreamControlSubject(n.SessionID)}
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
	// Answerer is the catch-up service's answering user: it publishes only answers, on
	// catchupImportReplies and envoyInboxes, and subscribes only to the catch-up endpoints and the
	// NATS Services discovery subjects ($SRV.>).
	Answerer CatchupUser
	// Storage is the catch-up service's storage user, which reads and writes the stores: it
	// publishes the live subjects, the queue subjects of topology.CatchupRequestsStream with the
	// acknowledgements of its durable, the context and dead-letter records, the dead-letter notice
	// on a sender's direct subject, and JetStream's API and KV subjects, and subscribes to
	// JetStream's answers and under notifications.: a stored read's event-driven wait subscribes the
	// one subject it reads, never a wildcard, so a publish there tells it to read the store again.
	Storage CatchupUser
	// Operator may publish and subscribe to anything: the one store-account user that may
	// subscribe to catchupImportReplies or >.
	Operator CatchupUser
	// Writer is the test's writer of stored state: it publishes into every store, ENVOY_NOTIFICATIONS
	// and ENVOY_MAILBOXES under notifications., the queue subjects and the KV subjects, and to
	// JetStream's API, and subscribes only to JetStream's answers.
	Writer CatchupUser
	// daemons are the daemon users, by project token, each with its reply prefix as its inbox
	// prefix.
	daemons map[string]CatchupUser
	// sessions are the session users, by session id.
	sessions map[string]CatchupUser
}

// StartCatchupCluster starts three in-process servers routed as one cluster (StartClusterConfig),
// each with the same two accounts, and returns once the cluster is ready (AwaitReady):
//
//   - CatchupStoreAccount, with JetStream, holds the users of CatchupCluster's fields, one daemon
//     user for each of config.DaemonTokens, which publishes only its trusted read
//     (native.DaemonReadSubject) and subscribes only to its reply prefix
//     (native.DaemonReplyPrefix), and the no_auth_user AwaitReady connects as, which may only ask
//     JetStream for the account's information. No user of it but the operator may subscribe to
//     catchupImportReplies or >. It exports each subject of listenerwire.CatchupSessionExports as a
//     service whose response threshold is config.ResponseThreshold, the sessions' direct subjects
//     (catchupSendSubjects) as a service, and the live subjects (native.SessionLivePrefix) as a
//     stream.
//   - CatchupSessionAccount, with JetStream disabled, holds one session user for each of
//     config.SessionIDs, which publishes only its own requests under each export
//     (envoy.catchup.v1.*.session.<sid>.>) and its own direct subjects
//     (notifications.agent.*.<sid>), and subscribes only to its own live subjects and its own
//     reply prefixes (native.SessionLivePrefix and native.SessionInboxPrefix, then <sid>.>). It
//     imports each service export as a same-name wildcard service import, its local subject (to)
//     the export's own, and the live subjects as a stream. A session of config.NativeSessions also
//     takes NativeSession's grant, through the services nativeServices names.
//
// Each user authenticates with an nkey of its own. A test opens a connection as any of them with
// Connect, or with the user's Options.
func StartCatchupCluster(t testing.TB, config CatchupClusterConfig) *CatchupCluster {
	t.Helper()
	if config.ResponseThreshold <= 0 {
		t.Fatalf("a catch-up cluster's response threshold is a duration above 0, not %v", config.ResponseThreshold)
	}
	c := &CatchupCluster{
		Answerer: newCatchupUser(t, ""),
		Storage:  newCatchupUser(t, ""),
		Operator: newCatchupUser(t, ""),
		Writer:   newCatchupUser(t, ""),
		daemons:  map[string]CatchupUser{},
		sessions: map[string]CatchupUser{},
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
	for _, sid := range config.SessionIDs {
		if !native.ValidNativeSessionID(sid) {
			t.Fatalf("a catch-up cluster's session: %q is not a session id of the native path", sid)
		}
		if _, ok := c.sessions[sid]; ok {
			t.Fatalf("a catch-up cluster's session ids name %q twice", sid)
		}
		c.sessions[sid] = newCatchupUser(t, "")
	}
	c.Cluster = StartClusterConfig(t, 3, c.authorization(t, config))
	return c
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
	var exports, imports, sessionRequests []string
	for _, export := range listenerwire.CatchupSessionExports {
		if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
			t.Fatalf("the session export %s takes its response threshold from %s, which a catch-up cluster is not given", export.Subject, export.ResponseThresholdSetting)
		}
		under, ok := strings.CutSuffix(export.Subject, ">")
		if !ok {
			t.Fatalf("the session export %s does not end in >, so it names no subjects under a session id", export.Subject)
		}
		exports = append(exports, fmt.Sprintf("{ service: %q, response_threshold: %q }", export.Subject, config.ResponseThreshold.String()))
		imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, export.Subject, export.Subject))
		sessionRequests = append(sessionRequests, under)
	}
	exports = append(exports, fmt.Sprintf("{ stream: %q }", live))
	imports = append(imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", CatchupStoreAccount, live))
	// Sends: a session stores on its own direct subjects through this service import, and the
	// stream's answer comes back across it, as the parent design's two-account layout has it.
	exports = append(exports, fmt.Sprintf("{ service: %q }", catchupSendSubjects))
	imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, catchupSendSubjects, catchupSendSubjects))

	_, ready := User(t)
	store := []string{
		userEntry(c.Answerer.Public,
			[]string{catchupImportReplies, envoyInboxes},
			[]string{native.CatchupPrefix + ">", "$SRV.>"}),
		userEntry(c.Storage.Public,
			[]string{
				live,
				topology.CatchupRequestsSubjects,
				// The acknowledgements of the queue's durable and of catchup-retirements, each in
				// nats-server's subject form $JS.ACK.<stream>.<consumer>.… and in the form its ack
				// format v2 feature flag turns on (FeatureFlagJsAckFormatV2, server/consumer.go in
				// v2.15.1), which puts the domain and the account's hash first.
				"$JS.ACK." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".>",
				"$JS.ACK.*.*." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".>",
				"$JS.ACK." + notificationsStream + "." + topology.CatchupRetirementsDurable + ".>",
				"$JS.ACK.*.*." + notificationsStream + "." + topology.CatchupRetirementsDurable + ".>",
				native.ContextPrefix + ">",
				native.DeadLetterPrefix + ">",
				// The dead-letter notice goes to the sender's direct subject,
				// notifications.agent.<project>.<sender sid>.
				contracts.AgentSubject("*", "*"),
				"$JS.API.>",
				"$KV." + native.PositionsBucket + "." + native.PredecessorProgressKeyToken + ".*",
				"$KV." + topology.SenderBudgetBucket + ".*",
				"$KV." + native.ContextRecordsBucket + ".>",
			},
			[]string{jetStreamInboxes, "notifications.>"}),
		fmt.Sprintf("{ nkey: %q }", c.Operator.Public),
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
	natives := map[string]NativeSession{}
	for _, n := range config.NativeSessions {
		if _, ok := c.sessions[n.SessionID]; !ok {
			t.Fatalf("the catch-up cluster's native session %q is none of its session ids", n.SessionID)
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
	sends := map[string]bool{}
	for _, n := range config.NativeSessions {
		for _, subject := range n.Sends {
			if !sends[subject] {
				sends[subject] = true
				exports = append(exports, fmt.Sprintf("{ service: %q }", subject))
				imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", CatchupStoreAccount, subject, subject))
			}
		}
	}
	var sessions []string
	for _, sid := range config.SessionIDs {
		publish := make([]string, len(sessionRequests), len(sessionRequests)+1)
		for i, under := range sessionRequests {
			publish[i] = under + sid + ".>"
		}
		publish = append(publish, contracts.AgentSubject("*", sid))
		subscribe := []string{native.SessionLivePrefix + sid + ".>", native.SessionInboxPrefix + sid + ".>"}
		if n, ok := natives[sid]; ok {
			more, also := n.grant(t)
			publish, subscribe = append(publish, more...), append(subscribe, also...)
		}
		sessions = append(sessions, userEntry(c.sessions[sid].Public, publish, subscribe))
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
