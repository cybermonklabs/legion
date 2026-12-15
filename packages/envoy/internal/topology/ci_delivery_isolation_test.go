//go:build unix

package topology_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ciDeliveryPull is a pull of one message from Dispatch's CI durable.
func ciDeliveryPull() isolationRequest {
	return isolationRequest{"CI durable pull", "$JS.API.CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable, []byte(`{"batch":1}`)}
}

// The CI intake binds, pulls from and acknowledges Dispatch's CI durable under the grant the auth
// service answers Dispatch with, on a hub whose durable the topology service made with its own
// grant, through calloutd for both, as on the deployed hub:
//
//   - The topology service's apply makes the five stores and both durables, a second apply makes
//     nothing, and Check finds no difference: the provisioning is repeatable.
//   - Dispatch, on the intake's own inbox prefix (natsgrant.DispatchCIInbox), binds the durable as
//     the intake does (ciIntakeReader) and is handed the workflow_job and workflow_run deliveries
//     in the stream's order, and no check_run. One delivery waits for its acknowledgement at a time:
//     while the first is unacknowledged, a waiting pull is handed nothing though a delivery is
//     pending, and the acknowledgement releases it. The stream keeps every delivery the durable
//     acknowledged, at limits retention.
//   - A host's user, which the host's sessions share and which subscribes the shared _INBOX.>,
//     receives none of those deliveries. The control is the same pull on nats.go's default _INBOX
//     prefix, as the intake's client connects before it takes DispatchCIInbox: the host's user
//     receives that delivery whole.
//   - Dispatch is refused each control-plane call on the stream: the durable's create, info and
//     delete, the stream's info, a stored-message get, and a pull from another durable of the
//     stream. The topology service is refused the durable's pull. Dispatch's grant without its
//     two CI entries is refused the pull, so the pull served above is the grant's.
func TestTheCIIntakeReadsItsDurableUnderTheDispatchGrant(t *testing.T) {
	t.Parallel()
	binary := isolationBinary(t)
	topologyService := serviceOfKind(t, config.NATSTopology)
	dispatchService := serviceOfKind(t, config.NATSDispatch)
	host := staticIdentity(t, "Host", "_INBOX", natsgrant.Host("isolation-host"))
	unbound := natsgrant.Dispatch("isolation-dispatch-without-ci-binding")
	held := len(unbound.Publish)
	unbound.Publish = slices.DeleteFunc(unbound.Publish, func(subject string) bool { return strings.Contains(subject, topology.CIEventsStream) })
	require.Equal(t, 2, held-len(unbound.Publish), "remove the CI durable's pull and acknowledgements alone")
	withoutBinding := staticIdentity(t, "Dispatch without the CI binding", natsgrant.DispatchCIInbox, unbound)
	h := startIsolationHub(t, binary, []isolationService{topologyService, dispatchService}, host, withoutBinding)
	url := h.cluster.Servers[0].URL()

	provisioner, provisionerErrs := topologyService.connect(t, url)
	changes, owed, err := reconcile.Apply(testwait.Context(t), provisioner, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, owed)
	require.Contains(t, changes, reconcile.Change{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable})
	h.settle(t, topology.Declared())
	again, owed, err := reconcile.Apply(testwait.Context(t), provisioner, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, again, "a second apply under the topology grant")
	require.Empty(t, owed)
	differences, owed, err := reconcile.Check(testwait.Context(t), provisioner, topology.Declared(), reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, differences)
	require.Empty(t, owed)

	observer, _ := connectIsolationStatic(t, url, host)
	shared, err := observer.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, observer.FlushWithContext(testwait.Context(t)))

	bodies := map[string]string{"job": "a workflow_job", "check": "a check_run", "run": "a workflow_run", "control": "the control's workflow_job"}
	job := storeCIDelivery(t, h.admin, ciDeliverySubject("widgets", "workflow_job"), "job", []byte(bodies["job"]))
	storeCIDelivery(t, h.admin, ciDeliverySubject("widgets", "check_run"), "check", []byte(bodies["check"]))
	run := storeCIDelivery(t, h.admin, ciDeliverySubject("site%2Eio", "workflow_run"), "run", []byte(bodies["run"]))
	control := storeCIDelivery(t, h.admin, ciDeliverySubject("widgets", "workflow_job"), "control", []byte(bodies["control"]))

	own := dispatchService
	own.inbox = natsgrant.DispatchCIInbox
	reader, readerErrs := own.connect(t, url)
	sub := ciIntakeReader(t, reader)
	first := pullOne(t, sub)
	require.Equal(t, bodies["job"], string(first.Data))
	type pulled struct {
		msg *nats.Msg
		err error
	}
	second := make(chan pulled, 1)
	go func() {
		msgs, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
		if err == nil && len(msgs) != 1 {
			err = context.DeadlineExceeded
		}
		var msg *nats.Msg
		if err == nil {
			msg = msgs[0]
		}
		second <- pulled{msg, err}
	}()
	awaitCIDurable(t, h.admin, "one delivery unacknowledged, a pull waiting and the run and the control pending", func(info *nats.ConsumerInfo) bool {
		return info.NumAckPending == 1 && info.NumWaiting == 1 && info.NumPending == 2
	})
	select {
	case got := <-second:
		t.Fatalf("a second delivery (%v) was handed out while one awaited its acknowledgement", got)
	default:
	}
	require.NoError(t, first.Ack())
	next := testwait.Receive(t, "the waiting pull's delivery once the first is acknowledged", second)
	require.NoError(t, next.err)
	require.Equal(t, bodies["run"], string(next.msg.Data), "the delivery after the workflow_job: the workflow_run, past the check_run")
	require.NoError(t, next.msg.Ack())
	awaitCIDurable(t, h.admin, "both deliveries acknowledged and the control pending", func(info *nats.ConsumerInfo) bool {
		return info.AckFloor.Stream == run && info.NumAckPending == 0 && info.NumPending == 1
	})
	require.Greater(t, run, job)

	sharedReader, _ := dispatchService.connect(t, url)
	controlled := pullOne(t, ciIntakeReader(t, sharedReader))
	require.Equal(t, bodies["control"], string(controlled.Data))
	require.NoError(t, controlled.Ack())
	awaitCIDurable(t, h.admin, "every delivery acknowledged", func(info *nats.ConsumerInfo) bool {
		return info.AckFloor.Stream == control && info.NumAckPending == 0 && info.NumPending == 0
	})
	require.EqualValues(t, 4, h.stored(t, topology.CIEventsStream), "the stream at limits retention keeps every acknowledged delivery")

	// Each delivery reached member zero before its reader acknowledged it, so this marker, published
	// afterwards on that member, follows any copy of one to the host's subscription.
	const marker = "_INBOX.ci-isolation-marker"
	require.NoError(t, h.adminConn.Publish(marker, nil))
	var observed []string
	for {
		msg, err := shared.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		if msg.Subject == marker {
			break
		}
		if slices.Contains([]string{bodies["job"], bodies["check"], bodies["run"], bodies["control"]}, string(msg.Data)) {
			observed = append(observed, string(msg.Data))
		}
	}
	require.Equal(t, []string{bodies["control"]}, observed, "the CI deliveries the host's user received on _INBOX.>")

	other := "event-store"
	_, err = h.admin.AddConsumer(topology.CIEventsStream, &nats.ConsumerConfig{Durable: other, AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	ciRow := rowNamed(t, topology.CIEventsStream)
	create, err := json.Marshal(struct {
		Stream string              `json:"stream_name"`
		Config nats.ConsumerConfig `json:"config"`
	}{topology.CIEventsStream, ciRow.Consumers[0].Config})
	require.NoError(t, err)
	durable := topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	for _, request := range []isolationRequest{
		{"CI durable create", "$JS.API.CONSUMER.CREATE." + durable, create},
		{"CI durable info", "$JS.API.CONSUMER.INFO." + durable, nil},
		{"CI events stream info", "$JS.API.STREAM.INFO." + topology.CIEventsStream, nil},
		{"CI events stored-message get", "$JS.API.STREAM.MSG.GET." + topology.CIEventsStream, []byte(`{"seq":1}`)},
		{"another durable's pull", "$JS.API.CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + other, []byte(`{"batch":1}`)},
		{"CI durable delete", "$JS.API.CONSUMER.DELETE." + durable, nil},
	} {
		t.Run("dispatch refused: "+request.name, func(t *testing.T) {
			requireIsolationRefusal(t, reader, readerErrs, request, "")
		})
	}
	t.Run("topology refused: CI durable pull", func(t *testing.T) {
		requireIsolationRefusal(t, provisioner, provisionerErrs, ciDeliveryPull(), "")
	})
	t.Run("control: Dispatch's grant without its CI binding refused the pull", func(t *testing.T) {
		conn, errs := connectIsolationStatic(t, url, withoutBinding)
		requireIsolationRefusal(t, conn, errs, ciDeliveryPull(), "")
	})
	after := h.consumer(t, topology.CIEventsStream, topology.DispatchCIDeliveryDurable)
	require.Equal(t, nats.DeliverAllPolicy, after.DeliverPolicy, "a refused create changed the durable")
	require.Equal(t, 1, after.MaxAckPending, "a refused create changed the durable")
}
