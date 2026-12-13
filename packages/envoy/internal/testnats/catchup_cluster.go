//go:build unix

package testnats

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The two accounts of a catch-up cluster (StartCatchupCluster), as the native path lays a hub out
// (nativeaccounts.Accounts).
const (
	// CatchupStoreAccount has JetStream and holds every store and every trusted user: the catch-up
	// service's answering and storage users, each daemon, the operator and the test writer.
	CatchupStoreAccount = nativeaccounts.StoreAccount
	// CatchupSessionAccount has JetStream disabled and holds every session user.
	CatchupSessionAccount = nativeaccounts.SessionAccount
)

// catchupImportReplies is where nats-server sends the answer to a request that crossed a service
// import (nativeaccounts.ImportReplies).
const catchupImportReplies = nativeaccounts.ImportReplies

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
	// StoreUsers are further users of the store account, each held to exactly its grant: the users
	// of another service a test runs beside catch-up on the same accounts, fan-out's among them.
	// None by default.
	StoreUsers []StoreUser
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
//   - CatchupStoreAccount, with JetStream, holds the users of CatchupCluster's fields, each of
//     config.StoreUsers, held to its grant, one daemon user for each of config.DaemonTokens, which
//     publishes only its trusted read (native.DaemonReadSubject) and subscribes only to its reply
//     prefix (native.DaemonReplyPrefix), and the no_auth_user AwaitReady connects as, which may
//     only ask JetStream for the account's information. No user of it but the operator, and a
//     store user whose grant names them, may subscribe to catchupImportReplies or >. It exports
//     each subject of listenerwire.CatchupSessionExports as a service whose response threshold is
//     config.ResponseThreshold, and the live subjects (native.SessionLivePrefix) as a stream.
//   - CatchupSessionAccount, with JetStream disabled, holds one session user for each of
//     config.SessionIDs, which publishes only its own requests under each export
//     (envoy.catchup.v1.*.session.<sid>.>) and subscribes only to its own live subjects and its own
//     reply prefixes (native.SessionLivePrefix and native.SessionInboxPrefix, then <sid>.>). It
//     imports each export as a same-name wildcard service import, its local subject (to) the
//     export's own, and the live subjects as a stream.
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
	for _, user := range config.StoreUsers {
		if user.User.Public == "" {
			t.Fatalf("a catch-up cluster's store user names no nkey: %+v", user)
		}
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

// authorization is the accounts block of nativeaccounts.Accounts for c's users, and the
// no_auth_user, every member of c takes (StartCatchupCluster).
func (c *CatchupCluster) authorization(t testing.TB, config CatchupClusterConfig) string {
	t.Helper()
	_, ready := User(t)
	layout := nativeaccounts.Layout{
		ResponseThreshold: config.ResponseThreshold,
		Answerer:          c.Answerer.Public,
		Storage:           c.Storage.Public,
		Operator:          c.Operator.Public,
		Writer:            c.Writer.Public,
		Ready:             ready,
	}
	for _, token := range config.DaemonTokens {
		layout.Daemons = append(layout.Daemons, nativeaccounts.Daemon{Token: token, NKey: c.daemons[token].Public})
	}
	for _, user := range config.StoreUsers {
		layout.StoreUsers = append(layout.StoreUsers, nativeaccounts.User{NKey: user.User.Public, Publish: user.Publish, Subscribe: user.Subscribe})
	}
	for _, sid := range config.SessionIDs {
		layout.Sessions = append(layout.Sessions, nativeaccounts.Session{ID: sid, NKey: c.sessions[sid].Public})
	}
	accounts, err := nativeaccounts.Accounts(layout)
	if err != nil {
		t.Fatalf("a catch-up cluster's accounts: %v", err)
	}
	return accounts + fmt.Sprintf("no_auth_user: %q\n", ready)
}
