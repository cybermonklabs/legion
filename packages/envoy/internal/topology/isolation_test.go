//go:build unix

package topology_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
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

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type isolationService struct {
	entry config.NATSService
	token string
	inbox string
	reply string
}

type isolationStatic struct {
	name, seed, inbox string
	reply             string
	user              testnats.StaticUser
}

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

type isolationHub struct {
	*hub
	adminConn *nats.Conn
	adminUser isolationStatic
}

func isolationBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: testcheckout.In(t, "../.."), Target: "./internal/testnats/cmd/calloutd"})
}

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

func (h *isolationHub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	require.NoError(t, err)
	h.settle(t, stores)
	return changes
}

func (h *isolationHub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumerCopies(store, consumer))
		}
	}
}

func isolationJetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

func isolationErrors() (chan error, nats.Option) {
	errs := make(chan error, 32)
	return errs, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })
}

func connectIsolationStatic(t *testing.T, url string, identity isolationStatic) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, identity.seed, nats.Name(t.Name()+"/"+identity.name),
		nats.CustomInboxPrefix(identity.inbox), handler)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

func (s isolationService) connect(t *testing.T, url string) (*nats.Conn, <-chan error) {
	t.Helper()
	errs, handler := isolationErrors()
	conn, err := testnats.ConnectSeed(t, url, "", nats.Name(t.Name()+"/"+string(s.entry.Kind)),
		nats.UserInfo(s.entry.User(), s.token), nats.CustomInboxPrefix(s.inbox), handler)
	require.NoError(t, err, "admit %s as CONNECT user %s", s.entry.Text, s.entry.User())
	t.Cleanup(conn.Close)
	return conn, errs
}

func serviceOfKind(t *testing.T, kind config.NATSServiceKind) isolationService {
	t.Helper()
	machine, scope, inbox := "-", "*", "_INBOX"
	reply := ""
	switch kind {
	case config.NATSDispatch, config.NATSListener, config.NATSWebhookListener:
		machine = "isolation-" + string(kind)
	case config.NATSIntakeReceiver:
		inbox = bus.IntakeReceiverInbox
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
	case config.NATSConsumerAge:
		inbox = natsgrant.ConsumerAgeInbox
	case config.NATSConsumerDrill:
		inbox = natsgrant.ConsumerDrillInbox
	case config.NATSCaptureRead:
		inbox = natsgrant.CaptureReadInbox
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
		{Stream: "KV_envoy_private_projects"},
		{Stream: topology.CIEventsStream},
		{Stream: topology.CIEventsStream, Consumer: topology.ClickHouseCIDurable},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
	}, changes)
	h.settle(t, topology.Declared())
	differences, owed, err := reconcile.Check(testwait.Context(t), conn, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, differences)
	require.Empty(t, owed)

	require.NoError(t, h.admin.DeleteConsumer(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t))))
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

type isolationRequest struct {
	name, subject string
	body          []byte
}

func revisionsRequests(t *testing.T, sequence uint64) []isolationRequest {
	t.Helper()
	return durableRequests(t, topology.DispatchCIRevisionsDurable, sequence)
}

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

func requestNamed(t *testing.T, requests []isolationRequest, name string) isolationRequest {
	t.Helper()
	i := slices.IndexFunc(requests, func(request isolationRequest) bool { return request.name == name })
	require.NotEqual(t, -1, i, "no request named %q", name)
	return requests[i]
}

func freshDurableName() string {
	return topology.DispatchCIRevisionsDurable + "~" + nuid.Next()
}

func acknowledgement(t *testing.T, durable string, delivered *nats.Msg) isolationRequest {
	t.Helper()
	prefix := "$JS.ACK." + topology.CIRevisionsStream + "." + durable + "."
	require.True(t, strings.HasPrefix(delivered.Reply, prefix), "revision delivered with reply %q, want one under %s", delivered.Reply, prefix)
	return isolationRequest{"acknowledgement", delivered.Reply, []byte("+ACK")}
}

func requirePublishRefusal(t *testing.T, err error, subject string) {
	t.Helper()
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.Contains(t, err.Error(), `Permissions Violation for Publish to "`+subject+`"`)
}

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

func TestNoServingGrantReadsTheRevisionsStream(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	var services []isolationService
	kinds := config.NATSServiceKinds()
	require.NotEmpty(t, kinds)
	for _, kind := range kinds {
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
	stores := topology.Declared()
	stores[0] = withStream(stores[0], func(config *nats.StreamConfig) { config.AllowDirect = true })
	h.applied(t, stores)
	payload := []byte("a known private revision")
	ack, err := h.admin.Publish(revisionSubject(1), payload, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	h.awaitEveryCopyStores(t, ack.Sequence)
	requests := revisionsRequests(t, ack.Sequence)
	consumerDelete := requestNamed(t, requests, "consumer delete")

	t.Log("topology probed for its consumer delete alone: R5 allows its declared consumer create, which TestApplyUnderTheTopologyGrantAloneSucceeds tests")
	requireRefusedByEach(t, h.cluster.Servers[0].URL(), services, statics, requests,
		map[config.NATSServiceKind][]isolationRequest{config.NATSTopology: {consumerDelete}})
	t.Log("held operator omitted: calloutd reads no hold row; the operator row above uses the released grant")
	t.Run("admin serves all four requests", func(t *testing.T) {
		for _, request := range requests {
			if request.name == consumerDelete.name {
				continue
			}
			t.Run(request.name, func(t *testing.T) {
				reply := testwait.Receive(t, "admin's "+request.name+" answer", sendIsolationRequest(t, h.adminConn, request, ""))
				requireServed(t, request, reply, topology.DispatchCIRevisionsDurable, ack.Sequence, payload)
			})
		}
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
	h.awaitEveryCopyStores(t, sequences[2])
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

// awaitEveryCopyStores waits until every copy of the revisions stream stores it through sequence,
// since any copy answers a direct get from its own store. It reads each member's store because this
// hub refuses the anonymous connection AwaitReplicated would make.
func (h *isolationHub) awaitEveryCopyStores(t *testing.T, sequence uint64) {
	t.Helper()
	h.cluster.AwaitStreamStored(t, "$G", topology.CIRevisionsStream, revisionsRow(t).Config().Replicas, sequence)
}
