//go:build unix

package processor_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slackBody is slackEvent with eventID as its event_id.
func slackBody(t testing.TB, eventID string) []byte {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(slackEvent), &body))
	body["event_id"] = eventID
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return encoded
}

// slackTopic is the one topic slackEvent's envelope is published on, whatever its event_id.
func slackTopic(t testing.TB) string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(slackEvent), &body))
	items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: body, EventID: "e", TraceID: "t"})
	require.Len(t, items, 1, "slackEvent maps to more than one envelope")
	return items[0].Topic
}

// sendSlack sends body to the receiver's Slack route, signed at at, and answers the status.
func sendSlack(t testing.TB, to *intaketest.Receiver, body []byte, at time.Time) int {
	t.Helper()
	return intaketest.Send(t, intaketest.SlackRequest(t, to.URL(t, delivery.Slack), body, at))
}

// githubTopics is each topic d's envelopes are published on, in order.
func (d githubDelivery) topics(t testing.TB) []string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	var topics []string
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: d.event, Delivery: d.id, Body: body, EventID: "e", TraceID: "t"}, "@legion") {
		topics = append(topics, item.Topic)
	}
	require.NotEmpty(t, topics, "the delivery %s of %s maps to no envelope", d.id, d.event)
	return topics
}

// listenerKey is the publication id the listener of main 24c187a8f3ea stores an envelope of
// route's delivery from senderID under on topic, spelled as that build spells it
// (bus.ForwardMsgID over the dedupe key <route>.<sender's id>): the route, a dot, the sender's id
// whole, a colon and the topic.
func listenerKey(route delivery.Route, senderID, topic string) string {
	return string(route) + "." + senderID + ":" + topic
}

// tokenKey is the publication id of an envelope whose listener key would not fit in a header:
// the route, a colon, "token", a colon, the sender's token, a colon and the topic.
func tokenKey(route delivery.Route, senderID, topic string) string {
	return string(route) + ":token:" + bus.SenderToken(senderID) + ":" + topic
}

// requireEachOnce requires that the notification stream holds exactly ids, each under one
// message.
func requireEachOnce(t testing.TB, rig *proctest.Rig, ids []string) {
	t.Helper()
	got := rig.PublicationIDs(t)
	for _, id := range ids {
		require.Equal(t, 1, got[id], "the envelope %.120q was stored %d times", id, got[id])
	}
	require.Len(t, got, len(ids), "the notification stream holds envelopes under other ids: %d ids, want %d", len(got), len(ids))
}

// afterTheWindow waits out a stream's own duplicate window of window, which the server keeps on
// its own clock.
func afterTheWindow(window time.Duration) {
	time.Sleep(window + 500*time.Millisecond) // The stream's own duplicate window, on its clock.
}

// awaitStored waits until the delivery stream holds n deliveries.
func awaitStored(t testing.TB, rig *proctest.Rig, n uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d deliveries stored", n), func() (uint64, bool) { got := rig.Stored(t); return got, got == n })
}

// notificationWindow shortens ENVOY_NOTIFICATIONS' duplicate window to window, so a row can stand
// a copy past the 72 hours the stream remembers a publication id for.
func notificationWindow(t testing.TB, rig *proctest.Rig, window time.Duration) {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.Duplicates = window
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err, "shorten the notification stream's duplicate window")
}

// storedMsgIDs is the Nats-Msg-Id of each message the notification stream holds, in stream order.
func storedMsgIDs(t testing.TB, rig *proctest.Rig) []string {
	t.Helper()
	var ids []string
	for _, msg := range rig.Published(t) {
		ids = append(ids, msg.Header.Get(natsgo.MsgIdHdr))
	}
	return ids
}

// requireAnswered requires status, the answer to what.
func requireAnswered(t testing.TB, want, status int, what string) {
	t.Helper()
	require.Equal(t, want, status, "%s was answered %d (%s)", what, status, http.StatusText(status))
}
