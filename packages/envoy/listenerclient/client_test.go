package listenerclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func newClient(t *testing.T, o listenerclient.Options) *listenerclient.Client {
	t.Helper()
	c, err := listenerclient.New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wantError(t *testing.T, err error, code, applied string) *listenerclient.Error {
	t.Helper()
	var e *listenerclient.Error
	if !errors.As(err, &e) || e.Code != code || e.Applied != applied {
		t.Fatalf("error = %+v; want %s applied %s", err, code, applied)
	}
	return e
}

func TestKeyedWriteRetriesAndPreservesAnswerBytes(t *testing.T) {
	f := listenerclienttest.New(t)
	const route = "/v1/messages/send"
	const wire = " {\"recipient\":\"target\",\"state\":\"connected\"}\n"
	f.Script("POST", route, listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Body: wire})
	c := newClient(t, listenerclient.Options{BaseURL: f.URL(), UserAgent: "envoy/1 session send"})
	result, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one message", IdempotencyKey: "send-7"}})
	if err != nil || string(result.Raw) != wire || result.Value.Recipient != "target" {
		t.Fatalf("result = %+v, %v", result, err)
	}
	record := f.Requests()
	if len(record) != 2 || !bytes.Equal(record[0].Body, record[1].Body) {
		t.Fatalf("attempts = %+v", record)
	}
	for _, req := range record {
		if req.Header.Get("User-Agent") != "envoy/1 session send" || req.Header.Get("Envoy-Reads") != "key-taken" {
			t.Fatalf("headers = %+v", req.Header)
		}
		var body map[string]any
		if err := json.Unmarshal(req.Body, &body); err != nil || body["source"] != "agent" || body["idempotency_key"] != "send-7" || body["source_session"] != nil {
			t.Fatalf("body = %s (%v)", req.Body, err)
		}
	}
}

func TestWriteOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, raw, code, applied string
		status, calls            int
	}{
		{"kept", `{"kept":true,"recipient":"target"}`, "KEPT", "yes", 202, 1},
		{"refused", `{"code":"bad_source","error":"source refused","expected":["source_session"]}`, "bad_source", "no", 403, 1},
		{"taken", `{"event_id":"held","dedupe_key":"agent-send:target:key","duplicate":true}`, "KEY_TAKEN", "conflict", 200, 1},
		{"unconfirmed", `{"code":"maybe_stored","error":"did not answer"}`, "maybe_stored", "unknown", 503, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Status: tc.status, Header: http.Header{"X-Request-Id": {"req-7"}}, Body: tc.raw})
			c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
			_, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one", IdempotencyKey: "key"}})
			got := wantError(t, err, tc.code, tc.applied)
			if got.Status != tc.status || got.RequestID != "req-7" || len(f.Requests()) != tc.calls {
				t.Fatalf("outcome = %+v, requests = %d", got, len(f.Requests()))
			}
			if tc.status == 403 && !slices.Equal(got.Expected, []string{"source_session"}) {
				t.Fatalf("expected = %v", got.Expected)
			}
			if tc.applied == "unknown" && got.IdempotencyKey != "key" {
				t.Fatalf("lost key: %+v", got)
			}
		})
	}
	f := listenerclienttest.New(t)
	c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
	_, err := c.Send(t.Context(), listenerwire.SendRequest{MessageBody: listenerwire.MessageBody{IdempotencyKey: "invalid key"}})
	wantError(t, err, "INVALID_IDEMPOTENCY_KEY", "no")
	if len(f.Requests()) != 0 {
		t.Fatal("an invalid key was sent")
	}
}

func TestPublishKeepPresence(t *testing.T) {
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/publish", listenerclienttest.Answer{Body: `{"topic":"notifications.team.test"}`})
	c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
	for i, keep := range []*bool{nil, new(false), new(true)} {
		_, err := c.Publish(t.Context(), listenerwire.PublishRequest{Topic: "notifications.team.test", Keep: keep, MessageBody: listenerwire.MessageBody{Message: "one"}})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(f.Requests()[i].Body, &body); err != nil {
			t.Fatal(err)
		}
		want := []string{"", "false", "true"}[i]
		if string(body["keep"]) != want {
			t.Fatalf("case %d keep = %s; want %q", i, body["keep"], want)
		}
	}
}

func TestSessionsAllFollowsTheServerLink(t *testing.T) {
	for _, broken := range []bool{false, true} {
		f := listenerclienttest.New(t)
		f.Pages(broken, []listenerwire.SessionInfo{{SessionID: "a"}}, []listenerwire.SessionInfo{{SessionID: "b"}})
		c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
		result, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{Dir: "/repo"})
		req := f.Requests()
		if len(req) == 0 || req[0].Query.Get("limit") != "1000" || req[0].Query.Get("dir") != "/repo" {
			t.Fatalf("first request = %+v", req)
		}
		if broken {
			wantError(t, err, "ALL_NEEDS_ONE_PAGE", "no")
			if len(req) != 1 || len(result.Items) != 0 {
				t.Fatalf("broken list = %+v, requests = %d", result, len(req))
			}
			continue
		}
		if err != nil || result.Total != 2 || len(result.Items) != 2 || result.Items[1].SessionID != "b" || len(req) != 2 || req[1].Query.Get("page_token") == "" || req[1].Query.Get("dir") != "/repo" {
			t.Fatalf("all = %+v, %v, requests = %+v", result, err, req)
		}
	}
}

func TestCredentialSessionMismatchStopsBeforeSending(t *testing.T) {
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Body: `{"recipient":"target"}`})
	broker := listenerclienttest.NewBroker(t)
	f.Credential("DPoP "+broker.Token, "owner")
	c := newClient(t, listenerclient.Options{BaseURL: f.URL(), Lookup: broker.Lookup, OwnerSession: "owner", TradeSession: "ignored", Managed: true})
	if c.CredentialSession() != "owner" {
		t.Fatalf("credential session = %q", c.CredentialSession())
	}
	send := func(c *listenerclient.Client, source string) error {
		_, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{SourceSession: source, Message: "hello"}})
		return err
	}
	wantError(t, send(c, "subagent~b3RoZXI~task"), "CREDENTIAL_SESSION_MISMATCH", "no")
	if len(f.Requests()) != 0 {
		t.Fatal("mismatched traded credential reached listener")
	}
	for _, s := range []string{"owner", "subagent~b3duZXI~task"} {
		if err := send(c, s); err != nil {
			t.Fatal(err)
		}
	}
	if names := broker.Sessions(); !slices.Equal(names, []string{"owner"}) {
		t.Fatalf("trade names = %q", names)
	}
	f.Credential("Bearer control-token", "other")
	bearer := newClient(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "control-token", Lookup: broker.Lookup, OwnerSession: "owner", Managed: true})
	if e := wantError(t, send(bearer, "owner"), "FORBIDDEN", "no"); e.Status != 403 {
		t.Fatalf("status = %d", e.Status)
	}
	if len(f.Requests()) != 3 || len(broker.Sessions()) != 1 {
		t.Fatal("bearer control did not reach the listener without trading")
	}
}
