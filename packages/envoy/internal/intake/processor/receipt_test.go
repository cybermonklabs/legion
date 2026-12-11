//go:build unix

package processor_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const missingCallbackLine = "intake slack callback without event id"

// Expected body tokens are calculated independently of the identity constructor.
func bodyReceiptToken(body []byte) string {
	sum := sha256.Sum256(body)
	return "body" + hex.EncodeToString(sum[:])[:28]
}

func bodyReceiptObject(large bool) []byte {
	padding := "raw bytes"
	if large {
		padding = strings.Repeat("x", delivery.InlineLimit+1024)
	}
	return []byte(`{"type":"app_rate_limited","padding":"` + padding + `"}`)
}

func callbackIDField(t testing.TB, field string) []byte {
	t.Helper()
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(slackEvent), &payload))
	delete(payload, "event_id")
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	if field != "" {
		encoded = append(encoded[:len(encoded)-1], []byte(","+field+"}")...)
	}
	return encoded
}

func requireNoReceiptState(t testing.TB, rig *proctest.Rig) {
	t.Helper()
	require.Empty(t, rig.HeldKeys(t), "a control receipt entered held processing")
	require.Empty(t, pendingCopies(t, rig), "a Slack receipt entered GitHub pending")
}

func TestBodyTokenReceiptsKeepTheirRawIdentity(t *testing.T) {
	t.Parallel()
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprintf("object=%t", large), func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
			first := bodyReceiptObject(large)
			// A distinct serialization of the same object is a distinct receipt.
			second := append([]byte(" \n"), first...)
			literal := bodyReceiptToken(first)
			supplied := slackBody(t, literal)
			for _, body := range [][]byte{first, first, second, supplied} {
				requireStored(t, sendSlack(t, at, body, time.Now()), "the signed Slack object")
			}
			require.EqualValues(t, 3, rig.Stored(t))
			require.NotEqual(t, literal, bodyReceiptToken(second))
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			for i, msg := range intaketest.Take(t, rig.JS, delivery.Slack, 3) {
				body := [][]byte{first, second, supplied}[i]
				d, err := delivery.Read(t.Context(), msg, objects)
				require.NoError(t, err)
				require.Equal(t, body, d.Body)
				token := bodyReceiptToken(body)
				if i == 2 {
					require.Equal(t, literal, d.SenderID)
					token = bus.SenderToken(literal)
					require.NotEqual(t, literal, token)
				} else {
					require.Empty(t, d.SenderID)
				}
				require.Equal(t, "slack."+token, msg.Header.Get(natsgo.MsgIdHdr))
				require.Equal(t, bus.IntakeDeliverySubjects+".slack."+token+"."+d.Attempt, msg.Subject)
				if d.Object != "" {
					require.Equal(t, "slack."+token+"."+d.Digest+"."+d.Attempt, d.Object)
				}
			}
			p := rig.StartProcessor(t, proctest.ProcessorSetup{})
			awaitAcknowledged(t, rig)
			awaitObjects(t, rig, 0)
			require.EqualValues(t, 3, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
			requireEachOnce(t, rig, []string{listenerKey(delivery.Slack, literal, slackTopic(t))})
			requireNoReceiptState(t, rig)
		})
	}
	for _, route := range delivery.Routes() {
		t.Run("supplied wire encoding/"+string(route), func(t *testing.T) {
			d := intaketest.Delivery(route, "supplied id ", bytes.Repeat([]byte("x"), delivery.InlineLimit+1))
			msg, err := d.Message()
			require.NoError(t, err)
			prefix := string(route) + "." + bus.SenderToken(d.SenderID)
			require.Equal(t, bus.IntakeDeliverySubjects+"."+prefix+"."+d.Attempt, msg.Subject)
			require.Equal(t, prefix, msg.Header.Get(natsgo.MsgIdHdr))
			require.Equal(t, prefix+"."+d.Digest+"."+d.Attempt, d.Object)
		})
	}
	t.Run("failure log deduplication by body token", receiptFailureDeduplication)
}

func TestTheProcessorRejectsInvalidReceiptVariants(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"body token on GitHub", "body token with supplied ID", "hex token with empty ID", "wrong digest prefix"} {
		t.Run(variant, func(t *testing.T) {
			rig := stateRig(t)
			d := intaketest.Delivery(delivery.Slack, "", []byte(`{"type":"app_rate_limited"}`))
			msg, err := d.Message()
			require.NoError(t, err)
			token, route := bodyReceiptToken(d.Body), "slack"
			switch variant {
			case "body token on GitHub":
				route = "github"
			case "body token with supplied ID":
				msg.Data = append([]byte("8:supplied"), d.Body...)
			case "hex token with empty ID":
				token = bus.SenderToken("a supplied ID")
			case "wrong digest prefix":
				token = "body" + strings.Repeat("0", 28)
				require.NotEqual(t, bodyReceiptToken(d.Body), token)
			}
			msg.Subject = bus.IntakeDeliverySubjects + "." + route + "." + token + "." + d.Attempt
			msg.Header.Set(natsgo.MsgIdHdr, route+"."+token)
			_, err = rig.JS.PublishMsg(msg)
			require.NoError(t, err)
			p := rig.StartProcessor(t, proctest.ProcessorSetup{})
			awaitAcknowledged(t, rig)
			require.EqualValues(t, 1, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed}))
			require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
			require.Empty(t, rig.PublicationIDs(t))
			lines := intaketest.LinesOf(t, rig.Logs, processor.MalformedLine)
			require.Len(t, lines, 1)
			require.Equal(t, msg.Subject, lines[0]["subject"])
			require.NotEmpty(t, lines[0]["error"])
			require.NotContains(t, lines[0], "delivery", "unvalidated bytes must not invent a receipt")
			requireNoReceiptState(t, rig)
		})
	}
}

func TestASlackObjectWithoutAnEventIDIsAcknowledgedWithoutPublishing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		body       []byte
		diagnostic bool
	}{
		{"app_rate_limited", bodyReceiptObject(false), false},
		{"empty object", []byte(`{}`), false},
		{"absent", callbackIDField(t, ""), true},
		{"number", callbackIDField(t, `"event_id":7`), true},
		{"null", callbackIDField(t, `"event_id":null`), true},
		{"empty", callbackIDField(t, `"event_id":""`), true},
		{"wrong case", callbackIDField(t, `"Event_ID":"wrong"`), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			requireStored(t, sendSlack(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), row.body, time.Now()), row.name)
			p := rig.StartProcessor(t, proctest.ProcessorSetup{})
			awaitAcknowledged(t, rig)
			require.EqualValues(t, 1, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed}))
			require.Empty(t, rig.PublicationIDs(t))
			requireNoReceiptState(t, rig)
			lines := intaketest.LinesOf(t, rig.Logs, missingCallbackLine)
			if row.diagnostic {
				require.Len(t, lines, 1)
				require.Equal(t, "INFO", lines[0]["level"])
				require.Equal(t, bodyReceiptToken(row.body), lines[0]["delivery"])
			} else {
				require.Empty(t, lines)
			}
		})
	}
	t.Run("exact case wins beside conflicting case", func(t *testing.T) {
		rig := stateRig(t)
		body := callbackIDField(t, `"event_id":"exact","Event_ID":"conflict"`)
		requireStored(t, sendSlack(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), body, time.Now()), "supplied ID")
		rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		requireEachOnce(t, rig, []string{listenerKey(delivery.Slack, "exact", slackTopic(t))})
		require.Empty(t, intaketest.LinesOf(t, rig.Logs, missingCallbackLine))
	})
	t.Run("acknowledgement response fails once in one handling", callbackAcknowledgementRetry)
}

func callbackAcknowledgementRetry(t *testing.T) {
	rig := stateRig(t, intaketest.DuplicateWindow(time.Second))
	body := callbackIDField(t, "")
	requireStored(t, sendSlack(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), body, time.Now()), "callback")
	proxy := proctest.StartWireProxy(t, rig.URL)
	p := rig.NewProcessor(t, proctest.ProcessorSetup{URL: proxy.URL()})
	conn := testnats.Connect(t, proxy.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	msg := intaketest.Take(t, js, delivery.Slack, 1)[0]
	try := processor.HandlingForTest(p.Processor, delivery.Slack, msg)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var once sync.Once
	proxy.Set(nil, func(request *natsgo.Msg, _ []byte) {
		if strings.HasPrefix(request.Subject, "$JS.ACK.") && string(request.Data) == "+ACK" {
			once.Do(func() { cancel(); <-release })
		}
	})
	// The server really committed the acknowledgement; its reply is delayed
	// until this handling observes cancellation of that one request.
	require.ErrorIs(t, try(ctx), context.Canceled)
	lines := intaketest.LinesOf(t, rig.Logs, "intake acknowledgement failed")
	require.Len(t, lines, 1)
	require.Equal(t, bodyReceiptToken(body), lines[0]["delivery"])
	letGo()
	proxy.Set(nil, nil)
	require.NoError(t, try(t.Context()))
	require.Len(t, intaketest.LinesOf(t, rig.Logs, missingCallbackLine), 1)
	require.EqualValues(t, 1, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
	require.Empty(t, rig.PublicationIDs(t))
	requireNoReceiptState(t, rig)
	// A new handling of a later stored copy may diagnose it again.
	afterTheWindow(time.Second)
	d := intaketest.Delivery(delivery.Slack, "", body)
	storeAttempt(t, rig, d)
	next := intaketest.Take(t, js, delivery.Slack, 1)[0]
	require.NoError(t, processor.HandlingForTest(p.Processor, delivery.Slack, next)(t.Context()))
	require.Len(t, intaketest.LinesOf(t, rig.Logs, missingCallbackLine), 2)
}

func TestAHeldSlackNonObjectBodyIsAFailedTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body []byte
	}{
		{"null", []byte("null")}, {"array", []byte("[]")}, {"malformed", []byte(`{"type":`)},
		{"object-backed array", []byte(`["` + strings.Repeat("x", delivery.InlineLimit+1024) + `"]`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			clk := clocktest.New(time.Now().UTC())
			d := intaketest.Delivery(delivery.Slack, "held-"+row.name, row.body)
			d.Event = "event_callback"
			d.Received = clk.Now()
			if d.Object != "" {
				objects, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
				require.NoError(t, err)
				require.NoError(t, objects.Put(t.Context(), d.Object, d.Body))
				d.Body = nil
			}
			r := held.Record{Delivery: d, Reason: held.ReasonRefused, Tries: 3, NextTry: clk.Now()}
			var encoded bytes.Buffer
			require.NoError(t, gob.NewEncoder(&encoded).Encode(r))
			kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
			require.NoError(t, err)
			key := held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
			_, err = kv.Put(key, encoded.Bytes())
			require.NoError(t, err)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
			report, err := p.TryHeld(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, report.Tried)
			require.Zero(t, report.Published)
			records, err := p.HeldRecords(t.Context())
			require.NoError(t, err)
			require.Len(t, records, 1)
			require.Equal(t, r.Tries+1, records[0].Tries)
			require.True(t, clk.Now().Add(held.Backoff(r.Tries+1)).Equal(records[0].NextTry))
			require.Equal(t, r.Delivery, records[0].Delivery)
			require.EqualValues(t, 1, intaketest.Count(p.Metrics, held.HeldMetric, map[string]string{"route": "slack", "reason": held.ReasonRefused}))
			answer := httptest.NewRecorder()
			admin.NewServer("127.0.0.1:0", p).Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/admin/held", nil))
			require.Equal(t, http.StatusOK, answer.Code)
			var listed []held.Record
			require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &listed))
			require.Len(t, listed, 1)
			require.Equal(t, r.Tries+1, listed[0].Tries)
			if d.Object != "" {
				require.Equal(t, row.body, readObject(t, rig, d.Object))
			}
			lines := intaketest.LinesOf(t, rig.Logs, "intake held try")
			require.Len(t, lines, 1)
			require.Equal(t, d.SenderID, lines[0]["delivery"])
			require.Equal(t, r.Reason, lines[0]["reason"])
			require.Empty(t, rig.PublicationIDs(t))
			require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, nil))
		})
	}
}
