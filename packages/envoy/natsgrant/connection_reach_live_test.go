//go:build natslive

package natsgrant_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The projects of the test: PRIV, the private project the held daemon's exchange entry lists and
// whose key of the private projects bucket Dispatch writes, and OTHER, a private project no entry
// of the test is held to.
const (
	reachPrivate = "PRIV"
	reachOther   = "OTHER"
)

// reachPerson is the person the held daemon's exchange entry acts for. Dispatch answers that this
// person is a full member who sees PRIV.
const reachPerson = "ada@example.com"

// The accounts the test's services connect as, each listed once in the auth service's services
// (reachServices). The daemon held to PRIV connects as heldAccount (answers_test.go). The account
// reachOtherDaemonAccount is listed nowhere: it names the reply prefix of a daemon of another
// project, which no daemon of the test may reach.
const (
	reachAllProjectsAccount = "system:serviceaccount:legion-all:legion-daemon"
	reachOtherDaemonAccount = "system:serviceaccount:legion-other:legion-daemon"
	reachDispatchAccount    = "system:serviceaccount:example-reach:envoy-dispatch"
	reachListenerAccount    = "system:serviceaccount:example-reach:envoy-listener"
	reachWebhookAccount     = "system:serviceaccount:example-reach:envoy-webhook-listener"
	reachMeasureAccount     = "system:serviceaccount:example-reach:envoy-measure"
	reachJSReadAccount      = "system:serviceaccount:example-reach:legion-jsread"
	reachOperatorAccount    = "system:serviceaccount:example-reach:envoy-operator"
	reachProbeAccount       = "system:serviceaccount:example-reach:envoy-hold-probe"
	reachEdgeAccount        = "system:serviceaccount:example-reach:example-edge-listener"
)

// The machine ids of Dispatch's entry and of the two listeners' entries.
const (
	reachDispatchMachine = "reach-dispatch"
	reachListenerMachine = "reach-listener"
	reachWebhookMachine  = "reach-webhook"
)

// reachWait bounds a message, an answer or a violation the server is to send. reachRefusalWait is
// how long a call the server refuses is watched for an answer: the server answers a call it serves
// within milliseconds, and sends no answer to a call it refused.
const (
	reachWait        = 10 * time.Second
	reachRefusalWait = 3 * time.Second
	reachQuietWait   = 500 * time.Millisecond
)

// reachAPI begins the subject of every JetStream API call.
const reachAPI = "$JS.API."

// TestEachConnectionReceivesOnlyItsTokensProjects is check c-connection-reach: each connection the
// auth service admits reaches only what its entry's answer gives it. The hub is testnats.HubImage,
// the nats-server image the hub deploys, started with the callout configuration behind the real
// auth service (natscallout.Start, deciding with its own Decide and scopeGrant). The broker's
// answers are the test's: Introspect answers one session's token, ServiceToken verifies each
// service's platform token, Exchange gives heldAccount PRIV for reachPerson, and Access and
// MemberKind answer as Dispatch does that reachPerson is a full member who sees PRIV. A static
// admin makes the notification stream with every subject it carries in the public form and in the
// private form of every project, and stores a message for each consumer of PRIV's table
// (natsgrant.DaemonConsumers) and for each private consumer of OTHER's. Dispatch makes the bucket
// envoy_private_projects, writes PRIV's key and publishes a private event of PRIV, and the listener
// watches that key. One subtest for each kind of entry:
//
//   - A session receives its own delivery channel. The server refuses it every JetStream call and
//     every private subject.
//   - The static legion-daemon user connects by its seed without a callout, and its intake
//     creates a consumer with two filters, reads the stream and a stored message, pulls and
//     acknowledges under the default inbox prefix without a permission violation.
//   - The daemon held to PRIV (daemon/-/-) creates, reads, pulls and acknowledges each consumer of
//     its table, on the public subjects and under private.PRIV., creates the probe of each Dispatch
//     consumer, deletes PRIV's obsolete Dispatch-server consumer, and receives replies under its
//     account's prefix (natsgrant.InboxPrefix). The server refuses it, each by name and with nothing
//     delivered: the delete of OTHER's obsolete Dispatch-server consumer, each consumer of OTHER's
//     table, a consumer of a name outside its table on a filter it holds, its own names on OTHER's
//     private filters and on private.OTHER.>, a create whose subject names no filter, the update,
//     the info, a pull and an acknowledgement of OTHER's Dispatch consumer, the stream's info, its
//     stored-message get and its direct get, a publish under private.OTHER., _INBOX.>, another
//     account's reply prefix, and OTHER's private exception lane.
//   - The daemon of every project (daemon/-/*), the measurement job, the JetStream reader, the
//     operator (the released phase, which the auth service answers with no hold view) and the
//     hold probe each get their answer.
//   - None of the session, the held daemon, the daemon of every project, the measurement job, the
//     JetStream reader and the operator can read a key of envoy_private_projects, watch it, write
//     it, read its stream's info with a subject filter, or receive the listener's watch of it,
//     while Dispatch writes PRIV's key and the listener's watch receives it (requireNoBucketReach).
//   - An edge listener's entry gets no connection.
//   - Dispatch's event and key are stored as it sent them. The listener and the webhook listener
//     each read Dispatch's event through a consumer, watch PRIV's key, subscribe PRIV's private
//     role lanes in both their queue groups and publish a private role forward; the webhook listener
//     publishes a private Slack event and a private GitHub event too. The server refuses both
//     listeners a publish of Dispatch's event, and the listener a publish of a private GitHub event.
//
// CI's envoy-go (natslive) step runs this test; it needs docker.
func TestEachConnectionReceivesOnlyItsTokensProjects(t *testing.T) {
	h := startReachHub(t)

	t.Run("the static legion-daemon keeps its seed connection and intake", h.staticDaemonRow)
	t.Run("a session receives its own delivery channel and is refused every JetStream call and private subject", h.sessionRow)
	t.Run("a daemon held to PRIV opens its table and is refused every other consumer, stream read and reply", h.heldDaemonRow)
	t.Run("a daemon of every project gets its answer", h.allProjectsDaemonRow)
	t.Run("the measurement job gets its answer", h.streamReaderRow(reachMeasureAccount, natsgrant.MeasureInbox, "the measurement job"))
	t.Run("the JetStream reader gets its answer", h.streamReaderRow(reachJSReadAccount, natsgrant.JSReadInbox, "the JetStream reader"))
	t.Run("the operator gets its answer of the released phase", h.streamReaderRow(reachOperatorAccount, natsgrant.OperatorInbox, "the operator"))
	t.Run("the hold probe gets its answer", h.holdProbeRow)
	t.Run("an edge listener's entry is refused, and the hub refuses its connection", h.edgeListenerRow)
	t.Run("Dispatch publishes PRIV's private event and writes PRIV's key", h.dispatchRow)
	t.Run("the listener reads, watches and forwards PRIV's private subjects and is refused Dispatch's and GitHub's", h.listenerRow)
	t.Run("the webhook listener reads, watches and forwards PRIV's private subjects and is refused Dispatch's", h.webhookListenerRow)
}

// reachHub is the hub of the test and what its subtests share: the server's URL, the static admin,
// the session, each service's platform token by account, the messages stored on the notification
// stream, Dispatch's connection and its handle on the private projects bucket, and the listener's
// connection with its watch of PRIV's key.
type reachHub struct {
	url                   string
	admin                 *reachClient
	adminJS               jetstream.JetStream
	session               *reachSession
	tokens                map[string]string
	daemonSeed, daemonKey string
	monitorURL            string
	serverLog             func(context.Context) (string, error)
	// stored is every message stored on the notification stream, in the order it was stored.
	stored []reachStored

	dispatch   *reachClient
	dispatchKV jetstream.KeyValue
	// dispatchEvent is Dispatch's private event of PRIV, stored at dispatchSeq.
	dispatchEvent reachStored
	dispatchSeq   uint64
	// lastKey is the value Dispatch last wrote to PRIV's key.
	lastKey string

	listener      *reachClient
	listenerWatch reachWatch
	// watchSubject is the subject the listener's watch of PRIV's key is delivered on.
	watchSubject string
}

// reachStored is one message stored on the notification stream.
type reachStored struct{ subject, body string }

// startReachHub starts the hub behind the auth service, makes the notification stream and stores
// its messages, and has Dispatch make the private projects bucket, write PRIV's key and publish
// PRIV's private event, and the listener watch that key.
func startReachHub(t *testing.T) *reachHub {
	t.Helper()
	h := &reachHub{session: newReachSession(t, "ses_reach"), tokens: map[string]string{}}
	expiry := time.Now().Add(time.Hour)
	for _, account := range []string{
		heldAccount, reachAllProjectsAccount, reachDispatchAccount, reachListenerAccount, reachWebhookAccount,
		reachMeasureAccount, reachJSReadAccount, reachOperatorAccount, reachProbeAccount, reachEdgeAccount,
	} {
		h.tokens[account] = unsignedPlatformToken(account, expiry)
	}

	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	h.daemonSeed, h.daemonKey = testnats.User(t)
	daemon := natsgrant.Daemon()
	h.url, h.monitorURL, h.serverLog = startReachServer(t, keys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: h.daemonKey, Publish: daemon.Publish, Subscribe: daemon.Subscribe},
	)
	startReachService(t, h.url, keys, reachServices(), natscallout.Deps{
		Introspect:   introspectReachSession(h.session),
		ServiceToken: verifyPlatformTokens(slices.Collect(maps.Values(h.tokens))...),
		// As the broker's exchange list answers it (identity.Registry.MappedForAccount): the person the
		// account's entry acts for, whom the auth service asks Dispatch about, and its projects.
		Exchange: func(account string) (string, []string, bool) {
			if account == heldAccount {
				return reachPerson, []string{reachPrivate}, true
			}
			return "", nil, false
		},
		Access: reachDispatchAccess,
		MemberKind: func(_ context.Context, person string) (string, time.Time, error) {
			if person == reachPerson {
				return projectaccess.MemberFull, time.Now(), nil
			}
			return projectaccess.MemberNone, time.Now(), nil
		},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})

	adminConn, _ := grantedConnection(t, h.url, adminSeed)
	h.admin = &reachClient{who: "the static admin", conn: adminConn}
	h.adminJS = newReachJetStream(t, h.admin)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// The stream carries every subject the notification stream carries, in the public form and in
	// the private form of every project (bus.StreamCarriedSubjects). It allows direct gets, so a
	// direct get the server served would be answered.
	if _, err := h.adminJS.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage, AllowDirect: true,
	}); err != nil {
		t.Fatalf("create %s: %v", bus.Stream, err)
	}
	for _, c := range daemonTable(t, reachPrivate) {
		h.store(t, ctx, sampleOf(t, c), reachPrivate+"'s message for "+c.Name)
	}
	for _, c := range daemonTable(t, reachOther) {
		if c.Private {
			h.store(t, ctx, sampleOf(t, c), reachOther+"'s message for "+c.Name)
		}
	}

	h.dispatch = connectReachService(t, h.url, "Dispatch", h.tokens[reachDispatchAccount])
	dispatchJS := newReachJetStream(t, h.dispatch)
	var err error
	if h.dispatchKV, err = dispatchJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.PrivateProjectsBucket}); err != nil {
		t.Fatalf("Dispatch could not make the bucket %s: %v; the server reported %v", bus.PrivateProjectsBucket, err, h.dispatch.reported())
	}
	h.writeKey(t, "acme/priv")
	h.dispatchEvent = reachStored{
		subject: contracts.PrivateSubject(reachPrivate, contracts.DispatchIssueTopicPrefix+reachPrivate+"-1.updated"),
		body:    reachPrivate + "-1 updated, published by Dispatch",
	}
	ack, err := dispatchJS.Publish(ctx, h.dispatchEvent.subject, []byte(h.dispatchEvent.body))
	if err != nil {
		t.Fatalf("Dispatch could not publish %s: %v; the server reported %v", h.dispatchEvent.subject, err, h.dispatch.reported())
	}
	h.dispatchSeq = ack.Sequence
	h.stored = append(h.stored, h.dispatchEvent)

	h.listener = connectReachService(t, h.url, "the listener", h.tokens[reachListenerAccount])
	h.listenerWatch = watchPrivateProject(t, h.listener)
	h.listenerWatch.requireWatched(t, h.lastKey)
	h.watchSubject = watchDeliverSubject(t, ctx, h.adminJS)
	return h
}

// startReachServer retains the monitoring endpoint and log that StartImageWithCallout discards.
func startReachServer(t *testing.T, keys testnats.CalloutKeys, users ...testnats.StaticUser) (string, string, func(context.Context) (string, error)) {
	t.Helper()
	server, url := testnats.StartImageReady(t, testnats.HubImage, testnats.CalloutConfig(keys, users...), []string{"-js", "-m", "8222"})
	ctx, cancel := context.WithTimeout(t.Context(), reachWait)
	defer cancel()
	monitor, err := server.PortEndpoint(ctx, "8222/tcp", "http")
	if err != nil {
		t.Fatalf("the hub's monitoring endpoint: %v", err)
	}
	return url, monitor, func(ctx context.Context) (string, error) {
		logs, err := server.Logs(ctx)
		if err != nil {
			return "", err
		}
		defer logs.Close()
		raw, err := io.ReadAll(logs)
		return string(raw), err
	}
}

// reachServices are the services the auth service admits, in BROKER_NATS_SERVICES' form: one entry
// of each kind, the daemon in both scopes.
func reachServices() string {
	entry := func(kind config.NATSServiceKind, machineID, scope, account string) string {
		return string(kind) + "/" + machineID + "/" + scope + "=" + account
	}
	return strings.Join([]string{
		entry(config.NATSDaemon, "-", "-", heldAccount),
		entry(config.NATSDaemon, "-", "*", reachAllProjectsAccount),
		entry(config.NATSDispatch, reachDispatchMachine, "*", reachDispatchAccount),
		entry(config.NATSListener, reachListenerMachine, "*", reachListenerAccount),
		entry(config.NATSWebhookListener, reachWebhookMachine, "*", reachWebhookAccount),
		entry(config.NATSMeasure, "-", "*", reachMeasureAccount),
		entry(config.NATSJSRead, "-", "*", reachJSReadAccount),
		entry(config.NATSOperator, "-", "*", reachOperatorAccount),
		entry(config.NATSProbe, "-", "*", reachProbeAccount),
		entry(config.NATSEdgeListener, "edge-a", reachPrivate, reachEdgeAccount),
	}, " ")
}

// reachDispatchAccess is Dispatch's answer about project for person, as projectaccess.Client
// gives it: PRIV is a private project that reachPerson sees and nobody else does, asked now, and
// Dispatch holds no other project.
func reachDispatchAccess(_ context.Context, project, person string) (projectaccess.Answer, error) {
	asked := time.Now()
	if project != reachPrivate {
		return projectaccess.Answer{}, &projectaccess.ProjectNotFoundError{Project: project, AskedAt: asked}
	}
	return projectaccess.Answer{
		Project: project, Visibility: projectaccess.VisibilityPrivate, Person: person,
		Visible: person == reachPerson, AskedAt: asked,
	}, nil
}

// staticDaemonRow runs the intake calls of the daemon that still connects by seed.
func (h *reachHub) staticDaemonRow(t *testing.T) {
	// This new subscription has seen zero requests before the connect. The admin sees a copy
	// of each request on the same subject as the auth service without joining its queue.
	requests := h.admin.subscribe(t, natsserver.AuthCalloutSubject)
	conn, connectErr := testnats.ConnectSeed(t, h.url, h.daemonSeed, natsgo.Name("legion-daemon"))
	if conn != nil {
		t.Cleanup(conn.Close)
	}
	if _, err := requests.NextMsg(reachQuietWait); !errors.Is(err, natsgo.ErrTimeout) {
		if err == nil {
			t.Fatalf("the hub sent an auth callout request for legion-daemon, want none (connect error: %v)", connectErr)
		}
		t.Fatalf("watch for a legion-daemon auth callout request: %v", err)
	}
	if connectErr != nil {
		t.Fatalf("connect legion-daemon by seed: %v", connectErr)
	}

	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("read legion-daemon's connection ID: %v", err)
	}
	t.Cleanup(func() { h.requireNoPermissionViolation(t, cid) })
	ctx, cancel := context.WithTimeout(t.Context(), reachWait)
	defer cancel()
	h.requireStaticDaemonUser(t, ctx, cid)
	const inboxPrefix = "_INBOX."
	if inbox := conn.NewInbox(); !strings.HasPrefix(inbox, inboxPrefix) {
		t.Fatalf("legion-daemon's inbox is %q, want prefix %q", inbox, inboxPrefix)
	}

	daemon := &reachClient{who: "legion-daemon", conn: conn}
	js := newReachJetStream(t, daemon)
	dispatch := daemonTable(t, reachPrivate)[0]
	t.Cleanup(func() { h.deleteConsumer(t, dispatch.Name) })
	filters := []string{dispatch.Filter, "notifications.dispatch.document.PRIV.runbook-md.>"}
	consumer, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: dispatch.Name, FilterSubjects: filters, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("legion-daemon could not create %s with filter list %v: %v", dispatch.Name, filters, err)
	}
	before := consumer.CachedInfo()
	if before.Name != dispatch.Name || !slices.Equal(before.Config.FilterSubjects, filters) {
		t.Fatalf("legion-daemon created %s with filters %v, want %s with %v", before.Name, before.Config.FilterSubjects, dispatch.Name, filters)
	}
	if _, err := js.Stream(ctx, bus.Stream); err != nil {
		t.Fatalf("legion-daemon STREAM.INFO on %s: %v", bus.Stream, err)
	}

	// The stream also supports DIRECT.GET. Send STREAM.MSG.GET explicitly so this row tests
	// the grant today's daemon needs, not the direct get the library selects on such a stream.
	sample := h.stored[0]
	reply, err := conn.RequestWithContext(ctx, reachAPI+"STREAM.MSG.GET."+bus.Stream, lastBySubject(t, sample.subject))
	if err != nil {
		t.Fatalf("legion-daemon STREAM.MSG.GET on %s: %v", bus.Stream, err)
	}
	var stored struct {
		Error   *jetstream.APIError `json:"error"`
		Message struct {
			Subject string `json:"subject"`
			Seq     uint64 `json:"seq"`
			Data    []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &stored); err != nil || stored.Error != nil ||
		stored.Message.Subject != sample.subject || string(stored.Message.Data) != sample.body ||
		!strings.HasPrefix(reply.Subject, inboxPrefix) {
		t.Fatalf("legion-daemon STREAM.MSG.GET returned %q on %s for %s: %v", reply.Data, reply.Subject, sample.subject, err)
	}
	msg, err := consumer.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatalf("legion-daemon pull from %s: %v", dispatch.Name, err)
	}
	if msg.Subject() != sample.subject || string(msg.Data()) != sample.body {
		t.Fatalf("legion-daemon pulled %q on %s, want %q on %s", msg.Data(), msg.Subject(), sample.body, sample.subject)
	}
	if err := msg.DoubleAck(ctx); err != nil {
		t.Fatalf("legion-daemon acknowledgement of %s: %v", msg.Subject(), err)
	}
	after, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("read %s after legion-daemon's acknowledgement: %v", dispatch.Name, err)
	}
	if after.AckFloor.Consumer != before.AckFloor.Consumer+1 || after.AckFloor.Stream != stored.Message.Seq {
		t.Fatalf("legion-daemon's acknowledgement moved the floor from %+v to %+v, want one acknowledgement through stream sequence %d",
			before.AckFloor, after.AckFloor, stored.Message.Seq)
	}
}

func (h *reachHub) requireStaticDaemonUser(t *testing.T, ctx context.Context, cid uint64) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/connz?auth=true&cid=%d", h.monitorURL, cid), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("read the hub's /connz for legion-daemon: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the hub's /connz for legion-daemon: %s", resp.Status)
	}
	var connections natsserver.Connz
	if err := json.NewDecoder(resp.Body).Decode(&connections); err != nil {
		t.Fatalf("decode the hub's /connz for legion-daemon: %v", err)
	}
	if len(connections.Conns) != 1 || connections.Conns[0].Cid != cid || connections.Conns[0].AuthorizedUser != h.daemonKey {
		t.Fatalf("the hub's /connz for connection %d: want the static user %s, got %+v", cid, h.daemonKey, connections.Conns)
	}
}

func (h *reachHub) requireNoPermissionViolation(t *testing.T, cid uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), reachWait)
	defer cancel()
	log, err := h.serverLog(ctx)
	if err != nil {
		t.Errorf("read the hub's log for legion-daemon: %v", err)
		return
	}
	connection := fmt.Sprintf(" - cid:%d - ", cid)
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, connection) &&
			(strings.Contains(line, "Publish Violation") || strings.Contains(line, "Subscription Violation")) {
			t.Errorf("the hub logged a permissions violation for legion-daemon: %s", line)
		}
	}
}

// sessionRow: the session receives on its own delivery channel and on no private subject, and the
// server refuses it every JetStream call and a publish of a private subject. A JetStream call is
// sent with the session's delivery channel as its reply subject, so an answer to one the server
// served would reach the session.
func (h *reachHub) sessionRow(t *testing.T) {
	s := h.session
	client := connectReachSession(t, h.url, s)
	own := client.subscribe(t, bus.DeliverSubject(s.id))
	since := client.mark()
	private := client.subscribe(t, privateSubjects)
	publishCore(t, h.admin.conn, contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+"reach"), "a role message of "+reachPrivate)
	publishCore(t, h.admin.conn, bus.DeliverSubject(s.id), "for "+s.id)
	client.requireReceived(t, own, "for "+s.id, "session %s on its own delivery channel", s.id)
	client.requireNothing(t, time.Now().Add(reachQuietWait), private, "session %s on every private subject %s", s.id, privateSubjects)
	client.requireRefused(t, since, "subscription", privateSubjects)

	table := daemonTable(t, reachPrivate)
	consumer, ok := bus.SessionConsumerName(s.id)
	if !ok {
		t.Fatalf("session %s has no consumer name", s.id)
	}
	client.requireUnanswered(t, own,
		reachCall{subject: reachAPI + "INFO"},
		reachCall{subject: reachAPI + "STREAM.INFO." + bus.Stream, body: subjectsFilter(t, contracts.PrivateSubject(reachPrivate, ">"))},
		reachCall{subject: reachAPI + "STREAM.MSG.GET." + bus.Stream, body: lastBySubject(t, h.dispatchEvent.subject)},
		reachCall{subject: reachAPI + "DIRECT.GET." + bus.Stream + "." + h.dispatchEvent.subject},
		consumerCall(t, consumer, contracts.PrivateSubject(reachPrivate, ">"), "create", ""),
		reachCall{subject: heldInfo + table[0].Name},
		reachCall{subject: heldNext + table[0].Name, body: noWaitPull},
		reachCall{subject: contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+"reach"), body: []byte("a session's message on a private role lane")},
	)
	h.requireNoBucketReach(t, client, own)
}

// heldDaemonRow: the daemon held to PRIV opens its table and its probes and takes its replies under
// its account's prefix, and the server refuses it every other consumer, every read of the stream's
// stored messages, every other client's replies and OTHER's private subjects, as the test's
// comment lists them.
func (h *reachHub) heldDaemonRow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	daemon := connectReachDaemon(t, h.url, "the daemon held to "+reachPrivate, h.tokens[heldAccount])
	js := newReachJetStream(t, daemon)
	table, others := daemonTable(t, reachPrivate), daemonTable(t, reachOther)
	if len(table) != len(others) {
		t.Fatalf("%s's table has %d consumers and %s's %d", reachPrivate, len(table), reachOther, len(others))
	}

	// Its own replies, a JetStream answer among them, come under its account's prefix.
	inbox := daemon.conn.NewInbox()
	if prefix := natsgrant.InboxPrefix(heldAccount) + "."; !strings.HasPrefix(inbox, prefix) {
		t.Fatalf("the held daemon's inbox %s is not under its prefix %s", inbox, prefix)
	}
	replies := daemon.subscribe(t, inbox)

	for _, c := range table {
		h.requirePulled(t, ctx, daemon, js, c)
	}
	for _, c := range table {
		if c.Probe != "" {
			requireProbeCreated(t, ctx, daemon, c.Probe, c.Filter)
		}
	}
	if err := daemon.conn.PublishRequest(heldInfo+table[0].Name, inbox, nil); err != nil {
		t.Fatal(err)
	}
	msg, err := replies.NextMsg(reachWait)
	if err != nil {
		t.Fatalf("the held daemon received no answer to the info of %s on %s: %v; the server reported %v", table[0].Name, inbox, err, daemon.reported())
	}
	var info jetstream.ConsumerInfo
	if err := json.Unmarshal(msg.Data, &info); err != nil || info.Name != table[0].Name {
		t.Fatalf("the held daemon's answer on %s is not the info of %s: %q (%v)", inbox, table[0].Name, msg.Data, err)
	}

	// The cleanup can delete PRIV's obsolete durable but cannot delete OTHER's.
	makeEarlier := func(project string) []string {
		t.Helper()
		names := natsgrant.DaemonEarlierConsumers(project)
		for _, name := range names {
			if _, err := h.adminJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: name, FilterSubject: "notifications.dispatch.server.started",
			}); err != nil {
				t.Fatalf("the admin could not make %s: %v", name, err)
			}
			t.Cleanup(func() { h.deleteConsumer(t, name) })
		}
		return names
	}
	ownEarlier, otherEarlier := makeEarlier(reachPrivate), makeEarlier(reachOther)
	for _, name := range ownEarlier {
		if err := js.DeleteConsumer(ctx, bus.Stream, name); err != nil {
			t.Fatalf("the held daemon could not delete %s: %v; the server reported %v", name, err, daemon.reported())
		}
		if _, err := h.adminJS.Consumer(ctx, bus.Stream, name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("the admin found %s after the held daemon deleted it, or could not read it: %v", name, err)
		}
	}

	// The role lanes' exceptions of its project in both forms are delivered to it; OTHER's private
	// lane, every client's replies and another daemon's replies are not. Each refused subject is
	// published first, so it would have arrived before the served ones.
	exceptions := bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix
	public := daemon.subscribe(t, exceptions+">")
	own := daemon.subscribe(t, contracts.PrivateSubject(reachPrivate, exceptions+">"))
	since := daemon.mark()
	refusedLanes := []string{
		contracts.PrivateSubject(reachOther, exceptions+">"),
		natsgo.InboxPrefix + ">",
		natsgrant.InboxPrefix(reachOtherDaemonAccount) + ".>",
	}
	refusedSubs := make([]*natsgo.Subscription, len(refusedLanes))
	for i, subject := range refusedLanes {
		refusedSubs[i] = daemon.subscribe(t, subject)
	}
	publishCore(t, h.admin.conn, contracts.PrivateSubject(reachOther, exceptions+reachOther+".controller"), "OTHER's role exception")
	publishCore(t, h.admin.conn, natsgo.InboxPrefix+"listener.reply", "a listener's reply")
	publishCore(t, h.admin.conn, natsgrant.InboxPrefix(reachOtherDaemonAccount)+".reply", "the OTHER daemon's reply")
	publishCore(t, h.admin.conn, exceptions+reachPrivate+".controller", "PRIV's role exception")
	publishCore(t, h.admin.conn, contracts.PrivateSubject(reachPrivate, exceptions+reachPrivate+".controller"), "PRIV's private role exception")
	daemon.requireReceived(t, public, "PRIV's role exception", "the held daemon on the public role exceptions")
	daemon.requireReceived(t, own, "PRIV's private role exception", "the held daemon on PRIV's private role exceptions")
	deadline := time.Now().Add(reachQuietWait)
	for i, subject := range refusedLanes {
		daemon.requireNothing(t, deadline, refusedSubs[i], "the held daemon on %s", subject)
		daemon.requireRefused(t, since, "subscription", subject)
	}

	// Every consumer outside its table, every read of the stream's stored messages, and a publish
	// under private.OTHER., which the stream would store. Each create names its consumer and its
	// filter, and the server holds the body to them.
	var calls []reachCall
	for i, c := range others {
		calls = append(calls,
			consumerCall(t, c.Name, c.Filter, "create", ""),
			consumerCall(t, c.Name, table[i].Filter, "create", ""))
		if c.Private {
			calls = append(calls, consumerCall(t, table[i].Name, c.Filter, "create", ""))
		}
		if c.Probe != "" {
			calls = append(calls, probeCall(t, daemon.conn.NewInbox(), c.Probe, c.Filter))
		}
	}
	for _, name := range otherEarlier {
		calls = append(calls, reachCall{subject: heldDelete + name})
	}
	otherSample := sampleOf(t, others[slices.IndexFunc(others, func(c natsgrant.DaemonConsumer) bool { return c.Private })])
	daemon.requireUnanswered(t, replies, distinctCalls(slices.Concat(calls, []reachCall{
		consumerCall(t, table[0].Name, contracts.PrivateSubject(reachOther, ">"), "create", ""),
		consumerCall(t, table[0].Name, "", "create", ""),
		{subject: reachAPI + "CONSUMER.DURABLE.CREATE." + bus.Stream + "." + table[0].Name, body: consumerCall(t, table[0].Name, "", "create", "").body},
		{subject: reachAPI + "STREAM.INFO." + bus.Stream, body: subjectsFilter(t, contracts.PrivateSubject(reachOther, ">"))},
		{subject: reachAPI + "STREAM.MSG.GET." + bus.Stream, body: lastBySubject(t, otherSample)},
		{subject: reachAPI + "DIRECT.GET." + bus.Stream, body: lastBySubject(t, otherSample)},
		{subject: reachAPI + "DIRECT.GET." + bus.Stream + "." + otherSample},
		{subject: otherSample, body: []byte("published by the daemon held to " + reachPrivate)},
	}))...)
	for _, name := range otherEarlier {
		if _, err := h.adminJS.Consumer(ctx, bus.Stream, name); err != nil {
			t.Fatalf("the admin could not read %s after its refused delete: %v", name, err)
		}
	}
	for _, c := range others {
		if _, err := h.adminJS.Consumer(ctx, bus.Stream, c.Name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("after the held daemon's refused creates, %s's consumer %s is there, or unread: %v", reachOther, c.Name, err)
		}
	}

	// OTHER's Dispatch consumer, which the admin makes and pulls one message from: the held daemon
	// may not update it, read its info, pull from it or acknowledge its message.
	target := others[0]
	made, err := h.adminJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: target.Name, FilterSubject: target.Filter, AckPolicy: jetstream.AckExplicitPolicy, Description: "made by the admin",
	})
	if err != nil {
		t.Fatalf("the admin could not make %s: %v", target.Name, err)
	}
	t.Cleanup(func() { h.deleteConsumer(t, target.Name) })
	pulled, err := made.Fetch(1, jetstream.FetchMaxWait(reachWait))
	if err != nil {
		t.Fatalf("the admin's pull of %s: %v", target.Name, err)
	}
	var ackSubject string
	for msg := range pulled.Messages() {
		ackSubject = msg.Reply()
	}
	if err := pulled.Error(); err != nil || ackSubject == "" {
		t.Fatalf("the admin pulled no message of %s to acknowledge: %v", target.Name, err)
	}
	daemon.requireUnanswered(t, replies,
		consumerCall(t, target.Name, target.Filter, "update", "changed by the daemon held to "+reachPrivate),
		reachCall{subject: heldInfo + target.Name},
		reachCall{subject: heldNext + target.Name, body: noWaitPull},
		reachCall{subject: ackSubject, body: []byte("+ACK")},
	)
	after, err := made.Info(ctx)
	if err != nil {
		t.Fatalf("the admin's read of %s: %v", target.Name, err)
	}
	if after.Config.Description != "made by the admin" || after.Delivered.Consumer != 1 || after.NumAckPending != 1 {
		t.Fatalf("the held daemon's refused calls changed %s: description %q, %d delivered, %d awaiting an acknowledgement",
			target.Name, after.Config.Description, after.Delivered.Consumer, after.NumAckPending)
	}

	h.requireNoBucketReach(t, daemon, replies)
}

// allProjectsDaemonRow: the daemon of every project gets natsgrant.DaemonAnswer: the stream's info,
// a consumer of OTHER's table and OTHER's private exception lane, its replies under its account's
// prefix, and neither every client's replies nor the held daemon's.
func (h *reachHub) allProjectsDaemonRow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	daemon := connectReachDaemon(t, h.url, "the daemon of every project", h.tokens[reachAllProjectsAccount])
	js := newReachJetStream(t, daemon)
	if _, err := js.Stream(ctx, bus.Stream); err != nil {
		t.Fatalf("the daemon of every project could not read %s's info: %v; the server reported %v", bus.Stream, err, daemon.reported())
	}
	others := daemonTable(t, reachOther)
	c := others[slices.IndexFunc(others, func(c natsgrant.DaemonConsumer) bool { return c.Private })]
	t.Cleanup(func() { h.deleteConsumer(t, c.Name) })
	h.requirePulled(t, ctx, daemon, js, c)

	exceptions := bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix
	lane := daemon.subscribe(t, contracts.PrivateSubject(reachOther, exceptions+">"))
	since := daemon.mark()
	refused := []string{natsgo.InboxPrefix + ">", natsgrant.InboxPrefix(heldAccount) + ".>"}
	refusedSubs := make([]*natsgo.Subscription, len(refused))
	for i, subject := range refused {
		refusedSubs[i] = daemon.subscribe(t, subject)
	}
	publishCore(t, h.admin.conn, natsgo.InboxPrefix+"listener.reply", "a listener's reply")
	publishCore(t, h.admin.conn, natsgrant.InboxPrefix(heldAccount)+".reply", "the held daemon's reply")
	publishCore(t, h.admin.conn, contracts.PrivateSubject(reachOther, exceptions+reachOther+".controller"), "OTHER's private role exception")
	daemon.requireReceived(t, lane, "OTHER's private role exception", "the daemon of every project on OTHER's private role exceptions")
	deadline := time.Now().Add(reachQuietWait)
	for i, subject := range refused {
		daemon.requireNothing(t, deadline, refusedSubs[i], "the daemon of every project on %s", subject)
		daemon.requireRefused(t, since, "subscription", subject)
	}

	inbox := daemon.conn.NewInbox()
	if prefix := natsgrant.InboxPrefix(reachAllProjectsAccount) + "."; !strings.HasPrefix(inbox, prefix) {
		t.Fatalf("the inbox %s of the daemon of every project is not under its prefix %s", inbox, prefix)
	}
	h.requireNoBucketReach(t, daemon, daemon.subscribe(t, inbox))
}

// streamReaderRow is the row of a reader of the account's JetStream state that connects as account
// with inbox as its reply prefix (the measurement job, the JetStream reader, the operator): its
// answer serves the notification stream's info, and refuses every call on the private projects
// bucket's stream (requireNoBucketReach). The measurement job's and the JetStream reader's
// STREAM.INFO.* would reach that stream's info but for their answers' deny. The operator's
// released phase names each stream it reads, none of them the bucket's; the deny of its held
// phase, whose wildcards reach the bucket's stream, is c-private-projects-bucket's to hold.
func (h *reachHub) streamReaderRow(account, inbox, who string) func(*testing.T) {
	return func(t *testing.T) {
		client := connectReachService(t, h.url, who, h.tokens[account], natsgo.CustomInboxPrefix(inbox))
		msg, err := client.conn.Request(reachAPI+"STREAM.INFO."+bus.Stream, nil, reachWait)
		if err != nil {
			t.Fatalf("%s received no answer to %s's info: %v; the server reported %v", who, bus.Stream, err, client.reported())
		}
		var answer struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil {
			t.Fatalf("%s's read of %s's info was answered %q", who, bus.Stream, msg.Data)
		}
		h.requireNoBucketReach(t, client, client.subscribe(t, client.conn.NewInbox()))
	}
}

// holdProbeRow: the hold probe gets natsgrant.HoldProbe, its one subject both ways, and no
// JetStream call, whose answer would come on that subject.
func (h *reachHub) holdProbeRow(t *testing.T) {
	client := connectReachService(t, h.url, "the hold probe", h.tokens[reachProbeAccount])
	grant := natsgrant.HoldProbe()
	own := client.subscribe(t, grant.Subscribe[0])
	publishCore(t, client.conn, grant.Publish[0], "the probe's own")
	client.requireReceived(t, own, "the probe's own", "the hold probe on %s", grant.Subscribe[0])
	client.requireUnanswered(t, own,
		reachCall{subject: reachAPI + "INFO"},
		reachCall{subject: reachAPI + "STREAM.INFO." + bus.Stream},
	)
}

// edgeListenerRow: an edge listener's entry is answered no grant, so the hub refuses its
// connection.
func (h *reachHub) edgeListenerRow(t *testing.T) {
	credential, _ := natscred.Service(projectaccesstest.StaticAccount(h.tokens[reachEdgeAccount]))
	conn, err := natsgo.Connect(h.url, credential, natsgo.Timeout(5*time.Second), natsgo.NoReconnect())
	if err == nil {
		conn.Close()
		t.Fatalf("the hub admitted the edge listener edge-listener/edge-a: the auth service granted its entry a grant")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "authorization violation") {
		t.Fatalf("the edge listener's connection failed for another reason than a refusal: %v", err)
	}
}

// dispatchRow: the stream holds Dispatch's private event as Dispatch published it, the bucket
// holds the key Dispatch wrote, Dispatch writes the key again and the listener's watch receives
// it, and the server refused Dispatch nothing.
func (h *reachHub) dispatchRow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	stream, err := h.adminJS.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetMsg(ctx, h.dispatchSeq)
	if err != nil {
		t.Fatalf("the admin's read of Dispatch's event at %d: %v", h.dispatchSeq, err)
	}
	if stored.Subject != h.dispatchEvent.subject || string(stored.Data) != h.dispatchEvent.body {
		t.Fatalf("%s holds %s %q at %d, want Dispatch's %s %q", bus.Stream, stored.Subject, stored.Data, h.dispatchSeq, h.dispatchEvent.subject, h.dispatchEvent.body)
	}
	bucket, err := h.adminJS.KeyValue(ctx, bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := bucket.Get(ctx, reachPrivate)
	if err != nil || string(entry.Value()) != h.lastKey {
		t.Fatalf("the admin's read of %s's key %s: %v, want Dispatch's %q", bus.PrivateProjectsBucket, reachPrivate, err, h.lastKey)
	}
	h.listenerWatch.requireWatched(t, h.writeKey(t, "acme/priv, written again by Dispatch"))
	if reported := h.dispatch.reported(); len(reported) > 0 {
		t.Fatalf("the server refused Dispatch: %v", reported)
	}
}

// listenerRow: the listener's rows (requireListenerReach), on the connection that watches PRIV's
// key since the hub started.
func (h *reachHub) listenerRow(t *testing.T) {
	h.requireListenerReach(t, h.listener, h.listenerWatch, reachListenerMachine,
		[]string{h.dispatchEvent.subject, contracts.PrivateSubject(reachPrivate, contracts.GithubTopicPrefix+"o.r.push")},
		[]string{contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+"x")})
}

// webhookListenerRow: the webhook listener's rows (requireListenerReach): its answer publishes
// GitHub's lane in both forms, where the listener's refuses it.
func (h *reachHub) webhookListenerRow(t *testing.T) {
	client := connectReachService(t, h.url, "the webhook listener", h.tokens[reachWebhookAccount])
	watch := watchPrivateProject(t, client)
	watch.requireWatched(t, h.lastKey)
	h.requireListenerReach(t, client, watch, reachWebhookMachine,
		[]string{h.dispatchEvent.subject},
		[]string{
			contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+"x"),
			contracts.PrivateSubject(reachPrivate, bus.NotificationTopicPrefix+"slack.T1.C1.message"),
			contracts.PrivateSubject(reachPrivate, contracts.GithubTopicPrefix+"o.r.push"),
		})
}

// requireListenerReach holds client, a listener of machine machineID that watches PRIV's key
// through watch, to its answer: it reads Dispatch's event through a consumer of its own, receives
// the key Dispatch writes, receives PRIV's private role lanes in both its queue groups, and
// publishes each of served, which the admin receives, while the server refuses each of refused,
// published first, which the admin does not receive.
func (h *reachHub) requireListenerReach(t *testing.T, client *reachClient, watch reachWatch, machineID string, refused, served []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	js := newReachJetStream(t, client)
	name := "reach-" + machineID
	consumer, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: name, FilterSubject: h.dispatchEvent.subject, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("%s could not create %s on %s: %v; the server reported %v", client.who, name, h.dispatchEvent.subject, err, client.reported())
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(reachWait))
	if err != nil {
		t.Fatalf("%s's pull of %s: %v", client.who, name, err)
	}
	var pulled []string
	for msg := range batch.Messages() {
		pulled = append(pulled, string(msg.Data()))
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("%s's acknowledgement of %q: %v", client.who, msg.Data(), err)
		}
	}
	if err := batch.Error(); err != nil || !slices.Equal(pulled, []string{h.dispatchEvent.body}) {
		t.Fatalf("%s pulled %q from %s (%v), want Dispatch's %q; the server reported %v", client.who, pulled, name, err, h.dispatchEvent.body, client.reported())
	}

	watch.requireWatched(t, h.writeKey(t, "acme/priv, written while "+client.who+" watches"))

	lanes := contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+">")
	groups := []string{bus.ListenerQueue(machineID), bus.RoleLaneQueue}
	subs := make([]*natsgo.Subscription, len(groups))
	for i, group := range groups {
		subs[i] = client.queueSubscribe(t, lanes, group)
	}
	publishCore(t, h.admin.conn, contracts.PrivateSubject(reachPrivate, contracts.RoleTopicPrefix+"reach"), "a role message of "+reachPrivate)
	for i, group := range groups {
		client.requireReceived(t, subs[i], "a role message of "+reachPrivate, "%s on %s in its queue group %s", client.who, lanes, group)
	}

	reads := map[string]*natsgo.Subscription{}
	for _, subject := range slices.Concat(refused, served) {
		reads[subject] = h.admin.subscribe(t, subject)
	}
	since := client.mark()
	for _, subject := range slices.Concat(refused, served) {
		if err := client.conn.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("%s could not send its publish of %s: %v", client.who, subject, err)
		}
	}
	if err := client.conn.Flush(); err != nil {
		t.Fatalf("flush %s's publishes: %v", client.who, err)
	}
	for _, subject := range served {
		h.admin.requireReceived(t, reads[subject], subject, "the admin, on %s's publish of %s", client.who, subject)
	}
	deadline := time.Now().Add(reachQuietWait)
	for _, subject := range refused {
		client.requireRefused(t, since, "publish", subject)
		h.admin.requireNothing(t, deadline, reads[subject], "the admin on %s's publish of %s", client.who, subject)
	}
}

// requireNoBucketReach holds client, whose own reply subject reply is, away from the private
// projects bucket while Dispatch writes PRIV's key and the listener's watch receives it. The
// server refuses it, each by name: a subscription to the subject the listener's watch is delivered
// on, to every client's replies (_INBOX.>) and to the bucket's keys; and a direct get and a
// stored-message get of PRIV's key, the bucket's stream info with a subject filter, a watch of the
// key delivered to client's reply subject, and a write of the key, none of which is answered. Then
// Dispatch writes the key and the listener's watch receives the value; by then the copies a served
// subscription would get are on their way to client too, and it receives none of them.
func (h *reachHub) requireNoBucketReach(t *testing.T, client *reachClient, reply *natsgo.Subscription) {
	t.Helper()
	stream := "KV_" + bus.PrivateProjectsBucket
	keys := "$KV." + bus.PrivateProjectsBucket + "."
	key := keys + reachPrivate
	since := client.mark()
	subjects := []string{h.watchSubject, natsgo.InboxPrefix + ">", keys + ">"}
	subs := make([]*natsgo.Subscription, len(subjects))
	for i, subject := range subjects {
		subs[i] = client.subscribe(t, subject)
	}
	for _, subject := range subjects {
		client.requireRefused(t, since, "subscription", subject)
	}
	watch := jetstream.ConsumerConfig{
		Name: "reach-watch", FilterSubject: key, DeliverSubject: reply.Subject,
		DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy, AckPolicy: jetstream.AckNonePolicy,
	}
	client.requireUnanswered(t, reply,
		reachCall{subject: reachAPI + "DIRECT.GET." + stream + "." + key},
		reachCall{subject: reachAPI + "STREAM.MSG.GET." + stream, body: lastBySubject(t, key)},
		reachCall{subject: reachAPI + "STREAM.INFO." + stream, body: subjectsFilter(t, keys+">")},
		reachCall{
			subject: reachAPI + "CONSUMER.CREATE." + stream + "." + watch.Name + "." + key,
			body:    reachJSON(t, reachCreateRequest{Stream: stream, Config: watch, Action: "create"}),
		},
		reachCall{subject: key, body: []byte("written by " + client.who)},
	)
	h.listenerWatch.requireWatched(t, h.writeKey(t, "acme/priv, written while "+client.who+" asks"))
	deadline := time.Now().Add(reachQuietWait)
	for i, subject := range subjects {
		client.requireNothing(t, deadline, subs[i], "%s on %s while Dispatch writes %s and the listener watches it", client.who, subject, key)
	}
}

// requirePulled creates c, a consumer of a daemon's table, on its one filter through js, the
// JetStream of client, reads its info, pulls every message stored on a subject its filter holds
// (DaemonConsumer.Holds) and acknowledges each, and then requires its info to count nothing
// pending and nothing awaiting an acknowledgement: it delivered those messages and no other.
func (h *reachHub) requirePulled(t *testing.T, ctx context.Context, client *reachClient, js jetstream.JetStream, c natsgrant.DaemonConsumer) {
	t.Helper()
	var want []string
	for _, stored := range h.stored {
		if c.Holds(stored.subject) {
			want = append(want, stored.body)
		}
	}
	if len(want) == 0 {
		t.Fatalf("no message is stored on a subject %s's filter %s holds", c.Name, c.Filter)
	}
	consumer, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: c.Name, FilterSubject: c.Filter, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("%s could not create %s on %s: %v; the server reported %v", client.who, c.Name, c.Filter, err, client.reported())
	}
	if _, err := consumer.Info(ctx); err != nil {
		t.Fatalf("%s could not read %s's info: %v; the server reported %v", client.who, c.Name, err, client.reported())
	}
	batch, err := consumer.Fetch(len(want), jetstream.FetchMaxWait(reachWait))
	if err != nil {
		t.Fatalf("%s's pull of %s: %v; the server reported %v", client.who, c.Name, err, client.reported())
	}
	var pulled []string
	for msg := range batch.Messages() {
		pulled = append(pulled, string(msg.Data()))
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("%s's acknowledgement of %q from %s: %v; the server reported %v", client.who, msg.Data(), c.Name, err, client.reported())
		}
	}
	if err := batch.Error(); err != nil || !slices.Equal(pulled, want) {
		t.Fatalf("%s pulled %q from %s (%v), want %q; the server reported %v", client.who, pulled, c.Name, err, want, client.reported())
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("%s could not read %s's info: %v", client.who, c.Name, err)
	}
	if info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("%s's %s holds %d messages more and %d awaiting an acknowledgement after its pull", client.who, c.Name, info.NumPending, info.NumAckPending)
	}
}

// requireProbeCreated has client create the probe named probe on filter, as the Legion daemon's
// intake creates it (probeCall), and requires the server's answer to be that probe's info.
func requireProbeCreated(t *testing.T, ctx context.Context, client *reachClient, probe, filter string) {
	t.Helper()
	call := probeCall(t, client.conn.NewInbox(), probe, filter)
	msg, err := client.conn.RequestWithContext(ctx, call.subject, call.body)
	if err != nil {
		t.Fatalf("%s's create of the probe %s on %s: %v; the server reported %v", client.who, probe, filter, err, client.reported())
	}
	var answer struct {
		Error *jetstream.APIError `json:"error"`
		jetstream.ConsumerInfo
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil || answer.Name != probe || answer.Config.FilterSubject != filter {
		t.Fatalf("%s's create of the probe %s on %s was answered %q", client.who, probe, filter, msg.Data)
	}
}

// store has the admin store body on subject, and records it.
func (h *reachHub) store(t *testing.T, ctx context.Context, subject, body string) {
	t.Helper()
	if _, err := h.adminJS.Publish(ctx, subject, []byte(body)); err != nil {
		t.Fatalf("the admin could not store %s: %v", subject, err)
	}
	h.stored = append(h.stored, reachStored{subject: subject, body: body})
}

// writeKey has Dispatch write value to PRIV's key of the private projects bucket, and returns it.
func (h *reachHub) writeKey(t *testing.T, value string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), reachWait)
	defer cancel()
	if _, err := h.dispatchKV.Put(ctx, reachPrivate, []byte(value)); err != nil {
		t.Fatalf("Dispatch could not write %s's key of %s: %v; the server reported %v", reachPrivate, bus.PrivateProjectsBucket, err, h.dispatch.reported())
	}
	h.lastKey = value
	return value
}

// deleteConsumer has the admin delete the consumer name of the notification stream, as a cleanup,
// so a later subtest finds the stream's consumers as the hub's start left them.
func (h *reachHub) deleteConsumer(t *testing.T, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), reachWait)
	defer cancel()
	if err := h.adminJS.DeleteConsumer(ctx, bus.Stream, name); err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the admin could not delete %s: %v", name, err)
	}
}

// sampleOf is a subject c's filter holds, on which the test stores a message for c: the filter
// itself when it names one subject, else the filter with each wildcard token, * anywhere or a
// last >, read as the one token "reach".
func sampleOf(t *testing.T, c natsgrant.DaemonConsumer) string {
	t.Helper()
	tokens := strings.Split(c.Filter, ".")
	for i, token := range tokens {
		if token == "*" || (token == ">" && i == len(tokens)-1) {
			tokens[i] = "reach"
		}
	}
	subject := strings.Join(tokens, ".")
	if strings.ContainsAny(subject, "*>") || !c.Holds(subject) {
		t.Fatalf("%s's filter %s gives no subject to store a message on: %s", c.Name, c.Filter, subject)
	}
	return subject
}

// reachWatch is a watch of PRIV's key of the private projects bucket, as a listener holds one.
type reachWatch struct{ watcher jetstream.KeyWatcher }

// watchPrivateProject has client open the private projects bucket and watch PRIV's key until the
// test ends.
func watchPrivateProject(t *testing.T, client *reachClient) reachWatch {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), reachWait)
	defer cancel()
	bucket, err := newReachJetStream(t, client).KeyValue(ctx, bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatalf("%s could not open %s: %v; the server reported %v", client.who, bus.PrivateProjectsBucket, err, client.reported())
	}
	watcher, err := bucket.Watch(t.Context(), reachPrivate)
	if err != nil {
		t.Fatalf("%s could not watch %s's key of %s: %v; the server reported %v", client.who, reachPrivate, bus.PrivateProjectsBucket, err, client.reported())
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	return reachWatch{watcher: watcher}
}

// requireWatched requires the watch to receive value within reachWait, past any earlier value.
func (w reachWatch) requireWatched(t *testing.T, value string) {
	t.Helper()
	expired := time.After(reachWait)
	for {
		select {
		case entry, open := <-w.watcher.Updates():
			if !open {
				t.Fatalf("the watch of %s's key ended before it received %q", reachPrivate, value)
			}
			if entry != nil && string(entry.Value()) == value {
				return
			}
		case <-expired:
			t.Fatalf("the watch of %s's key received no %q within %s", reachPrivate, value, reachWait)
		}
	}
}

// watchDeliverSubject is the subject the one watch of the private projects bucket is delivered on,
// read from its consumer's configuration.
func watchDeliverSubject(t *testing.T, ctx context.Context, admin jetstream.JetStream) string {
	t.Helper()
	stream, err := admin.Stream(ctx, "KV_"+bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	consumers := stream.ListConsumers(ctx)
	for info := range consumers.Info() {
		if info.Config.DeliverSubject != "" {
			subjects = append(subjects, info.Config.DeliverSubject)
		}
	}
	if err := consumers.Err(); err != nil || len(subjects) != 1 {
		t.Fatalf("the bucket %s's watches are delivered on %v (%v), want the listener's one", bus.PrivateProjectsBucket, subjects, err)
	}
	return subjects[0]
}

// reachCall is one publish a client sends with a reply subject: a JetStream API call, an
// acknowledgement, or a publish on a subject.
type reachCall struct {
	subject string
	body    []byte
}

// distinctCalls is calls with each subject once, the first call of it kept.
func distinctCalls(calls []reachCall) []reachCall {
	seen := map[string]bool{}
	return slices.DeleteFunc(calls, func(call reachCall) bool {
		repeat := seen[call.subject]
		seen[call.subject] = true
		return repeat
	})
}

// reachCreateRequest is the body of a consumer create the server reads (server/jetstream_api.go,
// CreateConsumerRequest): the stream, the configuration and the action, create, update, or
// either when empty.
type reachCreateRequest struct {
	Stream string `json:"stream_name"`
	Config any    `json:"config"`
	Action string `json:"action,omitempty"`
}

// consumerCall is the create, with action, of the durable consumer name of the notification
// stream, pulled and acknowledged one message at a time, on filter, with description; its subject
// names filter after name, as a held grant names it, and names no filter when filter is empty.
func consumerCall(t *testing.T, name, filter, action, description string) reachCall {
	t.Helper()
	subject := heldCreate + name
	if filter != "" {
		subject += "." + filter
	}
	config := jetstream.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy, Description: description}
	return reachCall{subject: subject, body: reachJSON(t, reachCreateRequest{Stream: bus.Stream, Config: config, Action: action})}
}

// reachProbeConfig is the configuration of a Dispatch consumer's probe as the Legion daemon's
// intake creates it: a direct push consumer (nats-server's ConsumerConfig.Direct, which nats.go
// does not carry) starting at the last message of its consumer's filter, taking no
// acknowledgement, delivering headers alone to an inbox nobody subscribes, gone 100 ms after its
// create, one copy in memory, with a description of its own.
type reachProbeConfig struct {
	Name              string        `json:"name"`
	Description       string        `json:"description"`
	DeliverPolicy     string        `json:"deliver_policy"`
	AckPolicy         string        `json:"ack_policy"`
	FilterSubject     string        `json:"filter_subject"`
	ReplayPolicy      string        `json:"replay_policy"`
	DeliverSubject    string        `json:"deliver_subject"`
	HeadersOnly       bool          `json:"headers_only"`
	InactiveThreshold time.Duration `json:"inactive_threshold"`
	Replicas          int           `json:"num_replicas"`
	MemoryStorage     bool          `json:"mem_storage"`
	Direct            bool          `json:"direct"`
}

// probeCall is the create of the probe named probe on filter, delivering to deliver: its subject
// names the probe and its filter, as a held grant names it.
func probeCall(t *testing.T, deliver, probe, filter string) reachCall {
	t.Helper()
	config := reachProbeConfig{
		Name: probe, Description: "reach probe " + deliver[strings.LastIndexByte(deliver, '.')+1:],
		DeliverPolicy: "last", AckPolicy: "none", FilterSubject: filter, ReplayPolicy: "instant",
		DeliverSubject: deliver, HeadersOnly: true, InactiveThreshold: 100 * time.Millisecond,
		Replicas: 1, MemoryStorage: true, Direct: true,
	}
	return reachCall{subject: heldCreate + probe + "." + filter, body: reachJSON(t, reachCreateRequest{Stream: bus.Stream, Config: config, Action: "create"})}
}

// noWaitPull is the body of a pull of one message that the server answers at once, with a message
// or with a status that it has none.
var noWaitPull = []byte(`{"batch":1,"no_wait":true}`)

// subjectsFilter is the body of a stream info that counts the stored messages of each subject
// filter matches.
func subjectsFilter(t *testing.T, filter string) []byte {
	return reachJSON(t, map[string]string{"subjects_filter": filter})
}

// lastBySubject is the body of a stored-message get or a direct get of the last message stored on
// subject.
func lastBySubject(t *testing.T, subject string) []byte {
	return reachJSON(t, map[string]string{"last_by_subj": subject})
}

func reachJSON(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// reachSession is one session's key, the broker access token bound to it, and the broker's answer
// about that token.
type reachSession struct {
	id     string
	key    *ecdsa.PrivateKey
	token  string
	answer oauthwire.Introspection
}

func newReachSession(t *testing.T, id string) *reachSession {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sum, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return &reachSession{
		id: id, key: key, token: "access-token-of-" + id,
		answer: oauthwire.Introspection{
			Active: true, Session: id, Person: "person@example.com", ClientID: ciphertoken.ExchangeClientID,
			ProjectScope: ciphertoken.ProjectScopePerson,
			Thumbprint:   base64.RawURLEncoding.EncodeToString(sum), ExpiresAt: time.Now().Add(15 * time.Minute).Unix(),
		},
	}
}

// introspectReachSession answers s's token with its answer, and every other token as not live.
func introspectReachSession(s *reachSession) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(_ context.Context, token string) (oauthwire.Introspection, error) {
		if token == s.token {
			return s.answer, nil
		}
		return oauthwire.Introspection{}, nil
	}
}

// unsignedPlatformToken is a platform identity token naming account, issued now and lapsing at
// expiry, unsigned: verifyPlatformTokens stands in for its verification, and a service reads its
// account unverified (natscred.Identity), as the Legion daemon reads its own.
func unsignedPlatformToken(account string, expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": time.Now().Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

// verifyPlatformTokens is a Deps.ServiceToken that verifies each of tokens alone: the account it
// names, a Kubernetes one, issued now and lapsing in an hour.
func verifyPlatformTokens(tokens ...string) func(context.Context, string) (identity.Caller, error) {
	issued := time.Now()
	return func(_ context.Context, raw string) (identity.Caller, error) {
		if !slices.Contains(tokens, raw) {
			return identity.Caller{}, errors.New("the token did not verify")
		}
		address, err := natscred.Identity(raw)
		if err != nil {
			return identity.Caller{}, err
		}
		account, err := config.ParseAccount("the platform token", address, address)
		return identity.Caller{Account: account, IssuedAt: issued, Expiry: issued.Add(time.Hour)}, err
	}
}

// startReachService runs the auth service against the server at url with keys' seeds, admitting
// the services BROKER_NATS_SERVICES would list as services, stopped when the test ends, and
// returns once its subscription has reached the server and it holds Dispatch's first answers
// about the held daemon, so the held daemon's connection is decided on them.
func startReachService(t *testing.T, url string, keys testnats.CalloutKeys, services string, deps natscallout.Deps) {
	t.Helper()
	entries, err := config.ParseNATSServices(services, boot.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs:     []string{url},
		SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: entries,
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := service.Ready(ctx); err != nil {
		t.Fatalf("the auth service's subscription never reached the server: %v", err)
	}
	if err := service.HeldAnswersRead(ctx); err != nil {
		t.Fatalf("the auth service never read Dispatch's first answers about the held daemon: %v", err)
	}
}

// reachClient is a connection, named who, with every error the server reported to it: a
// permissions violation among them.
type reachClient struct {
	who        string
	conn       *natsgo.Conn
	mu         sync.Mutex
	violations []string
}

// connectReach connects to url as who with options until the server admits the connection.
func connectReach(t *testing.T, url, who string, options ...natsgo.Option) *reachClient {
	t.Helper()
	client := &reachClient{who: who}
	options = append(options, natsgo.Name("reach: "+who), natsgo.Timeout(5*time.Second), natsgo.NoReconnect(),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			client.mu.Lock()
			client.violations = append(client.violations, err.Error())
			client.mu.Unlock()
		}))
	var last error
	testwait.Eventually(t, "the hub to admit "+who, func() bool {
		client.conn, last = natsgo.Connect(url, options...)
		if last != nil {
			t.Logf("%s not admitted yet: %v", who, last)
		}
		return last == nil
	})
	t.Cleanup(client.conn.Close)
	return client
}

// connectReachSession connects as s does: its access token in the CONNECT's token field and, as
// its signature, the proof of its key over the nonce the server sends this connection.
func connectReachSession(t *testing.T, url string, s *reachSession) *reachClient {
	t.Helper()
	sign := func(nonce []byte) ([]byte, error) {
		signed, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(signed), err
	}
	return connectReach(t, url, "session "+s.id, natsgo.UserJWT(func() (string, error) { return "-", nil }, sign), natsgo.Token(s.token))
}

// connectReachService connects as a service does: user natscred.ServiceUser with its platform
// token as the password (natscred.Service), then options.
func connectReachService(t *testing.T, url, who, token string, options ...natsgo.Option) *reachClient {
	t.Helper()
	credential, _ := natscred.Service(projectaccesstest.StaticAccount(token))
	return connectReach(t, url, who, append([]natsgo.Option{credential}, options...)...)
}

// connectReachDaemon connects as the Legion daemon does with its service token
// (natsauth.ConnectService): as a service, with the reply prefix of the account its token names
// (natsgrant.InboxPrefix).
func connectReachDaemon(t *testing.T, url, who, token string) *reachClient {
	t.Helper()
	account, err := natscred.Identity(token)
	if err != nil {
		t.Fatal(err)
	}
	return connectReachService(t, url, who, token, natsgo.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
}

// newReachJetStream is JetStream over client's connection.
func newReachJetStream(t *testing.T, client *reachClient) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(client.conn)
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// subscribe subscribes subject, unsubscribed when the test ends, and waits for the server to have
// read the subscribe: a refused one's violation has reached c by then.
func (c *reachClient) subscribe(t *testing.T, subject string) *natsgo.Subscription {
	t.Helper()
	return c.queueSubscribe(t, subject, "")
}

// queueSubscribe is subscribe in queue group queue, or in none when queue is empty.
func (c *reachClient) queueSubscribe(t *testing.T, subject, queue string) *natsgo.Subscription {
	t.Helper()
	sub, err := c.conn.QueueSubscribeSync(subject, queue)
	if err != nil {
		t.Fatalf("%s: subscribe %s: %v", c.who, subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("%s: flush the subscribe of %s: %v", c.who, subject, err)
	}
	return sub
}

// requireReceived requires sub to receive want next.
func (c *reachClient) requireReceived(t *testing.T, sub *natsgo.Subscription, want, where string, args ...any) {
	t.Helper()
	msg, err := sub.NextMsg(reachWait)
	if err != nil {
		t.Fatalf("nothing arrived for %s: %v; the server reported %v", fmt.Sprintf(where, args...), err, c.reported())
	}
	if string(msg.Data) != want {
		t.Fatalf("%s received %q, want %q", fmt.Sprintf(where, args...), msg.Data, want)
	}
}

// requireNothing checks for a message through the shared deadline for this batch of subscriptions.
// Every subscription in the batch can collect messages during the same window.
func (c *reachClient) requireNothing(t *testing.T, deadline time.Time, sub *natsgo.Subscription, where string, args ...any) {
	t.Helper()
	if msg, err := sub.NextMsg(max(time.Until(deadline), time.Millisecond)); err == nil {
		t.Fatalf("the server served %s: it received %q", fmt.Sprintf(where, args...), msg.Data)
	}
}

// mark is how many errors the server has reported to c so far: a later requireRefused counts only
// those after it.
func (c *reachClient) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.violations)
}

// requireRefused waits for the server to report to c, after the mark since, a permissions
// violation of kind (publish or subscription) naming subject.
func (c *reachClient) requireRefused(t *testing.T, since int, kind, subject string) {
	t.Helper()
	want := strings.ToLower(`permissions violation for ` + kind + ` to "` + subject + `"`)
	testwait.Until(t, fmt.Sprintf("a %s violation naming %s for %s", kind, subject, c.who), func() ([]string, bool) {
		violations := c.reported()[since:]
		return violations, slices.ContainsFunc(violations, func(violation string) bool { return strings.Contains(strings.ToLower(violation), want) })
	})
}

// requireUnanswered sends each of calls with reply's subject as its reply subject, requires the
// server to report a publish violation naming each, and then requires reply to receive nothing for
// reachRefusalWait. The server answers a call it serves (a JetStream call, a pull, an
// acknowledgement, a write to a bucket's key) on the reply subject the call names within
// milliseconds, and a publish nobody serves with a status saying so, so an answer to a call it
// served would have arrived by then. Each subject of calls is named once, so each violation counted
// is its own call's.
func (c *reachClient) requireUnanswered(t *testing.T, reply *natsgo.Subscription, calls ...reachCall) {
	t.Helper()
	if distinct := distinctCalls(slices.Clone(calls)); len(distinct) != len(calls) {
		t.Fatalf("%s's calls name a subject twice: %v", c.who, calls)
	}
	since := c.mark()
	for _, call := range calls {
		if err := c.conn.PublishRequest(call.subject, reply.Subject, call.body); err != nil {
			t.Fatalf("%s could not send %s: %v", c.who, call.subject, err)
		}
	}
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("%s: flush its calls: %v", c.who, err)
	}
	for _, call := range calls {
		c.requireRefused(t, since, "publish", call.subject)
	}
	if msg, err := reply.NextMsg(reachRefusalWait); err == nil {
		t.Fatalf("the server answered a call of %s that it refused, on %s: %v %q", c.who, reply.Subject, msg.Header, msg.Data)
	}
}

func (c *reachClient) reported() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.violations)
}

// publishCore publishes body on subject over core NATS and waits for the server to have read it.
func publishCore(t *testing.T, conn *natsgo.Conn, subject, body string) {
	t.Helper()
	if err := conn.Publish(subject, []byte(body)); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the publish of %s: %v", subject, err)
	}
}
