package listenerclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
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
	for i, tc := range listenerclienttest.KeepCases() {
		_, err := c.Publish(t.Context(), listenerwire.PublishRequest{Topic: "notifications.team.test", Keep: tc.Keep, MessageBody: listenerwire.MessageBody{Message: "one"}})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(f.Requests()[i].Body, &body); err != nil {
			t.Fatal(err)
		}
		if string(body["keep"]) != tc.Member {
			t.Fatalf("%s: keep = %s; want %q", tc.Name, body["keep"], tc.Member)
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
	cs := listenerclienttest.NewCredentialCase(t)
	c := newClient(t, listenerclient.Options{BaseURL: cs.Listener.URL(), Lookup: cs.Broker.Lookup, OwnerSession: cs.Owner, Managed: true, UserAgent: "envoy/test session send"})
	if c.CredentialSession() != cs.Owner {
		t.Fatalf("credential session = %q", c.CredentialSession())
	}
	send := func(c *listenerclient.Client, source string) error {
		_, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{SourceSession: source, Message: "hello"}})
		return err
	}
	wantError(t, send(c, cs.Mismatched), "CREDENTIAL_SESSION_MISMATCH", "no")
	if len(cs.Listener.Requests()) != 0 {
		t.Fatal("mismatched traded credential reached listener")
	}
	for _, s := range cs.Accepted {
		if err := send(c, s); err != nil {
			t.Fatal(err)
		}
	}
	if names := cs.Broker.Sessions(); !slices.Equal(names, []string{cs.Owner}) {
		t.Fatalf("trade names = %q", names)
	}
	if agents := cs.Broker.UserAgents(); !slices.Equal(agents, []string{"envoy/test session send"}) {
		t.Fatalf("trade User-Agents = %q", agents)
	}
	bearer := newClient(t, listenerclient.Options{BaseURL: cs.Listener.URL(), Bearer: cs.ControlBearer, Lookup: cs.Broker.Lookup, OwnerSession: cs.Owner, Managed: true})
	if e := wantError(t, send(bearer, cs.Owner), "FORBIDDEN", "no"); e.Status != 403 {
		t.Fatalf("status = %d", e.Status)
	}
	if len(cs.Listener.Requests()) != len(cs.Accepted)+1 || len(cs.Broker.Sessions()) != 1 {
		t.Fatal("bearer control did not reach the listener without trading")
	}
}

func TestTradeNamesTheOwnerOrLeavesTheNameToTheBrokerClient(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	f := listenerclienttest.New(t)
	withSession := func(key string) string {
		if key == cipherclient.SessionVar {
			return "environment-session"
		}
		return broker.Lookup(key)
	}
	for _, tc := range []struct {
		owner string
		want  string
	}{{"owner", "owner"}, {"", "environment-session"}} {
		c := newClient(t, listenerclient.Options{BaseURL: f.URL(), Lookup: withSession, OwnerSession: tc.owner})
		if c.CredentialSession() != tc.want {
			t.Fatalf("owner %q: credential session = %q; want %q", tc.owner, c.CredentialSession(), tc.want)
		}
	}
	if names := broker.Sessions(); !slices.Equal(names, []string{"owner", "environment-session"}) {
		t.Fatalf("trade names = %q", names)
	}
	_, err := listenerclient.New(t.Context(), listenerclient.Options{BaseURL: f.URL(), Lookup: withSession, Managed: true})
	wantError(t, err, "NOT_SIGNED_IN", "no")
	_, err = listenerclient.New(t.Context(), listenerclient.Options{BaseURL: f.URL(), OwnerSession: "owner", Managed: true})
	wantError(t, err, "NOT_SIGNED_IN", "no")
	if len(broker.Sessions()) != 2 || len(f.Requests()) != 0 {
		t.Fatalf("a managed call without a credential traded %d times and sent %d requests", len(broker.Sessions())-2, len(f.Requests()))
	}
	standalone := newClient(t, listenerclient.Options{BaseURL: f.URL()})
	if standalone.CredentialSession() != "" {
		t.Fatalf("standalone credential session = %q", standalone.CredentialSession())
	}
}

func TestFailedTradeSendsNothing(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	broker.Refuse(true)
	f := listenerclienttest.New(t)
	_, err := listenerclient.New(t.Context(), listenerclient.Options{BaseURL: f.URL(), Lookup: broker.Lookup, OwnerSession: "owner"})
	e := wantError(t, err, "NOT_SIGNED_IN", "no")
	if len(broker.Sessions()) != 1 || len(f.Requests()) != 0 || strings.Contains(e.Error(), broker.Token) {
		t.Fatalf("failed trade: %d trades, %d requests, %v", len(broker.Sessions()), len(f.Requests()), e)
	}
}

func TestCredentialsNeverReachAnError(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Status: 400, EchoCredentials: true})
	for _, o := range []listenerclient.Options{{Bearer: "fixture-bearer-secret"}, {Lookup: broker.Lookup, OwnerSession: "owner"}} {
		o.BaseURL = f.URL()
		c := newClient(t, o)
		_, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one"}})
		e := wantError(t, err, "SERVER_REFUSED", "no")
		request := f.Requests()[len(f.Requests())-1]
		_, credential, _ := strings.Cut(request.Header.Get("Authorization"), " ")
		proof := request.Header.Get("DPoP")
		formatted := fmt.Sprintf("%v %+v %#v %v", e, *e, c, o)
		if credential == "" || strings.Contains(formatted, credential) || proof != "" && strings.Contains(formatted, proof) || !strings.Contains(e.Detail, "[redacted]") {
			t.Fatalf("error exposes a credential: %s", formatted)
		}
	}
}

func TestOutcomesOfWritesThatMayHaveLanded(t *testing.T) {
	for _, tc := range []struct {
		name, route, body string
		status, calls     int
		applied           string
	}{
		{"not sent", "/v1/messages/send", `{"error":"` + contracts.MessageNotSentPrefix + `: the bus refused it"}`, 503, 2, "no"},
		{"unkeyed write", "/v1/interests/subscribe", `{"error":"the bus did not answer"}`, 503, 1, "unknown"},
		{"timeout", "/v1/messages/send", `{"error":"timeout"}`, 408, 2, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("POST", tc.route, listenerclienttest.Answer{Status: tc.status, Body: tc.body})
			c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
			var err error
			if tc.route == "/v1/messages/send" {
				_, err = c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one", IdempotencyKey: "key"}})
			} else {
				_, err = c.Subscribe(t.Context(), listenerwire.SubscribeRequest{SessionID: "owner", Topics: []string{"notifications.team.test"}})
			}
			got := wantError(t, err, wantCode(tc.status), tc.applied)
			if got.Status != tc.status || len(f.Requests()) != tc.calls {
				t.Fatalf("outcome = %+v after %d requests; want %d", got, len(f.Requests()), tc.calls)
			}
		})
	}
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Status: 202, Body: `{"event_id":"e1","recipient":"target","holder":"held-by","kept":true,"kept_until":1767139200000}`})
	c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
	result, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one"}})
	e := wantError(t, err, "KEPT", "yes")
	if e.Kept == nil || !e.Kept.Kept || e.Kept.KeptUntil != 1767139200000 || e.Kept.Holder != "held-by" || e.IdempotencyKey == "" || len(result.Raw) == 0 {
		t.Fatalf("kept = %+v, raw %s", e.Kept, result.Raw)
	}
}

func wantCode(status int) string {
	if status == 408 || status == 503 {
		return "SERVER_REFUSED"
	}
	return ""
}

func TestRoleLookupWithNoHolder(t *testing.T) {
	f := listenerclienttest.New(t)
	f.Script("GET", "/v1/roles/reviewer", listenerclienttest.Answer{Status: 404, Body: `{"error":"no live holder","reason":"unclaimed","claim_revision":0}`})
	f.Script("GET", "/v1/roles/lead", listenerclienttest.Answer{Body: `{"holder":"owner","role":"lead","holder_state":"connected","capabilities":[],"claim_revision":3,"dir":"/work","host":"h","last_seen":null,"machine_id":"m","title":"t"}`})
	f.Script("GET", "/v1/roles/missing", listenerclienttest.Answer{Status: 404, Body: `{"error":"not found"}`})
	c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
	none, err := c.Role(t.Context(), "reviewer")
	if err != nil || none.Holder != nil || none.NoHolder == nil || none.NoHolder.Reason != "unclaimed" || len(none.Raw) == 0 {
		t.Fatalf("no holder = %+v, %v", none, err)
	}
	held, err := c.Role(t.Context(), "lead")
	if err != nil || held.Holder == nil || held.Holder.Holder != "owner" || held.NoHolder != nil {
		t.Fatalf("holder = %+v, %v", held, err)
	}
	_, err = c.Role(t.Context(), "missing")
	if e := wantError(t, err, "SERVER_REFUSED", "no"); e.Status != 404 {
		t.Fatalf("plain 404 = %+v", e)
	}
}

func TestSessionsAllRefusesPagesThatDoNotAddUp(t *testing.T) {
	page := func(total, next string, items string) listenerclienttest.Answer {
		header := http.Header{listenerwire.SessionsTotalHeader: {total}}
		if next != "" {
			header.Set("Link", "<"+next+">; rel=\"next\"")
		}
		return listenerclienttest.Answer{Header: header, Body: items}
	}
	for _, tc := range []struct {
		name    string
		answers []listenerclienttest.Answer
		code    string
		calls   int
	}{
		{"short of the total", []listenerclienttest.Answer{page("3", "/v1/sessions?page_token=1", `[{"session_id":"a"}]`), page("3", "", `[{"session_id":"b"}]`)}, "INVALID_SESSION_TOTAL", 2},
		{"total changes", []listenerclienttest.Answer{page("2", "/v1/sessions?page_token=1", `[{"session_id":"a"}]`), page("3", "", `[{"session_id":"b"}]`)}, "INVALID_SESSION_TOTAL", 2},
		{"no total", []listenerclienttest.Answer{{Body: `[{"session_id":"a"}]`}}, "INVALID_SESSION_TOTAL", 1},
		{"link to another origin", []listenerclienttest.Answer{page("2", "https://elsewhere.test/v1/sessions?page_token=1", `[{"session_id":"a"}]`)}, "INVALID_SESSION_LINK", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", tc.answers...)
			c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
			list, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{})
			wantError(t, err, tc.code, "no")
			if len(list.Items) != 0 || len(f.Requests()) != tc.calls {
				t.Fatalf("partial list %+v after %d requests", list, len(f.Requests()))
			}
		})
	}
}
