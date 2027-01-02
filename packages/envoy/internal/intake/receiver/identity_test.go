package receiver_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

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
			rig := newRouteRig(t, nil)
			answer := rig.serve(intaketest.SlackRequest(t, "/webhook/slack", row.Body, time.Now()))
			require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
			messages := rig.store.Calls()
			require.Len(t, messages, 1)
			d, err := delivery.Read(messages[0])
			require.NoError(t, err)
			require.Equal(t, []byte(row.Body), d.Body)
			token := expectedBodyToken(row.Body)
			require.Equal(t, token, d.ID())
			require.Equal(t, token, messages[0].Attributes[delivery.AttrID])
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
		{name: "type with edge white space", body: `{"type":" event_callback","event_id":"EvProbe1"}`, event: " event_callback", sender: "EvProbe1"},
		{name: "type with a line break", body: `{"type":"a\nb","event_id":"EvProbe2"}`, event: "a\nb", sender: "EvProbe2"},
		{name: "long type", body: `{"type":"` + strings.Repeat("t", 70<<10) + `","event_id":"EvProbe3"}`, event: strings.Repeat("t", 70<<10), sender: "EvProbe3"},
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
				messages := rig.store.Calls()
				require.Len(t, messages, 1)
				stored, err := delivery.Read(messages[0])
				require.NoError(t, err)
				require.Equal(t, row.event, stored.Event())
				require.Equal(t, []byte(row.body), stored.Body)
				id := row.sender
				if id == "" {
					id = expectedBodyToken([]byte(row.body))
				}
				require.Equal(t, id, stored.ID())
				require.Equal(t, id, messages[0].Attributes[delivery.AttrID])
			}
		})
	}
}

func TestSignedSlackNonObjectsAndMalformedJSONGet400(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"type":`, "null", "[]", `"text"`, "123", "true", "false", `{"extra":{"invalid":}}`, `{"extra":[1,]}`, `{} null`} {
		t.Run(raw, func(t *testing.T) {
			served := newRouteRig(t, nil)
			body := []byte(raw)
			answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now()))
			require.Equal(t, http.StatusBadRequest, answer.Code)
			require.Empty(t, served.store.Calls())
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
			require.Empty(t, served.store.Calls())
			require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "opaque", body, nil)).Code)
			messages := served.store.Calls()
			require.Len(t, messages, 1)
			d, err := delivery.Read(messages[0])
			require.NoError(t, err)
			require.Equal(t, body, d.Body)
		})
	}
}

func TestMissingIDSlackDeliveriesUseDisjointBodyTokens(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	first := []byte(`{"type":"app_rate_limited","team_id":"TA"}`)
	second := []byte(`{"type":"app_rate_limited","team_id":"TB"}`)
	token := expectedBodyToken(first)
	require.NotEqual(t, token, expectedBodyToken(second))
	for _, body := range [][]byte{first, first, second} {
		require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	}
	messages := served.store.Calls()
	require.Len(t, messages, 3)
	for i, body := range [][]byte{first, first, second} {
		d, err := delivery.Read(messages[i])
		require.NoError(t, err)
		require.Equal(t, body, d.Body)
		require.Equal(t, expectedBodyToken(body), d.ID())
		require.Equal(t, expectedBodyToken(body), messages[i].Attributes[delivery.AttrID])
	}
}
