//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

// TestMain gives cmdtest ownership of the calloutd binary and its cleanup.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// isolationService is one listed service, with the token of its own test account and a reply
// prefix its grant subscribes. The entry decides the CONNECT user, including stepdown's own.
type isolationService struct {
	entry config.NATSService
	token string
	inbox string
	// reply is an exact subscribed subject when the grant has no wildcard inbox (the probe).
	reply string
}

// isolationStatic is a static user's seed and its allow lists. StaticUser cannot render denies,
// so these users conservatively hold the grants without their denies: refusing the revisions
// requests under these wider grants also proves their refusal with the denies installed.
type isolationStatic struct {
	name, seed, inbox string
	reply             string
	user              testnats.StaticUser
}

// staticIdentity makes an nkey user beside the callout with grant's allow lists.
func staticIdentity(t *testing.T, name, inbox string, grant natsgrant.Permissions) isolationStatic {
	t.Helper()
	seed, public := testnats.User(t)
	reply := ""
	if !slices.Contains(grant.Subscribe, inbox+".>") && !slices.Contains(grant.Subscribe, ">") {
		reply = grant.Subscribe[0]
	}
	return isolationStatic{name: name, seed: seed, inbox: inbox, reply: reply,
		user: testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe}}
}

// isolationHub is a three-member hub whose service clients go through the real calloutd process.
// Its admin and the clients a test watches all connect to member zero, so a flush orders their
// observations on that server, not on another member's route.
type isolationHub struct {
	*hub
	adminConn *nats.Conn
	adminUser isolationStatic
}

// isolationBinary builds calloutd from the Envoy module's root, also under Bazel's runfiles.
func isolationBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: testcheckout.In(t, "../.."), Target: "./internal/testnats/cmd/calloutd"})
}

// startIsolationHub starts a hub of its own, writes calloutd's seeds and service tokens, and
// waits for its ready line. Every directory and process belongs to this test alone.
func startIsolationHub(t *testing.T, binary string, services []isolationService, static ...isolationStatic) *isolationHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	keysDir, tokensDir := t.TempDir(), t.TempDir()
	require.NoError(t, keys.WriteSeeds(keysDir))
	admin := staticIdentity(t, "admin", natsgrant.ReplyRoot+".isolation-admin", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})
	users := []testnats.StaticUser{admin.user}
	for _, identity := range static {
		users = append(users, identity.user)
	}
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys, users...)
	var entries []string
	for _, service := range services {
		entries = append(entries, service.entry.Text)
		require.NoError(t, os.WriteFile(filepath.Join(tokensDir, service.entry.Account.Address), []byte(service.token+"\n"), 0o600))
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", cluster.Servers[0].URL(),
		"-services", strings.Join(entries, " "), "-service-tokens", tokensDir))
	process.WaitForOutput(t, "calloutd: ready")
	conn, _ := connectIsolationStatic(t, cluster.Servers[0].URL(), admin)
	js := isolationJetStream(t, conn)
	return &isolationHub{hub: &hub{cluster: cluster, js: js, api: conn, admin: js}, adminConn: conn, adminUser: admin}
}

// applied applies as the admin and waits for the declared copies through authorized clients.
// hub.applied's routing probe connects anonymously, which a callout hub intentionally refuses.
func (h *isolationHub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	require.NoError(t, err)
	h.settle(t, stores)
	return changes
}

// settle waits for each stream's and consumer's copies through the admin's authorized connection.
func (h *isolationHub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
		}
	}
}

// isolationJetStream opens the legacy API with the shared test deadline rather than its default.
func isolationJetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

// isolationErrors records the server's asynchronous errors without dropping one. Each identity
// sends one request at a time, so one refused publish has exactly one error to read.
func isolationErrors() (chan error, nats.Option) {
	errs := make(chan error, 32)
	return errs, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })
}

// connectIsolationStatic connects once as a static user, with the name and cleanup a test owns.
func connectIsolationStatic(t *testing.T, url string, identity isolationStatic) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, identity.seed, nats.Name(t.Name()+"/"+identity.name),
		nats.CustomInboxPrefix(identity.inbox), handler)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// connect connects as this listed service, using the CONNECT user its parsed entry asks for.
func (s isolationService) connect(t *testing.T, url string) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, "", nats.Name(t.Name()+"/"+string(s.entry.Kind)),
		nats.UserInfo(s.entry.User(), s.token), nats.CustomInboxPrefix(s.inbox), handler)
	require.NoError(t, err, "admit %s as CONNECT user %s", s.entry.Text, s.entry.User())
	t.Cleanup(conn.Close)
	return conn, errs
}

// serviceOfKind writes one widest valid entry of kind, and fails for an unhandled kind. This
// switch supplies entry syntax and inboxes only; the grants themselves come from calloutd.
func serviceOfKind(t *testing.T, kind config.NATSServiceKind) isolationService {
	t.Helper()
	machine, scope, inbox := "-", "*", "_INBOX"
	reply := ""
	switch kind {
	case config.NATSDispatch, config.NATSListener, config.NATSWebhookListener:
		machine = "isolation-" + string(kind)
	case config.NATSEdgeListener:
		machine, scope = "isolation-edge", "PRIV"
		inbox = natsgrant.EdgeInboxPrefix(machine)
	case config.NATSDaemon:
	case config.NATSMeasure:
		inbox = natsgrant.MeasureInbox
	case config.NATSJSRead:
		inbox = natsgrant.JSReadInbox
	case config.NATSProofFrontier:
		scope, inbox = "PRIV", natsgrant.ProofFrontierInbox
	case config.NATSStepDown:
		inbox = natsgrant.StepDownInbox
	case config.NATSOSSVFind:
		inbox = natsgrant.OSSVFindInbox
	case config.NATSOSSVFindConsumers:
		inbox = natsgrant.OSSVFindConsumersInbox
	case config.NATSTopology:
		inbox = natsgrant.TopologyInbox
	case config.NATSOperator:
		inbox = natsgrant.OperatorInbox
	case config.NATSProbe:
		inbox = natsgrant.HoldProbe().Subscribe[0]
		reply = inbox
	default:
		t.Fatalf("no service entry and reply inbox for declared kind %q", kind)
	}
	account := "system:serviceaccount:envoy:isolation-" + string(kind)
	entries, err := config.ParseNATSServices(fmt.Sprintf("%s/%s/%s=%s", kind, machine, scope, account), boot.Settings{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	return isolationService{entry: entries[0], token: "test-token-" + string(kind), inbox: inbox, reply: reply}
}

// Applying as the listed topology service creates all four stores and the durable. Removing
// only the durable's creates from a static copy of the grant stops the same Apply at that publish.
func TestApplyUnderTheTopologyGrantAloneSucceeds(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	service := serviceOfKind(t, config.NATSTopology)
	restricted := natsgrant.Topology()
	createPrefix := "$JS.API.CONSUMER.CREATE." + topology.CIRevisionsStream + "." + topology.DispatchCIRevisionsDurable
	before := len(restricted.Publish)
	restricted.Publish = slices.DeleteFunc(restricted.Publish, func(subject string) bool {
		return subject == createPrefix || strings.HasPrefix(subject, createPrefix+".")
	})
	require.Equal(t, 2, before-len(restricted.Publish), "remove both declared consumer-create entries and no other call")
	control := staticIdentity(t, "topology-without-consumer-create", natsgrant.TopologyInbox, restricted)
	h := startIsolationHub(t, binary, []isolationService{service}, control)
	conn, _ := service.connect(t, h.cluster.Servers[0].URL())
	changes, err := reconcile.Apply(testwait.Context(t), conn, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Change{
		{Stream: topology.CIRevisionsStream},
		{Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable},
		{Stream: "KV_" + topology.ListenerStateBucket},
		{Stream: topology.MeasureStream},
		{Stream: "KV_legion_tasks"},
	}, changes)
	h.settle(t, topology.Declared())
	differences, owed, err := reconcile.Check(testwait.Context(t), conn, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, differences)
	require.Empty(t, owed)

	// Leave every stream in place and only the durable absent, so the control must reach its
	// consumer create rather than fail on a stream request or on an unreadable inbox.
	require.NoError(t, h.admin.DeleteConsumer(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t))))
	// The durable's leader answered the delete once it applied the removal; Apply's read of the
	// durable is Apply's own, which no member answers until the meta leader has applied it too.
	h.cluster.AwaitMetaApplied(t)
	limited, errs := connectIsolationStatic(t, h.cluster.Servers[0].URL(), control)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := reconcile.Apply(ctx, limited, topology.Declared(), reconcile.FixedNames)
		returned <- err
	}()
	create := revisionsRequests(t, 1)[0].subject
	testwait.Until(t, "Apply's consumer-create permissions violation", func() (string, bool) {
		select {
		case err := <-errs:
			requirePublishRefusal(t, err, create)
			return err.Error(), true
		case err := <-returned:
			t.Fatalf("Apply without the durable's CONSUMER.CREATE returned before a permissions violation: %v", err)
		default:
		}
		return "Apply has not received its consumer-create refusal", false
	})
	cancel()
	require.Error(t, testwait.Receive(t, "the refused Apply to return", returned))
	_, err = h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrConsumerNotFound)
}

// isolationRequest is a valid request on the revisions stream. A refused publish must name its
// complete subject, not merely a JetStream error or the expiry of the request's wait.
type isolationRequest struct {
	name, subject string
	body          []byte
}

// revisionsRequests constructs five fixed-mode requests on Dispatch's durable
// (durableRequests), all answerable once sequence is stored.
func revisionsRequests(t *testing.T, sequence uint64) []isolationRequest {
	t.Helper()
	return durableRequests(t, topology.DispatchCIRevisionsDurable, sequence)
}

// durableRequests constructs five requests on durable, a pull durable of the revisions stream with
// the declared consumer's config: its create, a pull from it, a direct get and a stored-message get
// of sequence, and its delete, last, so that a delete served by mistake leaves the requests before
// it their durable. Each is answerable while durable exists and sequence is stored: the create
// names the existing durable with its own config, which the server answers as a create that
// changes nothing.
func durableRequests(t *testing.T, durable string, sequence uint64) []isolationRequest {
	t.Helper()
	consumer := revisionsRow(t).Consumers[0].Config
	consumer.Durable = durable
	body, err := json.Marshal(struct {
		Stream string              `json:"stream_name"`
		Config nats.ConsumerConfig `json:"config"`
	}{topology.CIRevisionsStream, consumer})
	require.NoError(t, err)
	get := fmt.Appendf(nil, `{"seq":%d}`, sequence)
	return []isolationRequest{
		{"consumer create", "$JS.API.CONSUMER.CREATE." + topology.CIRevisionsStream + "." + durable + "." + consumer.FilterSubject, body},
		{"durable pull", "$JS.API.CONSUMER.MSG.NEXT." + topology.CIRevisionsStream + "." + durable, []byte(`{"batch":1}`)},
		{"direct get", "$JS.API.DIRECT.GET." + topology.CIRevisionsStream, get},
		{"stored-message get", "$JS.API.STREAM.MSG.GET." + topology.CIRevisionsStream, get},
		{"consumer delete", "$JS.API.CONSUMER.DELETE." + topology.CIRevisionsStream + "." + durable, nil},
	}
}

// requestNamed is the request of requests named name, and fails t when none is.
func requestNamed(t *testing.T, requests []isolationRequest, name string) isolationRequest {
	t.Helper()
	i := slices.IndexFunc(requests, func(request isolationRequest) bool { return request.name == name })
	require.NotEqual(t, -1, i, "no request named %q", name)
	return requests[i]
}

// freshDurableName is a fresh name of Dispatch's durable as the fresh consumer-name mode's creator
// spells one: topology.DispatchCIRevisionsDurable, "~" and a nuid.
func freshDurableName() string {
	return topology.DispatchCIRevisionsDurable + "~" + nuid.Next()
}

// acknowledgement is the acknowledgement of delivered, a revision that durable delivered: "+ACK"
// published to the $JS.ACK subject the server delivered it with.
func acknowledgement(t *testing.T, durable string, delivered *nats.Msg) isolationRequest {
	t.Helper()
	prefix := "$JS.ACK." + topology.CIRevisionsStream + "." + durable + "."
	require.True(t, strings.HasPrefix(delivered.Reply, prefix), "revision delivered with reply %q, want one under %s", delivered.Reply, prefix)
	return isolationRequest{"acknowledgement", delivered.Reply, []byte("+ACK")}
}

// requirePublishRefusal accepts only nats-server's permission error for this exact publish.
func requirePublishRefusal(t *testing.T, err error, subject string) {
	t.Helper()
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.Contains(t, err.Error(), `Permissions Violation for Publish to "`+subject+`"`)
}

// sendIsolationRequest subscribes a reply subject before publishing the request. An empty reply
// uses the connection's configured inbox prefix; an exact reply serves a grant without an inbox,
// the session's relay and the hold probe's one subject, without widening its subscription.
func sendIsolationRequest(t *testing.T, conn *nats.Conn, request isolationRequest, reply string) <-chan *nats.Msg {
	t.Helper()
	replies := make(chan *nats.Msg, 32)
	if reply == "" {
		reply = conn.NewInbox()
	}
	sub, err := conn.ChanSubscribe(reply, replies)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	require.NoError(t, conn.PublishRequest(request.subject, reply, request.body))
	return replies
}

// requireIsolationRefusal races the server's error handler against an actual reply. An accepted
// request, even one answered with a JetStream error, fails immediately instead of reading as a
// refusal. A timeout can end the test's wait but can never satisfy the assertion.
func requireIsolationRefusal(t *testing.T, conn *nats.Conn, errs <-chan error, request isolationRequest, reply string) {
	t.Helper()
	replies := sendIsolationRequest(t, conn, request, reply)
	testwait.Until(t, "permission refusal of "+request.subject, func() (string, bool) {
		select {
		case err := <-errs:
			requirePublishRefusal(t, err, request.subject)
			return err.Error(), true
		case msg := <-replies:
			t.Fatalf("%s was served instead of refused for publish: headers %v, body %s", request.subject, msg.Header, msg.Data)
		default:
		}
		return "neither a permission error nor a reply", false
	})
}

// requireAnswered runs call, a request the client's grant serves, on a goroutine of its own and
// requires it to return no error. A refused publish gets no answer, so a refused call would wait
// out its own bound: an asynchronous error reaching errs first, the server's permissions
// violation among them, fails t at once, naming what. call calls no method of t.
func requireAnswered(t *testing.T, errs <-chan error, what string, call func() error) {
	t.Helper()
	returned := make(chan error, 1)
	go func() { returned <- call() }()
	testwait.Until(t, "an answer to "+what, func() (string, bool) {
		select {
		case err := <-returned:
			require.NoError(t, err, what)
			return "answered", true
		case err := <-errs:
			t.Fatalf("%s drew an asynchronous error instead of its answer: %v", what, err)
		default:
		}
		return "neither an answer nor an asynchronous error", false
	})
}

// Every service kind is exercised through calloutd, plus the session and static host grants, in
// fixed consumer-name mode and then on a fresh name of Dispatch's durable.
//
// In the fixed mode every identity is refused five requests: a create of Dispatch's durable, a
// pull from it, a direct get, a stored-message get and a delete of it. The topology service may
// create its declared durable (TestApplyUnderTheTopologyGrantAloneSucceeds), so it is probed for
// the delete alone, which it is refused. Dispatch's grant binds, pulls and acknowledges that
// durable for its reader of the revisions (natsgrant.Dispatch), so Dispatch is probed for the
// create, both gets and the delete, each refused; its bind, pull and acknowledgement are served
// through calloutd, as the production grant gives them, on the reader's own inbox prefix
// (natsgrant.DispatchCIRevisionsInbox). The held operator is excluded because calloutd reads no
// hold row and therefore answers its listed operator with the released grant
// (natsgrant.OperatorPhase), which is exercised here instead; the held grant's consumer delete is
// the one exception kept. The admin then shows each request served: the creates and reads first,
// its pull leaving the revision delivered and unacknowledged. Dispatch then binds the durable
// without creating it, pulls a second revision, since the admin's pull still holds the first, and
// acknowledges it, after which the stream drops the second, which no consumer has yet to
// acknowledge. Once the first revision is shown still stored unacknowledged, the admin's delete is
// served, after which the stream drops that pending revision, since interest retention keeps a
// revision only for a consumer that has yet to acknowledge it.
//
// On a fresh name, dispatch-ci-revisions~<nuid>, every identity, the topology and dispatch kinds
// included, is refused the durable's create, a pull from it, an acknowledgement of a revision it
// delivered, its delete and both gets (requireFreshNameRefused). Every identity is refused because
// no grant at this head authorizes a generation of Dispatch's revisions durable: natsgrant.Dispatch
// names no fresh durable of ENVOY_CI_REVISIONS, and a generic Dispatch generation API alone would
// not change that. The change that brings that CI-revisions generation grant, if it merges after
// this test, replaces these rows with the served recorded-generation matrix, run through the
// production grant: the recorded generation creates, pulls and acknowledges its own fresh durable,
// and every other identity stays refused.
func TestNoServingGrantReadsTheRevisionsStream(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	var services []isolationService
	for _, kind := range declaredServiceKinds(t) {
		services = append(services, serviceOfKind(t, kind))
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	host := natsgrant.Host("isolation-host")
	statics := []isolationStatic{
		staticIdentity(t, "Session(ses_a)", session.Subscribe[0], session),
		staticIdentity(t, "Host", "_INBOX", host),
		staticIdentity(t, "ListenerHost", "_INBOX", natsgrant.ListenerHost("isolation-listener-host")),
		staticIdentity(t, "WebhookListenerHost", "_INBOX", natsgrant.WebhookListenerHost("isolation-webhook-host")),
	}
	h := startIsolationHub(t, binary, services, statics...)
	// The production row deliberately disables direct gets. Apply a copy with them enabled so
	// the direct request is answerable, and only the identity's grant causes its refusal.
	stores := topology.Declared()
	stores[0] = withStream(stores[0], func(config *nats.StreamConfig) { config.AllowDirect = true })
	h.applied(t, stores)
	payload := []byte("a known private revision")
	ack, err := h.admin.Publish(revisionSubject(1), payload, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	requests := revisionsRequests(t, ack.Sequence)
	consumerDelete := requestNamed(t, requests, "consumer delete")
	pull := requestNamed(t, requests, "durable pull")
	dispatchRefused := slices.DeleteFunc(slices.Clone(requests), func(request isolationRequest) bool { return request.name == pull.name })

	t.Log("topology probed for its consumer delete alone: R5 allows its declared consumer create, which TestApplyUnderTheTopologyGrantAloneSucceeds tests")
	t.Log("dispatch probed for all but its durable pull: its grant binds, pulls and acknowledges the fixed durable, which the dispatch subtest below serves through calloutd")
	requireRefusedByEach(t, h.cluster.Servers[0].URL(), services, statics, requests,
		map[config.NATSServiceKind][]isolationRequest{config.NATSTopology: {consumerDelete}, config.NATSDispatch: dispatchRefused})
	t.Log("held operator omitted: calloutd reads no hold row; the operator row above uses the released grant")
	t.Run("admin serves all four requests", func(t *testing.T) {
		for _, request := range requests {
			if request.name == consumerDelete.name {
				continue // served below, once the revision is shown still stored unacknowledged
			}
			t.Run(request.name, func(t *testing.T) {
				reply := testwait.Receive(t, "admin's "+request.name+" answer", sendIsolationRequest(t, h.adminConn, request, ""))
				requireServed(t, request, reply, topology.DispatchCIRevisionsDurable, ack.Sequence, payload)
			})
		}
	})
	t.Run("dispatch binds, pulls and acknowledges its durable", func(t *testing.T) {
		// The listed dispatch service on the inbox prefix its reader of the revisions connects with
		// (cmd/dispatch's bus.WithInboxPrefix), which its grant subscribes.
		reader := serviceOfKind(t, config.NATSDispatch)
		reader.inbox = natsgrant.DispatchCIRevisionsInbox
		conn, errs := reader.connect(t, h.cluster.Servers[0].URL())
		js := isolationJetStream(t, conn)
		ctx := testwait.Context(t)
		subject, revision := revisionSubject(2), []byte("a second revision, which Dispatch reads")
		_, err := h.admin.Publish(subject, revision, nats.Context(ctx))
		require.NoError(t, err)
		// The admin's pull still holds the first revision unacknowledged, so Dispatch's pull
		// delivers the second.
		h.awaitDeliveries(t, topology.DispatchCIRevisionsDurable, 1, 1)
		var sub *nats.Subscription
		requireAnswered(t, errs, "Dispatch's bind of its durable", func() (err error) {
			// A bind names the durable's filter, the reader's subjects (cievidence.RevisionsSubjects).
			sub, err = js.PullSubscribe(topology.CIRevisionsSubjectPrefix+">", topology.DispatchCIRevisionsDurable,
				nats.Bind(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable))
			return err
		})
		var msgs []*nats.Msg
		requireAnswered(t, errs, "Dispatch's pull of its durable", func() (err error) {
			msgs, err = sub.Fetch(1, nats.Context(ctx))
			return err
		})
		require.Len(t, msgs, 1)
		require.Equal(t, subject, msgs[0].Subject)
		require.Equal(t, revision, msgs[0].Data)
		requireAnswered(t, errs, "Dispatch's acknowledgement of its revision", func() error { return msgs[0].AckSync(nats.Context(ctx)) })
		// The first revision stays the admin's, unacknowledged; nothing is left undelivered.
		h.awaitDeliveries(t, topology.DispatchCIRevisionsDurable, 1, 0)
	})
	t.Run("admin serves the consumer delete", func(t *testing.T) {
		state := h.awaitStored(t, 1)
		require.Equal(t, ack.Sequence, state.FirstSeq, "the known revision stays unacknowledged: no refused request acknowledged or deleted anything")
		reply := testwait.Receive(t, "admin's consumer delete answer", sendIsolationRequest(t, h.adminConn, consumerDelete, ""))
		requireServed(t, consumerDelete, reply, topology.DispatchCIRevisionsDurable, ack.Sequence, payload)
		h.awaitStored(t, 0)
	})
	t.Run("fresh durable", func(t *testing.T) { requireFreshNameRefused(t, h, services, statics) })
}

// requireRefusedByEach runs a subtest for each listed service and then each static user, which
// connects as that identity and requires each of its requests refused, each in a subtest of its
// own. An identity's requests are requests, except a listed kind that only names, whose requests
// are only[kind].
func requireRefusedByEach(t *testing.T, url string, services []isolationService, statics []isolationStatic, requests []isolationRequest, only map[config.NATSServiceKind][]isolationRequest) {
	t.Helper()
	for _, service := range services {
		probes := requests
		if narrowed, ok := only[service.entry.Kind]; ok {
			probes = narrowed
		}
		t.Run(string(service.entry.Kind), func(t *testing.T) {
			conn, errs := service.connect(t, url)
			for _, request := range probes {
				t.Run(request.name, func(t *testing.T) { requireIsolationRefusal(t, conn, errs, request, service.reply) })
			}
		})
	}
	for _, identity := range statics {
		t.Run(identity.name, func(t *testing.T) {
			conn, errs := connectIsolationStatic(t, url, identity)
			for _, request := range requests {
				t.Run(request.name, func(t *testing.T) { requireIsolationRefusal(t, conn, errs, request, identity.reply) })
			}
		})
	}
}

// requireServed requires reply to be the served answer to request: a create's answer with the
// config of durable, the revision payload that a pull delivers or a direct get returns, the stored
// message at sequence with payload that a stored-message get returns, an acknowledgement's empty
// answer, and a delete's success. No answer carries a status or a JetStream error.
func requireServed(t *testing.T, request isolationRequest, reply *nats.Msg, durable string, sequence uint64, payload []byte) {
	t.Helper()
	require.Empty(t, reply.Header.Get("Status"), "admin's %s failed: %s", request.name, reply.Data)
	switch request.name {
	case "consumer create":
		var answer struct {
			Error  json.RawMessage     `json:"error"`
			Config nats.ConsumerConfig `json:"config"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &answer))
		require.Empty(t, answer.Error, "%s", reply.Data)
		require.Equal(t, durable, answer.Config.Durable)
	case "durable pull", "direct get":
		require.Equal(t, payload, reply.Data)
	case "stored-message get":
		var answer struct {
			Error   json.RawMessage `json:"error"`
			Message struct {
				Sequence uint64 `json:"seq"`
				Data     []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &answer))
		require.Empty(t, answer.Error, "%s", reply.Data)
		require.Equal(t, sequence, answer.Message.Sequence)
		require.Equal(t, payload, answer.Message.Data)
	case "acknowledgement":
		require.Empty(t, reply.Data)
	case "consumer delete":
		var answer struct {
			Error   json.RawMessage `json:"error"`
			Success bool            `json:"success"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &answer))
		require.Empty(t, answer.Error, "%s", reply.Data)
		require.True(t, answer.Success, "%s", reply.Data)
	default:
		t.Fatalf("no served answer is known for request %q", request.name)
	}
}

// requireFreshNameRefused makes a fresh name of Dispatch's durable with the declared consumer's
// config, publishes three revisions, and requires every listed service and static user refused six
// requests: the durable's create, a pull from it, an acknowledgement of a revision it delivered,
// a direct get and a stored-message get of the third revision, and its delete. First the admin
// shows each request served on the state the refusals then find: the create of the existing
// durable, a pull of the first revision and that delivery's acknowledgement, which takes it off
// the durable's unacknowledged deliveries, and both gets. It shows the delete on a spare durable
// of the same config, since a delete leaves nothing to refuse. The admin's second pull then holds
// the second revision delivered and unacknowledged, whose acknowledgement the refusals publish,
// and leaves the third revision undelivered, which a pull served by mistake would deliver.
func requireFreshNameRefused(t *testing.T, h *isolationHub, services []isolationService, statics []isolationStatic) {
	t.Helper()
	fresh, spare := freshDurableName(), freshDurableName()
	for _, durable := range []string{fresh, spare} {
		made := revisionsRow(t).Consumers[0].Config
		made.Durable = durable
		_, err := h.admin.AddConsumer(topology.CIRevisionsStream, &made, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		testnats.AwaitConsumerCopies(t, h.admin, topology.CIRevisionsStream, durable, made.Replicas)
	}
	var payloads [][]byte
	var sequences []uint64
	for n := 1; n <= 3; n++ {
		payload := fmt.Appendf(nil, "a known private revision %d", n)
		ack, err := h.admin.Publish(revisionSubject(n), payload, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		payloads, sequences = append(payloads, payload), append(sequences, ack.Sequence)
	}
	requests := durableRequests(t, fresh, sequences[2])
	pull := requestNamed(t, requests, "durable pull")
	admin := func(t *testing.T, request isolationRequest) *nats.Msg {
		t.Helper()
		return testwait.Receive(t, "admin's "+request.name+" answer", sendIsolationRequest(t, h.adminConn, request, ""))
	}
	if !t.Run("admin serves all six requests", func(t *testing.T) {
		t.Run("consumer create", func(t *testing.T) {
			create := requestNamed(t, requests, "consumer create")
			requireServed(t, create, admin(t, create), fresh, 0, nil)
		})
		var delivered *nats.Msg
		t.Run("durable pull", func(t *testing.T) {
			delivered = admin(t, pull)
			requireServed(t, pull, delivered, fresh, sequences[0], payloads[0])
		})
		t.Run("acknowledgement", func(t *testing.T) {
			require.NotNil(t, delivered, "the admin's pull delivered no revision to acknowledge")
			h.awaitDeliveries(t, fresh, 1, 2)
			ack := acknowledgement(t, fresh, delivered)
			requireServed(t, ack, admin(t, ack), fresh, 0, nil)
			h.awaitDeliveries(t, fresh, 0, 2)
		})
		for _, name := range []string{"direct get", "stored-message get"} {
			t.Run(name, func(t *testing.T) {
				get := requestNamed(t, requests, name)
				requireServed(t, get, admin(t, get), fresh, sequences[2], payloads[2])
			})
		}
		t.Run("consumer delete", func(t *testing.T) {
			remove := requestNamed(t, durableRequests(t, spare, sequences[2]), "consumer delete")
			requireServed(t, remove, admin(t, remove), spare, 0, nil)
			// The spare's leader answered the delete once it applied the removal, and no member
			// answers this read until the meta leader has applied it too.
			h.cluster.AwaitMetaApplied(t)
			_, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, spare, nats.Context(testwait.Context(t)))
			require.ErrorIs(t, err, nats.ErrConsumerNotFound)
		})
	}) {
		t.Fatal("a request the admin was not served would read as refused below")
	}
	held := admin(t, pull)
	require.Equal(t, payloads[1], held.Data)
	requests = slices.Insert(requests, len(requests)-1, acknowledgement(t, fresh, held))
	h.awaitDeliveries(t, fresh, 1, 1)

	requireRefusedByEach(t, h.cluster.Servers[0].URL(), services, statics, requests, nil)
	info, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, fresh, nats.Context(testwait.Context(t)))
	require.NoError(t, err, "no refused delete removed the fresh durable")
	require.Equal(t, 1, info.NumAckPending, "unacknowledged deliveries: an acknowledgement served by mistake leaves none, a pull another")
	require.EqualValues(t, 1, info.NumPending, "undelivered revisions: a pull served by mistake delivers the third")
}

// awaitDeliveries waits until durable has unacknowledged deliveries awaiting acknowledgement and
// undelivered revisions not yet delivered.
func (h *isolationHub) awaitDeliveries(t *testing.T, durable string, unacknowledged int, undelivered uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to hold %d unacknowledged deliveries and %d undelivered revisions", durable, unacknowledged, undelivered), func() (string, bool) {
		info, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, durable, nats.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d unacknowledged, %d undelivered", info.NumAckPending, info.NumPending),
			info.NumAckPending == unacknowledged && info.NumPending == undelivered
	})
}

// declaredServiceKinds reads all NATSServiceKind constants from config's source, including typed
// constants, literal conversions and constants inferred from a switch or composite literal. Like
// natscallout's declaredValues (internal/cipher/natscallout/publishers_test.go), it type-checks
// source against import export data and refuses a runtime conversion outside the parser, so a new
// kind cannot silently escape this test.
func declaredServiceKinds(t *testing.T) []config.NATSServiceKind {
	t.Helper()
	const path = "github.com/sjawhar/envoy/internal/cipher/config"
	list := exec.CommandContext(testwait.Context(t), "go", "list", "-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export", path)
	list.Dir = testcheckout.In(t, "../..")
	var stderr strings.Builder
	list.Stderr = &stderr
	output, err := list.Output()
	require.NoError(t, err, "go list config's sources: %s", stderr.String())
	type listedPackage struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
	}
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		listed[pkg.ImportPath] = pkg
	}
	source, ok := listed[path]
	require.True(t, ok, "go list named no config package")
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range source.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(source.Dir, name), nil, 0)
		require.NoError(t, err)
		files = append(files, file)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	check := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		pkg, ok := listed[path]
		if !ok || pkg.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(pkg.Export)
	})}
	checked, err := check.Check(path, fset, files, info)
	require.NoError(t, err)
	typeObject := checked.Scope().Lookup("NATSServiceKind")
	require.NotNil(t, typeObject)
	valueType := typeObject.Type()
	seen := map[config.NATSServiceKind]bool{}
	for _, value := range info.Types {
		if value.Value != nil && types.Identical(value.Type, valueType) {
			require.Equal(t, constant.String, value.Value.Kind())
			seen[config.NATSServiceKind(constant.StringVal(value.Value))] = true
		}
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 || !info.Types[call.Fun].IsType() || !types.Identical(info.Types[call.Fun].Type, valueType) || info.Types[call.Args[0]].Value != nil {
					return true
				}
				site := "a declaration outside any function: " + types.ExprString(call)
				if fn, ok := decl.(*ast.FuncDecl); ok {
					site = fn.Name.Name + ": " + types.ExprString(call)
				}
				require.Equal(t, "parseNATSService: NATSServiceKind(parts[0])", site, "unreadable runtime service kind at %s", fset.Position(call.Pos()))
				return true
			})
		}
	}
	require.NotEmpty(t, seen)
	return slices.Sorted(maps.Keys(seen))
}

// A listener's shared _INBOX subscription sees none of a pull answered under ReplyRoot, but it
// sees every revision when the reader uses the shared _INBOX prefix instead.
func TestAPullOnItsOwnInboxReachesNoSharedInboxSubscriber(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	listener := serviceOfKind(t, config.NATSListener)
	h := startIsolationHub(t, binary, []isolationService{listener})
	h.applied(t, topology.Declared())
	observer, _ := listener.connect(t, h.cluster.Servers[0].URL())
	shared, err := observer.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, observer.FlushWithContext(testnats.Context(t)))
	for _, row := range []struct {
		name, prefix string
		shared       int
	}{
		{"own reply root", natsgrant.ReplyRoot + ".isolation-reader", 0},
		// CustomInboxPrefix takes no trailing dot; nats.go adds it before the inbox suffix.
		{"shared inbox control", "_INBOX", 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			readerUser := h.adminUser
			readerUser.inbox = row.prefix
			reader, _ := connectIsolationStatic(t, h.cluster.Servers[0].URL(), readerUser)
			for n := 1; n <= 10; n++ {
				_, err := h.admin.Publish(revisionSubject(n), fmt.Appendf(nil, "revision %d", n), nats.Context(testwait.Context(t)))
				require.NoError(t, err)
			}
			request := revisionsRequests(t, 1)[1]
			request.body = []byte(`{"batch":10}`)
			replies := sendIsolationRequest(t, reader, request, "")
			var received []string
			for range 10 {
				msg := testwait.Receive(t, "the reader's waiting pull of ten revisions", replies)
				require.Empty(t, msg.Header.Get("Status"), "%s", msg.Data)
				received = append(received, string(msg.Data))
				require.NoError(t, reader.Publish(msg.Reply, []byte("+ACK")))
			}
			want := make([]string, 10)
			for n := range 10 {
				want[n] = fmt.Sprintf("revision %d", n+1)
			}
			require.ElementsMatch(t, want, received)
			h.awaitStored(t, 0)
			// Each reply was already routed through member zero to the reader. This marker,
			// published afterwards on that same member, follows any copy to its shared subscriber.
			const marker = "_INBOX.isolation-marker"
			require.NoError(t, h.adminConn.Publish(marker, nil))
			var observed []string
			for {
				msg, err := shared.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				if msg.Subject == marker {
					break
				}
				observed = append(observed, string(msg.Data))
			}
			require.Len(t, observed, row.shared, "shared inbox subscriber received %v", observed)
			if row.shared != 0 {
				require.ElementsMatch(t, want, observed)
			}
		})
	}
}
