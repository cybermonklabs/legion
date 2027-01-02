package listenerclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func newCaller(t *testing.T, o listenerclient.Options) *listenerclient.Caller {
	t.Helper()
	c, err := listenerclient.NewCaller(t.Context(), o)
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
	const wire = " {\"event_id\":\"e-1\",\"recipient\":\"target\",\"state\":\"connected\"}\n"
	f.Script("POST", route, listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Body: wire})
	c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), UserAgent: "envoy/1 session send"})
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
		{"kept", `{"event_id":"e-1","kept":true,"recipient":"target"}`, "KEPT", "yes", 202, 1},
		{"refused", `{"code":"bad_source","error":"source refused","expected":["source_session"]}`, "bad_source", "no", 403, 1},
		{"taken", `{"event_id":"held","dedupe_key":"agent-send:target:key","duplicate":true}`, "KEY_TAKEN", "conflict", 200, 1},
		{"unconfirmed", `{"code":"maybe_stored","error":"did not answer"}`, "maybe_stored", "unknown", 503, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Status: tc.status, Header: http.Header{"X-Request-Id": {"req-7"}}, Body: tc.raw})
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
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
	c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
	_, err := c.Send(t.Context(), listenerwire.SendRequest{MessageBody: listenerwire.MessageBody{IdempotencyKey: "invalid key"}})
	wantError(t, err, "INVALID_IDEMPOTENCY_KEY", "no")
	if len(f.Requests()) != 0 {
		t.Fatal("an invalid key was sent")
	}
}

func TestPublishKeepPresence(t *testing.T) {
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-1","topic":"notifications.team.test"}`})
	c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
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

func TestCredentialSessionMismatchStopsBeforeSending(t *testing.T) {
	cs := listenerclienttest.NewCredentialCase(t)
	c := newCaller(t, listenerclient.Options{BaseURL: cs.Listener.URL(), Lookup: cs.Broker.Lookup, OwnerSession: cs.Owner, Managed: true, UserAgent: "envoy/test session send"})
	if c.CredentialSession() != cs.Owner {
		t.Fatalf("credential session = %q", c.CredentialSession())
	}
	send := func(c *listenerclient.Caller, source string) error {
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
	bearer := newCaller(t, listenerclient.Options{BaseURL: cs.Listener.URL(), Bearer: cs.ControlBearer, Lookup: cs.Broker.Lookup, OwnerSession: cs.Owner, Managed: true})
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
		c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Lookup: withSession, OwnerSession: tc.owner})
		if c.CredentialSession() != tc.want {
			t.Fatalf("owner %q: credential session = %q; want %q", tc.owner, c.CredentialSession(), tc.want)
		}
	}
	if names := broker.Sessions(); !slices.Equal(names, []string{"owner", "environment-session"}) {
		t.Fatalf("trade names = %q", names)
	}
	_, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: f.URL(), Lookup: withSession, Managed: true})
	wantError(t, err, "NOT_SIGNED_IN", "no")
	_, err = listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: f.URL(), OwnerSession: "owner", Managed: true})
	wantError(t, err, "NOT_SIGNED_IN", "no")
	if len(broker.Sessions()) != 2 || len(f.Requests()) != 0 {
		t.Fatalf("a managed call without a credential traded %d times and sent %d requests", len(broker.Sessions())-2, len(f.Requests()))
	}
	standalone := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
	if standalone.CredentialSession() != "" {
		t.Fatalf("standalone credential session = %q", standalone.CredentialSession())
	}
}

func TestFailedTradeSendsNothing(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	broker.Refuse(true)
	f := listenerclienttest.New(t)
	_, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: f.URL(), Lookup: broker.Lookup, OwnerSession: "owner"})
	e := wantError(t, err, "NOT_SIGNED_IN", "no")
	if len(broker.Sessions()) != 1 || len(f.Requests()) != 0 || strings.Contains(e.Error(), broker.Token) {
		t.Fatalf("failed trade: %d trades, %d requests, %v", len(broker.Sessions()), len(f.Requests()), e)
	}
}

func TestBrokerRouteWithNoIdentitySendsNothing(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"target","state":"connected"}`})
	routeOnly := func(key string) string {
		if key == cipherclient.BrokerURLVar {
			return broker.Lookup(key)
		}
		return ""
	}
	if routeOnly(cipherclient.BrokerURLVar) == "" || routeOnly(cipherclient.IdentityVar) != "" {
		t.Fatal("the lookup does not set the broker route alone")
	}
	_, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: f.URL(), Lookup: routeOnly})
	e := wantError(t, err, "NOT_SIGNED_IN", "no")
	if len(broker.Sessions()) != 0 || len(f.Requests()) != 0 || !strings.Contains(e.Error(), cipherclient.IdentityVar) {
		t.Fatalf("a broker route with no identity: %d trades, %d requests, %v; want a refusal naming %s before any request", len(broker.Sessions()), len(f.Requests()), e, cipherclient.IdentityVar)
	}
	for _, o := range []listenerclient.Options{{}, {Bearer: "fixture-bearer"}, {Lookup: routeOnly, Bearer: "fixture-bearer"}, {Lookup: broker.Lookup}} {
		o.BaseURL = f.URL()
		c := newCaller(t, o)
		if _, err := c.Send(t.Context(), listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one"}}); err != nil {
			t.Fatalf("control %+v: %v; want the send to go", o, err)
		}
	}
	requests := f.Requests()
	if len(requests) != 4 || requests[0].Header.Get("Authorization") != "" || requests[1].Header.Get("Authorization") != "Bearer fixture-bearer" ||
		requests[2].Header.Get("Authorization") != "Bearer fixture-bearer" || requests[3].Header.Get("Authorization") != "DPoP "+broker.Token || len(broker.Sessions()) != 1 {
		t.Fatalf("controls: %d requests, %d trades; want no credential with no route, the bearer over the route, and one trade with an identity", len(requests), len(broker.Sessions()))
	}
}

func TestCredentialsNeverReachAnError(t *testing.T) {
	broker := listenerclienttest.NewBroker(t)
	f := listenerclienttest.New(t)
	f.Script("POST", "/v1/messages/send", listenerclienttest.Answer{Status: 400, EchoCredentials: true})
	for _, o := range []listenerclient.Options{{Bearer: "fixture-bearer-secret"}, {Lookup: broker.Lookup, OwnerSession: "owner"}} {
		o.BaseURL = f.URL()
		c := newCaller(t, o)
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
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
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
	c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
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
	c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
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

func sessionIDs(items []listenerwire.SessionInfo) []string {
	ids := []string{}
	for _, item := range items {
		ids = append(ids, item.SessionID)
	}
	return ids
}

func TestAllSessionsIsOneReadOfTheWholeMatchingList(t *testing.T) {
	query := listenerwire.SessionsQuery{IncludeUnresponsive: true, Dir: "/repo", Title: "lead", Machine: "m-1", OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{"self"}, Limit: 7}
	sent := url.Values{"include": {"unresponsive"}, "dir": {"/repo"}, "title": {"lead"}, "machine": {"m-1"}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {"self"}}
	paged := http.Header{listenerwire.SessionsTotalHeader: {"9"}, "Link": {`</v1/sessions?page_token=next>; rel="next"`}}
	for _, tc := range []struct {
		name   string
		header http.Header
		body   string
		want   []string
		json   string
	}{
		{"the whole array", nil, `[{"session_id":"a"},{"session_id":"b"},{"session_id":"c"}]`, []string{"a", "b", "c"}, ""},
		{"a total and a next link sent anyway", paged, `[{"session_id":"a"},{"session_id":"b"},{"session_id":"c"}]`, []string{"a", "b", "c"}, ""},
		{"no session matches", nil, `[]`, []string{}, `{"items":[],"total":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", listenerclienttest.Answer{Header: tc.header, Body: tc.body}, listenerclienttest.Answer{Status: http.StatusBadRequest, Body: `{"error":"a second read"}`})
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
			list, err := c.AllSessions(t.Context(), query)
			req := f.Requests()
			if len(req) != 1 || !maps.EqualFunc(req[0].Query, sent, slices.Equal) {
				t.Fatalf("requests %+v; want one GET /v1/sessions with query %v: the selectors, no limit and no page token", req, sent)
			}
			if err != nil || !slices.Equal(sessionIDs(list.Items), tc.want) || list.Total != len(tc.want) {
				t.Fatalf("AllSessions = %v total %d, %v; want %v with total %d", sessionIDs(list.Items), list.Total, err, tc.want, len(tc.want))
			}
			if tc.json != "" {
				if data, err := json.Marshal(list); err != nil || string(data) != tc.json {
					t.Fatalf("JSON = %s, %v; want %s", data, err, tc.json)
				}
			}
		})
	}
}

func refilling(retryAfter string) listenerclienttest.Answer {
	return listenerclienttest.Answer{
		Status: http.StatusServiceUnavailable,
		Header: http.Header{"Retry-After": {retryAfter}},
		Body:   `{"code":"refilling","error":"envoy: the agent list is refilling; try again in a moment"}`,
	}
}

func TestAllSessionsReturnsNoItemsFromAFailedRead(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []listenerclienttest.Answer
		code    string
		calls   int
	}{
		{"a refusal", []listenerclienttest.Answer{{Status: http.StatusBadRequest, Body: `{"code":"bad_query","error":"machine is repeated","expected":["machine"]}`}}, "bad_query", 1},
		{"an answer that is not an array", []listenerclienttest.Answer{{Body: `{"items":[{"session_id":"a"}]}`}}, "INVALID_ANSWER", 1},
		{"a copy that refills on both attempts", []listenerclienttest.Answer{refilling("0"), refilling("0"), {Body: `[{"session_id":"a"}]`}}, "refilling", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", tc.answers...)
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
			list, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{})
			wantError(t, err, tc.code, "no")
			if list.Items != nil || list.Total != 0 || len(f.Requests()) != tc.calls {
				t.Fatalf("list %+v after %d requests; want no items after %d", list, len(f.Requests()), tc.calls)
			}
		})
	}
}

func TestBoundedSessionsReadSendsTheLimitAndNeedsTheTotal(t *testing.T) {
	const body = `[{"session_id":"a"},{"session_id":"b"}]`
	for _, tc := range []struct {
		name   string
		query  listenerwire.SessionsQuery
		header http.Header
		sent   url.Values
		code   string
	}{
		{"a page with its total", listenerwire.SessionsQuery{Limit: 2, Dir: "/repo"}, http.Header{listenerwire.SessionsTotalHeader: {"5"}}, url.Values{"limit": {"2"}, "dir": {"/repo"}}, ""},
		{"an unreadable total", listenerwire.SessionsQuery{Limit: 2}, http.Header{listenerwire.SessionsTotalHeader: {"two"}}, url.Values{"limit": {"2"}}, "INVALID_SESSION_TOTAL"},
		{"no total", listenerwire.SessionsQuery{Limit: 2}, nil, url.Values{"limit": {"2"}}, "INVALID_SESSION_TOTAL"},
		{"a read with no limit needs no total", listenerwire.SessionsQuery{IDs: []string{"a"}, IncludeUnresponsive: true}, nil, url.Values{"ids": {"a"}, "include": {"unresponsive"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", listenerclienttest.Answer{Header: tc.header, Body: body})
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
			page, err := c.Sessions(t.Context(), tc.query)
			req := f.Requests()
			if len(req) != 1 || !maps.EqualFunc(req[0].Query, tc.sent, slices.Equal) {
				t.Fatalf("requests %+v; want one with query %v", req, tc.sent)
			}
			if tc.code != "" {
				wantError(t, err, tc.code, "no")
				return
			}
			if err != nil || string(page.Raw) != body || !slices.Equal(sessionIDs(page.Value), []string{"a", "b"}) {
				t.Fatalf("page = %+v, %v; want the answer's two sessions and bytes", page, err)
			}
			if total, ok := listenerwire.SessionsTotal(page.Headers); tc.header != nil && (!ok || total != 5) {
				t.Fatalf("total = %d, %t; want 5", total, ok)
			}
		})
	}
}

func TestARefillingSessionReadTakesTheOrdinaryTwoAttempts(t *testing.T) {
	t.Parallel()
	page := listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}, Body: `[{"session_id":"a"}]`}
	read := func(t *testing.T, answers ...listenerclienttest.Answer) (listenerclient.Result[[]listenerwire.SessionInfo], time.Duration, int, error) {
		f := listenerclienttest.New(t)
		f.Script("GET", "/v1/sessions", answers...)
		c := newCaller(t, listenerclient.Options{BaseURL: f.URL()})
		start := time.Now()
		result, err := c.Sessions(t.Context(), listenerwire.SessionsQuery{Limit: 1})
		return result, time.Since(start), len(f.Requests()), err
	}
	t.Run("the second attempt does not wait for the Retry-After", func(t *testing.T) {
		t.Parallel()
		result, waited, calls, err := read(t, refilling("5"), page)
		if err != nil || len(result.Value) != 1 || calls != 2 {
			t.Fatalf("page = %+v, %v after %d requests; want the page after 2", result, err, calls)
		}
		if waited >= 2*time.Second {
			t.Fatalf("the read took %v; the second attempt waited for the Retry-After of 5 s", waited)
		}
	})
	t.Run("a second refilling answer fails the read", func(t *testing.T) {
		t.Parallel()
		_, _, calls, err := read(t, refilling("0"), refilling("0"), page)
		e := wantError(t, err, "refilling", "no")
		if !e.Retryable || e.Status != http.StatusServiceUnavailable || calls != 2 {
			t.Fatalf("error = %+v after %d requests; want a retryable 503 after 2", e, calls)
		}
	})
}
