package receiver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/stretchr/testify/require"
)

func sendSlackID(t *testing.T, rig *routeRig, id string) {
	t.Helper()
	var event map[string]any
	require.NoError(t, json.Unmarshal([]byte(slackEvent), &event))
	event["event_id"] = id
	body, err := json.Marshal(event)
	require.NoError(t, err)
	answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
	require.Equal(t, 200, answer.Code, answer.Body.String())
}

func awaitProcessed(t *testing.T, rig *intaketest.Rig) {
	t.Helper()
	rig.StartProcessor(t, intaketest.ProcessorSetup{})
	testwait.Until(t, "real processor to acknowledge each delivery", func() (uint64, bool) { n := rig.Stored(t); return n, n == 0 })
	require.NotEmpty(t, rig.Published(t), "the real processor acknowledged without publishing")
}

func TestARedeliveryWithinTheDuplicateWindowAddsNoCopy(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	for range 2 {
		answer := served.serve(intaketest.GitHubRequest(t, "/webhook/github", "issue_comment", "github-twice", intaketest.GitHubFixture(t, "issue-comment-created.json"), nil))
		require.Equal(t, 200, answer.Code)
		sendSlackID(t, served, "slack-twice")
	}
	require.Equal(t, uint64(2), rig.Stored(t))
	for _, route := range delivery.Routes() {
		require.Equal(t, int64(1), intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{"route": string(route), "outcome": "duplicate"}))
	}
	awaitProcessed(t, rig)
}

func TestIdsThatDifferOnlyInATrailingSpaceAreBothStored(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	for _, id := range []string{"trailing", "trailing "} {
		sendSlackID(t, served, id)
	}
	require.Equal(t, uint64(2), rig.Stored(t))
	awaitProcessed(t, rig)
}

func TestASenderIdAbove64KiBIsStoredAndProcessed(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	id := strings.Repeat("L", 70<<10)
	sendSlackID(t, served, id)
	msg, err := rig.JS.GetLastMsg(natsgrant.IntakeDeliveriesStream, delivery.Filter(delivery.Slack))
	require.NoError(t, err)
	d, err := delivery.Read(testnats.Context(t), &nats.Msg{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}, nil)
	require.NoError(t, err)
	require.Equal(t, id, d.SenderID)
	awaitProcessed(t, rig)
}

type refusedEnvelope struct{}

func (refusedEnvelope) PublishEachWithin(context.Context, contracts.Envelope, func(string, bool, bool)) error {
	return fmt.Errorf("%w: test grant refuses this envelope", bus.ErrRefused)
}

func TestAnySenderIdIsStoredUnderItsToken(t *testing.T) {
	t.Parallel()
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", hold), func(t *testing.T) {
			rig, served := realReceiver(t, nil)
			ids := []string{"a.b", "a b", "*", ">", strings.Repeat("s", 300)}
			for _, id := range ids {
				sendSlackID(t, served, id)
			}
			require.Equal(t, uint64(len(ids)), rig.Stored(t))
			if !hold {
				awaitProcessed(t, rig)
				return
			}
			rig.StartProcessor(t, intaketest.ProcessorSetup{Publisher: func(processor.Publisher) processor.Publisher { return refusedEnvelope{} }})
			testwait.Until(t, "real processor to hold each permanently refused delivery", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == len(ids) })
			for _, id := range ids {
				require.Contains(t, rig.HeldKeys(t), delivery.MessageID(delivery.Slack, id))
			}
		})
	}
}
