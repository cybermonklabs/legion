//go:build unix

package processor_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The receiver's deliveries, stored and then processed to their end by a real processor (R4's
// copies, ids and sender ids, with R7): each test sends through a real receiver on the rig's
// stores, requires what the receiver stored, and only then starts the processor.

// sendSlackID sends slackEvent with id as its event_id to the receiver's Slack route, which must
// answer 200.
func sendSlackID(t *testing.T, to *intaketest.Receiver, id string) {
	t.Helper()
	requireAnswered(t, http.StatusOK, sendSlack(t, to, slackBody(t, id), time.Now()), "the Slack event")
}

// awaitProcessed starts a real processor on the rig and waits until it has acknowledged each
// stored delivery, which it must have published.
func awaitProcessed(t *testing.T, rig *proctest.Rig) {
	t.Helper()
	rig.StartProcessor(t, proctest.ProcessorSetup{})
	testwait.Until(t, "real processor to acknowledge each delivery", func() (uint64, bool) { n := rig.Stored(t); return n, n == 0 })
	require.NotEmpty(t, rig.Published(t), "the real processor acknowledged without publishing")
}

func TestARedeliveryWithinTheDuplicateWindowAddsNoCopy(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	served := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	for range 2 {
		status := intaketest.Send(t, intaketest.GitHubRequest(t, served.URL(t, delivery.GitHub), "issue_comment", "github-twice", intaketest.GitHubFixture(t, "issue-comment-created.json"), nil))
		require.Equal(t, http.StatusOK, status)
		sendSlackID(t, served, "slack-twice")
	}
	require.Equal(t, uint64(2), rig.Stored(t))
	for _, route := range delivery.Routes() {
		require.Equal(t, int64(1), intaketest.Count(served.Metrics, receiver.DeliveriesMetric, map[string]string{"route": string(route), "outcome": "duplicate"}))
	}
	awaitProcessed(t, rig)
}

// The receiver's half of this test, both deliveries stored, is the receiver package's test of the
// same name; this one also processes both.
func TestEqualIdsOnTheTwoRoutesAreBothStored(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	served := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	status := intaketest.Send(t, intaketest.GitHubRequest(t, served.URL(t, delivery.GitHub), "issue_comment", "equal", intaketest.GitHubFixture(t, "issue-comment-created.json"), nil))
	require.Equal(t, http.StatusOK, status)
	sendSlackID(t, served, "equal")
	require.Equal(t, uint64(2), rig.Stored(t))
	awaitProcessed(t, rig)
}

func TestIdsThatDifferOnlyInATrailingSpaceAreBothStored(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	served := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	for _, id := range []string{"trailing", "trailing "} {
		sendSlackID(t, served, id)
	}
	require.Equal(t, uint64(2), rig.Stored(t))
	awaitProcessed(t, rig)
}

func TestASenderIdAbove64KiBIsStoredAndProcessed(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	served := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	id := strings.Repeat("L", 70<<10)
	sendSlackID(t, served, id)
	msg, err := rig.JS.GetLastMsg(bus.IntakeDeliveriesStream, delivery.Filter(delivery.Slack))
	require.NoError(t, err)
	d, err := delivery.Read(testnats.Context(t), &nats.Msg{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}, nil)
	require.NoError(t, err)
	require.Equal(t, id, d.SenderID)
	awaitProcessed(t, rig)
}

func TestAnySenderIdIsStoredUnderItsToken(t *testing.T) {
	t.Parallel()
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", hold), func(t *testing.T) {
			rig := proctest.NewRig(t)
			served := rig.StartReceiver(t, intaketest.ReceiverSetup{})
			ids := []string{"a.b", "a b", "*", ">", strings.Repeat("s", 300)}
			for _, id := range ids {
				sendSlackID(t, served, id)
			}
			require.Equal(t, uint64(len(ids)), rig.Stored(t))
			if !hold {
				awaitProcessed(t, rig)
				return
			}
			rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refusedForGood})
			testwait.Until(t, "real processor to hold each permanently refused delivery", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == len(ids) })
			for _, id := range ids {
				body := slackBody(t, id)
				d := intaketest.Delivery(delivery.Slack, id, body)
				require.Contains(t, rig.HeldKeys(t), delivery.MessageID(intaketest.Identity(t, d.Route, d.SenderID, d.Digest)))
			}
		})
	}
}
