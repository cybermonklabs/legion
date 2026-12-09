// Package testnatscallout is a test fixture: a hub that puts the real NATS auth service
// (internal/cipher/natscallout, deciding with its own Decide and answering with its own grants) in
// front of an in-process nats-server (internal/testnats), for a module outside
// github.com/sjawhar/envoy (packages/daemon's tests of the connection its service token makes),
// which Go's internal-package rule keeps from importing either. It is natscred's rig
// (natscred/rig_test.go, startRig) made public: the hub is configured as the production hub renders
// it (infra/core's nats_callout.go, AuthCallout: config mode, no accounts block, so the service
// places every client it admits in the global account, $G, beside the static users), and a test
// owns only the services the service lists, in BROKER_NATS_SERVICES' form, the verifier of a
// service's platform token and, through its options (Option), the broker's exchange list, the
// Dispatch the service asks about a held daemon's projects and person, and static users of its own.
// Everything else the service decides as the broker does.
//
// It is a package of its own rather than part of testnatsinprocess because of what it links. Seven
// of the daemon's test packages link testnatsinprocess (through packages/daemon/internal/testnats),
// and packages/envoy/scripts/forced-order.sh builds it with the odatrace tag, while natscallout's
// import closure is the broker's (authelia's oauth2 provider, the AWS SDK, GCP Secret Manager,
// go-oidc): only the tests that need the auth service import this package, and with it that
// closure. internal/testnats stays the one place the server is made, and natscallout the one place
// a connection is decided.
package testnatscallout

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// Verifier is the test's own verifier of a service's platform identity token, in the broker's
// place (natscallout.Deps.ServiceToken): it answers the account the raw token names, whether that
// is a Google account, and when the token was issued and expires, or the error that refuses the
// token, which the service counts under service_token_not_verified (under budget instead when ctx,
// which carries the decision's budget, ended first). The service holds the answer to its own rules
// after it, as the broker's verifier's answer is held: a token that lives longer than an hour is
// refused (token_too_long), one whose expiry has passed (token_not_live), and an account no listed
// service names (service_not_listed). It is called on the service's goroutines, once per CONNECT
// that presents a service's user and password, the keeper's probe dials among them, and may be
// called by several at once.
type Verifier func(ctx context.Context, raw string) (account string, google bool, issued, expiry time.Time, err error)

// Option is one change to the hub Start or StartCluster runs, beside the services it lists and the
// verifier of their tokens.
type Option func(*options)

// options are the hub's changes, as the Options given to Start or StartCluster set them.
type options struct {
	exchange exchangeList
	dispatch *Dispatch
	static   []staticUser
}

// staticUser is a user the server admits by its own configuration (WithStaticUser).
type staticUser struct {
	key   string
	grant natsgrant.Permissions
}

// ExchangeEntry is one account's entry of the broker's exchange list (BROKER_EXCHANGE_ACCOUNTS), as
// the auth service reads it for a daemon entry written with "-" (natscallout.Deps.Exchange): the
// person the account's token acts for, "" for a job account's, which names none, and the projects
// its token carries, which the daemon's grant is held to.
type ExchangeEntry struct {
	Person   string
	Projects []string
}

// WithExchange gives the service the broker's exchange list: entries by account, as a Kubernetes
// subject or a Google account address, the form BROKER_NATS_SERVICES writes an entry's account in.
// An account entries do not list has no exchange entry. Without it the service reads no exchange
// list, and refuses every daemon entry written with "-" held_to_projects, as a broker does that
// cannot hold one.
func WithExchange(entries map[string]ExchangeEntry) Option {
	copied := make(exchangeList, len(entries))
	for account, entry := range entries {
		copied[account] = ExchangeEntry{Person: entry.Person, Projects: slices.Clone(entry.Projects)}
	}
	return func(o *options) { o.exchange = copied }
}

// Dispatch is the Dispatch the service asks about a held daemon's projects and person
// (natscallout.Deps.Access and MemberKind), in place of Dispatch's project-access routes, as the
// broker's projectaccess.Client reads them. Seen is each project Dispatch holds, with the persons
// who see it: a project it does not list is one Dispatch does not hold, and a person a project does
// not list cannot see it. MemberKinds is each person's member kind, "full" or "restricted" as
// Dispatch answers it ("none" for a person Dispatch holds no row for); a person it does not list is
// answered "none", as Dispatch answers a person it holds no row for. Its answers do not change after
// Start.
type Dispatch struct {
	Seen        map[string][]string
	MemberKinds map[string]string
}

// WithDispatch gives the service dispatch to ask, which it asks at its start and every 20 s after,
// never inside a decision. Without it the service has no Dispatch to ask, and refuses every daemon
// entry written with "-" held_to_projects, as a broker with no BROKER_PROJECT_ACCESS_URL does.
func WithDispatch(dispatch Dispatch) Option {
	copied := Dispatch{Seen: make(map[string][]string, len(dispatch.Seen)), MemberKinds: maps.Clone(dispatch.MemberKinds)}
	for project, persons := range dispatch.Seen {
		copied.Seen[project] = slices.Clone(persons)
	}
	return func(o *options) { o.dispatch = &copied }
}

// heldDaemonPerson is the person the exchange entry of HeldDaemon and HeldDaemonDeps acts for.
const heldDaemonPerson = "legion-daemon@example.com"

// HeldDaemon is the options that have the service admit the daemon entry written with "-" for
// account, daemon/-/-=<account>, held to project alone: WithExchange with account's entry, which
// lists project for one person, and WithDispatch with that person seeing project as a full member.
// The service answers that daemon natsgrant.WithinProjects of the daemon's grant
// (natsgrant.Daemon) for project and account, as the broker answers a daemon/-/- entry whose
// exchange entry lists project. A test lists the entry in Start's services and passes these beside
// its other options. Each replaces the exchange list or the Dispatch an earlier option gave, so a
// test that holds more than one daemon writes WithExchange and WithDispatch itself.
func HeldDaemon(account, project string) []Option {
	exchange, dispatch := heldDaemonAccess(account, project)
	return []Option{WithExchange(exchange), WithDispatch(dispatch)}
}

// HeldDaemonDeps is deps with HeldDaemon's exchange list and Dispatch wired in
// (natscallout.Deps.Exchange, Access and MemberKind), as the broker wires them from
// BROKER_EXCHANGE_ACCOUNTS and Dispatch's project-access routes, for a test that starts the auth
// service itself (natscallout.Start) rather than through Start: the service admits the daemon entry
// daemon/-/-=<account> held to project alone. The test waits for the service to hold Dispatch's
// first answers (natscallout.Service.HeldAnswersRead) before it connects the daemon, as Start
// waits.
func HeldDaemonDeps(deps natscallout.Deps, account, project string) natscallout.Deps {
	exchange, dispatch := heldDaemonAccess(account, project)
	deps.Exchange = exchange.mapped
	deps.Access, deps.MemberKind = dispatch.access, dispatch.memberKind
	return deps
}

// heldDaemonAccess is the exchange list and the Dispatch of HeldDaemon and HeldDaemonDeps:
// account's entry, which lists project for heldDaemonPerson, and that person seeing project as a
// full member.
func heldDaemonAccess(account, project string) (exchangeList, Dispatch) {
	return exchangeList{account: {Person: heldDaemonPerson, Projects: []string{project}}},
		Dispatch{Seen: map[string][]string{project: {heldDaemonPerson}}, MemberKinds: map[string]string{heldDaemonPerson: projectaccess.MemberFull}}
}

// WithStaticUser lists the nkey user publicKey in the server's own configuration, as a hub renders
// a seed's static user, held to grant's allow lists: the server admits that user without asking the
// auth service (StaticKeys lists its key). A test connects as it with the seed it made the key from.
// A grant with a deny entry is refused at Start, since the configuration this rig writes holds allow
// lists alone.
func WithStaticUser(publicKey string, grant natsgrant.Permissions) Option {
	return func(o *options) {
		o.static = append(o.static, staticUser{key: publicKey, grant: natsgrant.Permissions{
			Publish: slices.Clone(grant.Publish), Subscribe: slices.Clone(grant.Subscribe),
			PublishDeny: slices.Clone(grant.PublishDeny), SubscribeDeny: slices.Clone(grant.SubscribeDeny),
		}})
	}
}

// The kinds of account a service's platform identity token names, as the broker's settings spell
// them: a Kubernetes service account's subject, or a Google account's address. They are spelled
// here rather than taken from a provider package, which only the identity registries name
// (identity/boot's TestEachProviderStaysInItsPackage).
const (
	kubernetesAccountKind identity.Kind = "kubernetes"
	googleAccountKind     identity.Kind = "google"
)

// Hub is a NATS server running in the test process with the real auth service in front of it
// (Start): every client that is not one of the server's static users is admitted, or refused, by
// the service, as the deployed hub's clients are.
type Hub struct {
	*rig
	server *testnats.Server
}

// Cluster is n NATS servers running in the test process, routed to each other with JetStream
// clustered across them, with the real auth service in front of every member (StartCluster), as the
// clustered hub runs.
type Cluster struct {
	*rig
	cluster *testnats.Cluster
}

// rig is what a Hub and a Cluster share: the server's static users, the auth service and what it
// was started with.
type rig struct {
	url string
	// adminKey and adminSign are the admin's public key and the signer of its nonce (Admin);
	// serviceKey is the public key of the auth service's own user, which the server admits by its
	// configuration as it admits the admin, and staticKeys the keys of the test's own static users
	// (WithStaticUser).
	adminKey, serviceKey string
	staticKeys           []string
	adminSign            nats.SignatureHandler
	// log is the service's log, which its reporter writes while a test reads it, and registry
	// counts its decisions (natscallout.NewMetrics), which a test reads to see why a connection was
	// refused: the log has only one line a minute of them.
	log      *logtest.Buffer
	registry *metrics.Registry
	// settings and deps are the service's, which StartService starts again after a StopService.
	settings natscallout.Settings
	deps     natscallout.Deps

	// mu guards the running service, nil once StopService stopped it, and the tokens the
	// verifier was given, which the service's goroutines append to while a test reads them.
	mu      sync.Mutex
	service *natscallout.Service
	tokens  []string
}

// NotificationStreamSubjects returns the stream's public and private subject families for test
// modules that cannot import internal/bus.
func NotificationStreamSubjects() []string { return bus.StreamCarriedSubjects() }

// Start runs a hub in the test process: callout keys of its own (testnats.NewCalloutKeys), a
// nats-server with JetStream configured with them (testnats.StartWithCalloutServer) that admits
// users by its own configuration, the auth service's, an admin granted every subject both ways
// (Admin) and each of WithStaticUser's, and sends every other client to the service; and the
// service itself (natscallout.Start) on the three seeds, each written 0600 under t.TempDir(),
// listing services, which takes BROKER_NATS_SERVICES' form (config.ParseNATSServices: for example
// "daemon/-/-=system:serviceaccount:example-ns:example-daemon"), and verifying each platform token
// with verify, after it records the token (Tokens). A daemon entry written with "-" is held to its
// exchange projects by WithExchange's list and WithDispatch's answers (HeldDaemon gives both for
// one project), and refused held_to_projects without both; config.ParseNATSServices refuses a
// daemon entry written with "*". The service's log and decision counter are the hub's own
// (ServiceLog, Refused).
// Start returns once the service's subscription has reached the server (natscallout.Service.Ready)
// and the service holds Dispatch's first answers about each held daemon
// (natscallout.Service.HeldAnswersRead), waiting as long as the test may run (testnats.Context),
// and the service and the server are closed when the test ends.
//
// The service's Decide and its grants are natscallout's own and cannot be replaced: what a client
// is admitted to is what the deployed hub admits it to. The broker behind the service introspects
// no token, so a test presents it no session's credential (a token beside a proof, with no user).
func Start(t testing.TB, services string, verify Verifier, options ...Option) *Hub {
	t.Helper()
	r, keys, static := newRig(t, services, verify, options)
	server, url := testnats.StartWithCalloutServer(t, keys, static...)
	r.url, r.settings.URLs = url, []string{url}
	h := &Hub{rig: r, server: server}
	h.StartService(t)
	return h
}

// StartCluster is Start on a cluster of n members (testnats.StartClusterWithCallout), each
// configured as Start configures its one server, with JetStream clustered across them: the service
// connects to the members' URLs, and every member sends it its clients. It returns once the cluster
// is ready (testnats.Cluster.AwaitReady), every member admits the service's own user, and the
// service is ready as Start's is.
func StartCluster(t testing.TB, n int, services string, verify Verifier, options ...Option) *Cluster {
	t.Helper()
	r, keys, static := newRig(t, services, verify, options)
	cluster := testnats.StartClusterWithCallout(t, n, keys, static...)
	r.url, r.settings.URLs = cluster.URL(), cluster.URLs()
	c := &Cluster{rig: r, cluster: cluster}
	c.StartService(t)
	return c
}

// newRig reads services and options as Start does, and answers the rig with no URL and no running
// service, the callout keys the server is to be configured with, and the static users it admits.
func newRig(t testing.TB, services string, verify Verifier, given []Option) (*rig, testnats.CalloutKeys, []testnats.StaticUser) {
	t.Helper()
	if verify == nil {
		t.Fatal("testnatscallout: a hub verifies each service token with the test's Verifier, and Start was given none")
	}
	listed, err := config.ParseNATSServices(services)
	if err != nil {
		t.Fatalf("testnatscallout: read the services the hub lists: %v", err)
	}
	var o options
	for _, option := range given {
		option(&o)
	}
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	admin, err := nkeys.FromSeed([]byte(adminSeed))
	if err != nil {
		t.Fatalf("testnatscallout: read the admin's seed: %v", err)
	}
	everything := []string{">"}
	static := []testnats.StaticUser{{NKey: adminKey, Publish: everything, Subscribe: everything}}
	var staticKeys []string
	for _, user := range o.static {
		if len(user.grant.PublishDeny) > 0 || len(user.grant.SubscribeDeny) > 0 {
			t.Fatalf("testnatscallout: the static user %s's grant has publish denies %q and subscribe denies %q; this rig holds allow lists alone", user.key, user.grant.PublishDeny, user.grant.SubscribeDeny)
		}
		static = append(static, testnats.StaticUser{NKey: user.key, Publish: user.grant.Publish, Subscribe: user.grant.Subscribe})
		staticKeys = append(staticKeys, user.key)
	}
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatalf("testnatscallout: write the auth service's %s: %v", name, err)
		}
		return path
	}
	log := &logtest.Buffer{}
	registry := metrics.New()
	r := &rig{
		adminKey: adminKey, serviceKey: keys.ServicePublic, staticKeys: staticKeys, adminSign: admin.Sign,
		log: log, registry: registry,
		settings: natscallout.Settings{
			SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
			XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
		},
	}
	r.deps = natscallout.Deps{
		ServiceToken: func(ctx context.Context, raw string) (identity.Caller, error) {
			r.mu.Lock()
			r.tokens = append(r.tokens, raw)
			r.mu.Unlock()
			account, google, issued, expiry, err := verify(ctx, raw)
			if err != nil {
				return identity.Caller{}, err
			}
			kind := kubernetesAccountKind
			if google {
				kind = googleAccountKind
			}
			return identity.Caller{Account: identity.Account{Kind: kind, Address: account}, IssuedAt: issued, Expiry: expiry}, nil
		},
		Log:     slog.New(slog.NewTextHandler(log, nil)),
		Metrics: natscallout.NewMetrics(registry),
	}
	if o.exchange != nil {
		r.deps.Exchange = o.exchange.mapped
	}
	if o.dispatch != nil {
		r.deps.Access, r.deps.MemberKind = o.dispatch.access, o.dispatch.memberKind
	}
	return r, keys, static
}

// exchangeList is WithExchange's entries by account.
type exchangeList map[string]ExchangeEntry

// mapped is the entry of account, as identity.Registry.MappedForAccount answers it.
func (entries exchangeList) mapped(account string) (string, []string, bool) {
	entry, listed := entries[account]
	if !listed {
		return "", nil, false
	}
	return entry.Person, slices.Clone(entry.Projects), true
}

// access is Dispatch's answer about project for person, as projectaccess.Client answers it: a
// private project person sees or does not, asked now, or a *projectaccess.ProjectNotFoundError for
// a project Dispatch does not hold.
func (d *Dispatch) access(_ context.Context, project, person string) (projectaccess.Answer, error) {
	asked := time.Now()
	persons, held := d.Seen[project]
	if !held {
		return projectaccess.Answer{}, &projectaccess.ProjectNotFoundError{Project: project, AskedAt: asked}
	}
	return projectaccess.Answer{
		Project: project, Visibility: projectaccess.VisibilityPrivate, Person: person,
		Visible: slices.Contains(persons, person), AskedAt: asked,
	}, nil
}

// memberKind is person's member kind as Dispatch answers it, asked now, as
// projectaccess.Client.MemberKindAsOf answers it: MemberKinds' entry, or "none".
func (d *Dispatch) memberKind(_ context.Context, person string) (string, time.Time, error) {
	if kind, listed := d.MemberKinds[person]; listed {
		return kind, time.Now(), nil
	}
	return projectaccess.MemberNone, time.Now(), nil
}

// URL is the hub's client URL, the same across every StopServer and StartServer (testnats.Server.URL),
// and a cluster's every member's URL in one, comma-separated, as nats.go takes a server list.
func (r *rig) URL() string { return r.url }

// Admin connects to the hub as its admin, a user the server admits by its own configuration with
// every subject granted both ways, for what a test does beside the client under test: making a
// stream, publishing a fixture, reading what the client sent. The connection reconnects without
// limit, so it is back once a StopServer's StartServer has run, and is closed when the test ends.
// Each call makes another connection.
func (r *rig) Admin(t testing.TB) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(r.url, nats.Nkey(r.adminKey, r.adminSign), nats.Name(adminName),
		nats.Timeout(adminConnectTimeout), nats.MaxReconnects(-1), nats.ReconnectWait(adminReconnectWait))
	if err != nil {
		t.Fatalf("testnatscallout: connect to the hub at %s as its admin: %v", r.url, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// adminName is the name each Admin connection gives the server, which /connz lists it by.
const adminName = "testnatscallout admin"

// adminConnectTimeout bounds an Admin connect's dial and handshake: the server already admits the
// static users when Start returns, so it only leaves room for a loaded machine, as natscred's rig
// tests leave their connects. adminReconnectWait is the wait between an Admin connection's
// reconnects, short, so the admin is back soon after a StartServer.
const (
	adminConnectTimeout = 10 * time.Second
	adminReconnectWait  = 100 * time.Millisecond
)

// StaticKeys lists the public keys of the admin, the auth service's own user, and each user added with WithStaticUser.
// The server admits these users without asking the auth service and reports their keys as authorized_user in /connz?auth=true.
// The list excludes the readiness user that StartCluster adds.
func (r *rig) StaticKeys() []string {
	return append([]string{r.adminKey, r.serviceKey}, r.staticKeys...)
}

// StopServer shuts the nats-server down, as stopping a server an operator restarts does
// (testnats.Server.Stop): every client's connection drops, the auth service's among them, and the
// URL's port refuses each new connection until StartServer. Stopping a stopped server does nothing.
func (h *Hub) StopServer(t testing.TB) {
	t.Helper()
	h.server.Stop(t)
}

// StartServer runs the nats-server again on the store and the configuration it had
// (testnats.Server.Start), at the same URL, and returns once it accepts connections and, while the
// auth service runs, once the service has reconnected and its subscription has reached the server
// again (natscallout.Service.Ready), so the next client the server sends it is decided rather than
// left unanswered. It waits as long as the test may run.
func (h *Hub) StartServer(t testing.TB) {
	t.Helper()
	h.server.Start(t)
	h.awaitRunning(t)
}

// MonitorURL is the nats-server's monitoring endpoint (testnats.Server.MonitorURL), where
// /connz?auth=true lists each open client connection with the user it was authorized as;
// state=closed lists the closed ones instead, and state=all both. The listener is the server's own,
// so a StopServer and a StartServer give it a new port, and a test reads this again after one; it
// is "" while the server is stopped. The server moves a closing connection from its open list to its
// closed one on a goroutine of its own, so a read just after a connection closed may find it on
// neither list, or on both (testnats.Server.Connections): read the inventory once the test's own
// connections are at rest.
func (h *Hub) MonitorURL() string { return h.server.MonitorURL() }

// ServerLog is everything the nats-server has logged so far (testnats.Server.Log), each line
// "[<level>] <line>": a client's publish or subscribe its grant does not allow is logged at ERR as
// a "Publish Violation" or a "Subscription Violation" naming the subject, as the client is sent
// "Permissions Violation".
func (h *Hub) ServerLog() string { return h.server.Log() }

// Members is how many members the cluster has.
func (c *Cluster) Members() int { return len(c.cluster.Servers) }

// MemberURL is member i's client URL, the same across every StopMember and StartMember, for a
// client that must reach that member alone.
func (c *Cluster) MemberURL(i int) string { return c.cluster.Servers[i].URL() }

// Name is member i's server_name, which a stream's info names its leader and replicas by.
func (c *Cluster) Name(i int) string { return c.cluster.Name(i) }

// Member is the index of the member whose server_name is name, or -1 when none has it.
func (c *Cluster) Member(name string) int { return c.cluster.Member(name) }

// MemberMonitorURL is member i's monitoring endpoint (testnats.Server.MonitorURL), as
// Hub.MonitorURL reads a lone server's: "" while member i is stopped.
func (c *Cluster) MemberMonitorURL(i int) string { return c.cluster.Servers[i].MonitorURL() }

// StopMember shuts member i down (testnats.Server.Stop): its clients' connections drop, and a
// replicated stream it led elects another leader among the members still running, while a quorum of
// them runs. Stopping a stopped member does nothing.
func (c *Cluster) StopMember(t testing.TB, i int) {
	t.Helper()
	c.cluster.Servers[i].Stop(t)
}

// StartMember runs member i again on its store and its configuration (testnats.Server.Start), and
// returns once the cluster is ready again (testnats.Cluster.AwaitReady) and, while the auth service
// runs, once its subscription has reached the cluster again. It waits as long as the test may run.
func (c *Cluster) StartMember(t testing.TB, i int) {
	t.Helper()
	c.cluster.Servers[i].Start(t)
	c.cluster.AwaitReady(t)
	c.awaitRunning(t)
}

// MoveStreamLeader makes member i the leader of stream and waits for every replica to become current.
// It sends the step-down request on an authenticated admin connection.
func (c *Cluster) MoveStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	testnats.MoveStreamLeaderOn(t, c.Admin(t), stream, c.Name(i))
}

// ServerLog is everything member i has logged so far, as Hub.ServerLog reads a lone server's.
func (c *Cluster) ServerLog(i int) string { return c.cluster.Servers[i].Log() }

// awaitRunning waits, while the auth service runs, for its subscription to reach the server again.
func (r *rig) awaitRunning(t testing.TB) {
	t.Helper()
	r.mu.Lock()
	service := r.service
	r.mu.Unlock()
	if service != nil {
		r.awaitReady(t, service)
	}
}

// StopService stops the auth service, so the server has nobody to ask about a client and admits
// none but its static users until StartService: each other client's CONNECT waits out the server's
// authorization timeout (testnats.CalloutAuthTimeout) and is refused. Stopping a stopped service
// does nothing.
func (r *rig) StopService() {
	r.mu.Lock()
	service := r.service
	r.service = nil
	r.mu.Unlock()
	if service != nil {
		service.Close()
	}
}

// StartService starts the auth service on the hub's keys, services, verifier and options, closed
// when the test ends, and returns once its subscription has reached the server, so the next client
// the server sends it is decided, and once it holds Dispatch's first answers about each held daemon
// (natscallout.Service.HeldAnswersRead); it waits as long as the test may run. Start calls it; a
// test calls it again after StopService. Its log and decision counter are the ones the earlier
// service wrote, so ServiceLog and Refused read across the stop.
func (r *rig) StartService(t testing.TB) {
	t.Helper()
	r.mu.Lock()
	running := r.service != nil
	r.mu.Unlock()
	if running {
		t.Fatal("testnatscallout: start the hub's auth service while it runs")
	}
	service, err := natscallout.Start(t.Context(), r.settings, r.deps)
	if err != nil {
		t.Fatalf("testnatscallout: start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	r.awaitReady(t, service)
	if err := service.HeldAnswersRead(testnats.Context(t)); err != nil {
		t.Fatalf("testnatscallout: wait for the auth service to read Dispatch's first answers about its held daemons: %v", err)
	}
	r.mu.Lock()
	r.service = service
	r.mu.Unlock()
}

// awaitReady waits, as long as the test may run (testnats.Context), for service's subscription to
// reach the server.
func (r *rig) awaitReady(t testing.TB, service *natscallout.Service) {
	t.Helper()
	if err := service.Ready(testnats.Context(t)); err != nil {
		t.Fatalf("testnatscallout: wait for the auth service to subscribe at the hub at %s: %v", r.url, err)
	}
}

// ServiceLog is everything the auth service has logged so far: a line for each kind of refusal,
// failed answer or drop at most once a minute, each with its first event's detail and never a
// credential (natscallout.Deps.Log). A test prints it beside a refusal it did not expect.
func (r *rig) ServiceLog() string { return r.log.String() }

// Tokens is each raw token the verifier was given, in the order the service asked it, across every
// StopService and StartService: a copy, safe to read while the service runs.
func (r *rig) Tokens() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tokens)
}

// Refused is how many connections the auth service has refused under label, of every credential
// kind, read from its decision counter (broker_nats_callout_decisions_total): label is one of
// natscallout's reasons, such as no_credential (a client that presented neither a service's user
// and password nor a session's token), service_token_not_verified (the Verifier's error),
// service_not_listed, token_not_live, token_too_long, or a held daemon's no_exchange_entry,
// limited_member, project_not_visible and the rest. The service counts a decision as it answers
// it, so a test that has just seen a refusal waits for its count. It may run off the test's
// goroutine, so a counter line it cannot read is reported with Errorf, never FailNow.
func (r *rig) Refused(t testing.TB, label string) int {
	t.Helper()
	total := 0
	for line := range strings.SplitSeq(string(r.registry.Text("broker_nats_callout_decisions_total")), "\n") {
		if !strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || !strings.Contains(line, `outcome="refused",reason="`+label+`"}`) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		if err != nil {
			t.Errorf("testnatscallout: a decision counter line %q: %v", line, err)
			continue
		}
		total += n
	}
	return total
}
