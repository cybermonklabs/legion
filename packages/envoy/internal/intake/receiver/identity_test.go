package receiver_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

// Expected tokens deliberately do not call the production identity constructor.
func expectedBodyToken(body []byte) string {
	sum := sha256.Sum256(body)
	return "body" + hex.EncodeToString(sum[:])[:28]
}

func TestSignedSlackObjectsWithoutExactCaseStringEventIDStoreUnderBodyToken(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/slack/identity-objects.json")
	require.NoError(t, err)
	var cases []struct {
		Name string
		Body json.RawMessage
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.Len(t, cases, 6)
	for _, row := range cases {
		t.Run(row.Name, func(t *testing.T) {
			rig, _ := realReceiver(t, nil)
			store, err := receiver.NATSStore(rig.JS)
			require.NoError(t, err)
			var readBack atomic.Bool
			served := newRouteRig(t, func(c *receiver.Config) {
				c.Store = storeOps{Store: store, publish: func(ctx context.Context, msg *nats.Msg) (bool, error) {
					duplicate, err := store.Publish(ctx, msg)
					if err != nil {
						return false, err
					}
					read, err := delivery.Read(ctx, msg, nil)
					if err != nil {
						return false, err
					}
					if !bytes.Equal(read.Body, row.Body) {
						return false, errors.New("stored body differs")
					}
					readBack.Store(true)
					return duplicate, nil
				}}
			})
			answer, readBackFirst := served.serveAfter(intaketest.SlackRequest(t, "/webhook/slack", row.Body, time.Now()), &readBack)
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			require.True(t, readBackFirst, "2xx must follow storage and whole readback")
			require.EqualValues(t, 1, rig.Stored(t))
			msg := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
			d, err := delivery.Read(testnats.Context(t), msg, nil)
			require.NoError(t, err)
			require.Empty(t, d.SenderID)
			require.Equal(t, []byte(row.Body), d.Body)
			token := expectedBodyToken(row.Body)
			require.Equal(t, "envoy.intake.deliveries.slack."+token+"."+d.Attempt, msg.Subject)
			require.Equal(t, "slack."+token, msg.Header.Get(nats.MsgIdHdr))
			require.True(t, strings.HasPrefix(string(msg.Data), "0:"))
		})
	}
}

func TestSlackStringFieldsKeepExactCaseAndLastValue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, event, sender, challenge string
		verify                               bool
	}{
		{name: "absent", body: `{}`},
		{name: "capitalized control keys are stored", body: `{"Type":"url_verification","Challenge":"c"}`},
		{name: "null", body: `{"type":null,"event_id":null}`},
		{name: "number", body: `{"type":123,"event_id":123}`},
		{name: "numeric type with supplied ID is stored", body: `{"type":123,"event_id":"Ev"}`, sender: "Ev"},
		{name: "overflowing event ID uses body token", body: `{"type":"event_callback","event_id":1e1000}`, event: "event_callback"},
		{name: "overflowing nested number is valid JSON", body: `{"type":"event_callback","event_id":"Ev","extra":{"number":1e1000}}`, event: "event_callback", sender: "Ev"},
		{name: "boolean", body: `{"type":true,"event_id":false}`},
		{name: "object and array", body: `{"type":{"nested":true},"event_id":["private"]}`},
		{name: "strings last", body: `{"type":{},"type":"event_callback","event_id":123,"event_id":"last"}`, event: "event_callback", sender: "last"},
		{name: "nonstrings last", body: `{"type":"url_verification","type":null,"event_id":"first","event_id":[]}`},
		{name: "different case does not overwrite", body: `{"type":"event_callback","Type":"url_verification","event_id":"exact","Event_ID":"other"}`, event: "event_callback", sender: "exact"},
		{name: "escaped keys and strings", body: `{"ty\u0070e":"event\u005fcallback","event\u005fid":"escaped\u002did"}`, event: "event_callback", sender: "escaped-id"},
		{name: "unknown nested values", body: `{"type":"event_callback","event_id":"nested","extra":{"array":[null,123,true,{"type":"url_verification"}]}}`, event: "event_callback", sender: "nested"},
		{name: "type with edge white space is stored without its event", body: `{"type":" event_callback","event_id":"EvProbe1"}`, sender: "EvProbe1"},
		{name: "type with a line break is stored without its event", body: `{"type":"a\nb","event_id":"EvProbe2"}`, sender: "EvProbe2"},
		{name: "type above a header block is stored without its event", body: `{"type":"` + strings.Repeat("t", 70<<10) + `","event_id":"EvProbe3"}`, sender: "EvProbe3"},
		{name: "challenge absent", body: `{"type":"url_verification"}`, verify: true},
		{name: "challenge wrong case", body: `{"type":"url_verification","Challenge":"private"}`, verify: true},
		{name: "challenge null", body: `{"type":"url_verification","challenge":null}`, verify: true},
		{name: "numeric challenge echoes its JSON value", body: `{"type":"url_verification","challenge":123}`, verify: true, challenge: "123"},
		{name: "challenge boolean", body: `{"type":"url_verification","challenge":false}`, verify: true, challenge: "false"},
		{name: "challenge object", body: `{"type":"url_verification","challenge":{"private":true}}`, verify: true, challenge: `{"private":true}`},
		{name: "challenge array", body: `{"type":"url_verification","challenge":["private"]}`, verify: true, challenge: `["private"]`},
		{name: "challenge string last", body: `{"type":"ignored","type":"url_verification","challenge":null,"challenge":"last"}`, verify: true, challenge: `"last"`},
		{name: "challenge nonstring last", body: `{"type":"url_verification","challenge":"first","challenge":[]}`, verify: true, challenge: "[]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRouteRig(t, nil)
			var stored delivery.Delivery
			var storedMessage *nats.Msg
			rig.store.publish = func(ctx context.Context, msg *nats.Msg) (bool, error) {
				storedMessage = msg
				var err error
				stored, err = delivery.Read(ctx, msg, nil)
				return false, err
			}
			answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", []byte(row.body), time.Now()))
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			if row.verify {
				challenge := row.challenge
				if challenge == "" {
					challenge = "null"
				}
				require.JSONEq(t, `{"challenge":`+challenge+`}`, answer.Body.String())
				require.Empty(t, rig.store.Calls(), "URL verification must not be stored")
			} else {
				require.Len(t, rig.store.Calls(), 1)
				require.Equal(t, row.event, stored.Event)
				require.Equal(t, row.sender, stored.SenderID)
				require.Equal(t, []byte(row.body), stored.Body)
				token := expectedBodyToken([]byte(row.body))
				if row.sender != "" {
					token = bus.SenderToken(row.sender)
				}
				require.Equal(t, "slack."+token, storedMessage.Header.Get(nats.MsgIdHdr))
				require.Equal(t, "envoy.intake.deliveries.slack."+token+"."+stored.Attempt, storedMessage.Subject)
			}
		})
	}
}

func TestSignedSlackNonObjectsAndMalformedJSONGet400(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"type":`, "null", "[]", `"text"`, "123", "true", "false", `{"extra":{"invalid":}}`, `{"extra":[1,]}`, `{} null`} {
		t.Run(raw, func(t *testing.T) {
			rig, served := realReceiver(t, nil)
			body := []byte(raw)
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
			require.Equal(t, http.StatusBadRequest, answer.Code)
			require.EqualValues(t, 0, rig.Stored(t))
			require.Empty(t, rig.Objects(t))
			require.EqualValues(t, 1, intaketest.Count(served.registry, receiver.RefusalsMetric, map[string]string{"route": "slack", "hook": "", "reason": "bad_request"}))
			lines := intaketest.LinesOf(t, served.logs, receiver.RefusedLine)
			require.Len(t, lines, 1)
			require.Equal(t, expectedBodyToken(body), lines[0]["sender_id"])
			require.Equal(t, "bad_request", lines[0]["reason"])
			quotedBody, err := json.Marshal(raw)
			require.NoError(t, err)
			require.NotContains(t, served.logs.String(), string(quotedBody), "no attribute may contain the body string")
			require.NotContains(t, served.logs.String(), `"body":`)
			for _, absent := range []bool{false, true} {
				answer = served.serve(badlySigned[delivery.Slack](t, "/webhook/slack", body, absent))
				require.Equal(t, http.StatusUnauthorized, answer.Code, "signature verification precedes parsing")
			}
			require.EqualValues(t, 0, rig.Stored(t))
			// GitHub's signed bytes remain opaque, including malformed JSON.
			require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "opaque", body, nil)).Code)
			msg := intaketest.Take(t, rig.JS, delivery.GitHub, 1)[0]
			d, err := delivery.Read(testnats.Context(t), msg, nil)
			require.NoError(t, err)
			require.Equal(t, body, d.Body)
		})
	}
}

func TestMissingIDSlackDeliveriesUseDisjointBodyTokens(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	first := []byte(`{"type":"app_rate_limited","team_id":"TA"}`)
	second := []byte(`{"type":"app_rate_limited","team_id":"TB"}`)
	token := expectedBodyToken(first)
	require.NotEqual(t, token, expectedBodyToken(second))
	literal, err := json.Marshal(map[string]string{"type": "event_callback", "event_id": token})
	require.NoError(t, err)
	for _, body := range [][]byte{first, first, second, literal} {
		require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	}
	require.EqualValues(t, 3, rig.Stored(t))
	require.EqualValues(t, 1, intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{"route": "slack", "outcome": "duplicate"}))
	for i, msg := range intaketest.Take(t, rig.JS, delivery.Slack, 3) {
		body := [][]byte{first, second, literal}[i]
		d, err := delivery.Read(testnats.Context(t), msg, nil)
		require.NoError(t, err)
		require.Equal(t, body, d.Body)
		want := expectedBodyToken(body)
		if i == 2 {
			require.Equal(t, token, d.SenderID)
			want = bus.SenderToken(token)
			require.NotEqual(t, token, want)
		} else {
			require.Empty(t, d.SenderID)
		}
		require.Equal(t, "slack."+want, msg.Header.Get(nats.MsgIdHdr))
		require.Equal(t, "envoy.intake.deliveries.slack."+want+"."+d.Attempt, msg.Subject)
	}
}

func TestObjectBackedMissingIDSlackBodyRoundTripsAndDeletes(t *testing.T) {
	t.Parallel()
	for _, timeout := range []bool{false, true} {
		name := "duplicate and definitive refusal"
		if timeout {
			name = "late acknowledgement retains object"
		}
		t.Run(name, func(t *testing.T) {
			rig, served := realReceiver(t, nil, intaketest.DeliveriesMessages(1))
			store, err := receiver.NATSStore(rig.JS)
			require.NoError(t, err)
			if timeout {
				served = newRouteRig(t, func(c *receiver.Config) {
					c.Store = storeOps{Store: store, publish: func(ctx context.Context, msg *nats.Msg) (bool, error) {
						_, err := store.Publish(ctx, msg)
						if err != nil {
							return false, err
						}
						return false, context.DeadlineExceeded
					}}
				})
			}
			stream := "OBJ_" + bus.IntakeBodiesBucket
			purges, err := rig.Conn.SubscribeSync("$JS.API.STREAM.PURGE." + stream)
			require.NoError(t, err)
			defer purges.Unsubscribe()
			require.NoError(t, rig.Conn.Flush())
			body := paddedBody(600 << 10)
			require.Greater(t, len(body), 512<<10)
			require.LessOrEqual(t, len(body), 1<<20)
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
			status := http.StatusOK
			if timeout {
				status = http.StatusServiceUnavailable
			}
			require.Equal(t, status, answer.Code, answer.Body.String())
			require.EqualValues(t, 1, rig.Stored(t))
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			msg := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
			d, err := delivery.Read(testnats.Context(t), msg, objects)
			require.NoError(t, err)
			require.Empty(t, d.SenderID)
			require.Equal(t, body, d.Body)
			sum := sha256.Sum256(body)
			digest := hex.EncodeToString(sum[:])
			token := expectedBodyToken(body)
			require.Equal(t, digest, d.Digest)
			require.Equal(t, "slack."+token+"."+digest+"."+d.Attempt, d.Object)
			require.Equal(t, "envoy.intake.deliveries.slack."+token+"."+d.Attempt, msg.Subject)
			require.Equal(t, "slack."+token, msg.Header.Get(nats.MsgIdHdr))
			before, err := rig.JS.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: "$O." + bus.IntakeBodiesBucket + ".>"})
			require.NoError(t, err)
			if !timeout {
				require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
				require.EqualValues(t, 1, intaketest.Count(served.registry, receiver.DeliveriesMetric, map[string]string{"route": "slack", "outcome": "duplicate"}))
				other := append([]byte(nil), body...)
				other[len(other)-3] = 'y'
				require.NotEqual(t, token, expectedBodyToken(other))
				require.Equal(t, http.StatusServiceUnavailable, served.serve(intaketest.SlackRequest(t, "/webhook/slack", other, time.Now())).Code)
				require.EqualValues(t, 1, rig.Stored(t))
			}
			after, err := rig.JS.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: "$O." + bus.IntakeBodiesBucket + ".>"})
			require.NoError(t, err)
			require.Equal(t, before.State.Subjects, after.State.Subjects, "own-attempt cleanup must leave no extra chunk or metadata subject")
			require.Equal(t, before.State.Msgs, after.State.Msgs)
			require.Equal(t, []string{d.Object}, rig.Objects(t))
			read, err := objects.GetBytes(d.Object, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Equal(t, body, read, "cleanup must preserve the original attempt")
			require.NoError(t, rig.Conn.Flush())
			pending, _, err := purges.Pending()
			require.NoError(t, err)
			want := 4
			if timeout {
				want = 0
			}
			require.Equal(t, want, pending)
			for i := range pending {
				msg, err := purges.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				var purge nats.StreamPurgeRequest
				require.NoError(t, json.Unmarshal(msg.Data, &purge))
				if i%2 == 0 {
					require.Contains(t, purge.Subject, ".C.")
					require.Zero(t, purge.Sequence)
				} else {
					require.Contains(t, purge.Subject, ".M.")
					require.Positive(t, purge.Sequence)
				}
			}
		})
	}
}
