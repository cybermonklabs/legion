package listenerclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

func sessionPage(total, next, items string) listenerclienttest.Answer {
	header := http.Header{listenerwire.SessionsTotalHeader: {total}}
	if next != "" {
		header.Set("Link", "<"+next+">; rel=\"next\"")
	}
	return listenerclienttest.Answer{Header: header, Body: items}
}

func TestSessionsAllTakesSessionsThatComeAndGoDuringTheWalk(t *testing.T) {
	page := sessionPage
	for _, tc := range []struct {
		name    string
		answers []listenerclienttest.Answer
		want    []string
	}{
		{"a session leaves before its page", []listenerclienttest.Answer{page("3", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("3", "", `[{"session_id":"c"}]`)}, []string{"a", "c"}},
		{"a session registers after page 1", []listenerclienttest.Answer{page("2", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("2", "", `[{"session_id":"b"},{"session_id":"c"}]`)}, []string{"a", "b", "c"}},
		{"one leaves and one registers", []listenerclienttest.Answer{page("3", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("3", "/v1/sessions?page_token=c", `[{"session_id":"c"}]`), page("3", "", `[{"session_id":"d"},{"session_id":"e"}]`)}, []string{"a", "c", "d", "e"}},
		{"a later page carries another total", []listenerclienttest.Answer{page("2", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("3", "", `[{"session_id":"b"}]`)}, []string{"a", "b"}},
		{"every session after page 1 left", []listenerclienttest.Answer{page("2", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("2", "", `[]`)}, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", tc.answers...)
			c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
			list, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{})
			var got []string
			for _, item := range list.Items {
				got = append(got, item.SessionID)
			}
			first, _ := listenerwire.SessionsTotal(tc.answers[0].Header)
			if err != nil || !slices.Equal(got, tc.want) || list.Total != first || len(f.Requests()) != len(tc.answers) {
				t.Fatalf("AllSessions = %v total %d, %v after %d requests; want %v with page 1's total %d after %d requests",
					got, list.Total, err, len(f.Requests()), tc.want, first, len(tc.answers))
			}
		})
	}
}

func TestSessionsAllRefusesOnlyAListenerThatGivesNoWayOn(t *testing.T) {
	page := sessionPage
	for _, tc := range []struct {
		name    string
		answers []listenerclienttest.Answer
		code    string
		calls   int
	}{
		{"a larger set with no next link", []listenerclienttest.Answer{page("3", "", `[{"session_id":"a"}]`)}, "ALL_NEEDS_ONE_PAGE", 1},
		{"unreadable total", []listenerclienttest.Answer{page("two", "", `[{"session_id":"a"}]`)}, "INVALID_SESSION_TOTAL", 1},
		{"no total", []listenerclienttest.Answer{{Body: `[{"session_id":"a"}]`}}, "UNPAGED_ANSWER", 1},
		{"later page from a listener that does not page", []listenerclienttest.Answer{page("2", "/v1/sessions?page_token=1", `[{"session_id":"a"}]`), {Body: `[{"session_id":"a"},{"session_id":"b"}]`}}, "UNPAGED_ANSWER", 2},
		{"link to another origin", []listenerclienttest.Answer{page("2", "https://elsewhere.test/v1/sessions?page_token=1", `[{"session_id":"a"}]`)}, "ALL_NEEDS_ONE_PAGE", 1},
		{"link to another host", []listenerclienttest.Answer{page("2", "//elsewhere.test/v1/sessions?page_token=1", `[{"session_id":"a"}]`)}, "ALL_NEEDS_ONE_PAGE", 1},
		{"a repeated next link", []listenerclienttest.Answer{page("3", "/v1/sessions?page_token=a", `[{"session_id":"a"}]`), page("3", "/v1/sessions?page_token=a", `[{"session_id":"b"}]`)}, "INVALID_SESSION_LINK", 2},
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

func refilling(retryAfter string) listenerclienttest.Answer {
	return listenerclienttest.Answer{
		Status: http.StatusServiceUnavailable,
		Header: http.Header{"Retry-After": {retryAfter}},
		Body:   `{"code":"refilling","error":"envoy: the agent list is refilling; try again in a moment"}`,
	}
}

func TestSessionReadsWaitOutTheRefillingAnswer(t *testing.T) {
	t.Parallel()
	query := listenerwire.SessionsQuery{Limit: 2, Dir: "/repo"}
	one := sessionPage("1", "", `[{"session_id":"a"}]`)
	read := func(t *testing.T, ctx context.Context, answers ...listenerclienttest.Answer) (listenerclient.Result[[]listenerwire.SessionInfo], time.Duration, []listenerclienttest.Request, error) {
		f := listenerclienttest.New(t)
		f.Script("GET", "/v1/sessions", answers...)
		c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
		start := time.Now()
		page, err := c.Sessions(ctx, query)
		return page, time.Since(start), f.Requests(), err
	}
	t.Run("the same target again after the Retry-After", func(t *testing.T) {
		t.Parallel()
		page, waited, req, err := read(t, t.Context(), refilling("1"), one)
		if err != nil || len(page.Value) != 1 || len(req) != 2 || req[0].Query.Encode() != req[1].Query.Encode() {
			t.Fatalf("page = %+v, %v after requests %+v", page, err, req)
		}
		if waited < time.Second {
			t.Fatalf("the second request came after %v, before the Retry-After of 1 s", waited)
		}
	})
	t.Run("a Retry-After past 5 s waits 5 s", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		page, waited, req, err := read(t, ctx, refilling("60"), one)
		if err != nil || len(page.Value) != 1 || len(req) != 2 {
			t.Fatalf("page = %+v, %v after %d requests", page, err, len(req))
		}
		if waited < 5*time.Second || waited > 7*time.Second {
			t.Fatalf("the second request came after %v, want 5 s", waited)
		}
	})
	t.Run("a second refilling answer is waited out too", func(t *testing.T) {
		t.Parallel()
		page, _, req, err := read(t, t.Context(), refilling("0"), refilling("0"), one)
		if err != nil || len(page.Value) != 1 || len(req) != 3 {
			t.Fatalf("page = %+v, %v after %d requests, want the page after 3", page, err, len(req))
		}
	})
	t.Run("a third refilling answer is a retryable refusal", func(t *testing.T) {
		t.Parallel()
		_, _, req, err := read(t, t.Context(), refilling("0"))
		e := wantError(t, err, "refilling", "no")
		if !e.Retryable || e.Status != http.StatusServiceUnavailable || len(req) != 3 {
			t.Fatalf("error = %+v after %d requests, want a retryable 503 after 3", e, len(req))
		}
	})
	t.Run("the context ends the wait", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		_, waited, req, err := read(t, ctx, refilling("5"), one)
		wantError(t, err, "refilling", "no")
		if len(req) != 1 || waited > 2*time.Second {
			t.Fatalf("%d requests in %v, want one request and the wait cut short", len(req), waited)
		}
	})
	t.Run("a followed page", func(t *testing.T) {
		t.Parallel()
		f := listenerclienttest.New(t)
		f.Script("GET", "/v1/sessions", sessionPage("2", "/v1/sessions?limit=1000&page_token=1", `[{"session_id":"a"}]`), refilling("0"), refilling("0"), sessionPage("2", "", `[{"session_id":"b"}]`))
		c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
		list, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{})
		req := f.Requests()
		if err != nil || len(list.Items) != 2 || len(req) != 4 || req[1].Query.Encode() != req[3].Query.Encode() || req[3].Query.Get("page_token") != "1" {
			t.Fatalf("list = %+v, %v after requests %+v; want the same next link three times and no restart from page 1", list, err, req)
		}
	})
}

func TestSessionsAllRestartsOnceAfterARefusedToken(t *testing.T) {
	first := sessionPage("2", "/v1/sessions?limit=1000&page_token=1", `[{"session_id":"a"}]`)
	last := sessionPage("2", "", `[{"session_id":"b"}]`)
	refused := func(code string) listenerclienttest.Answer {
		return listenerclienttest.Answer{Status: http.StatusBadRequest, Body: `{"code":"` + code + `","error":"the page token does not hold","expected":["page_token"]}`}
	}
	for _, tc := range []struct {
		name    string
		answers []listenerclienttest.Answer
		code    string
		calls   int
	}{
		{"a refused token reads page 1 again", []listenerclienttest.Answer{first, refused(listenerwire.CodePageTokenInvalid), first, last}, "", 4},
		{"a second refused token fails", []listenerclienttest.Answer{first, refused(listenerwire.CodePageTokenInvalid), first, refused(listenerwire.CodePageTokenInvalid)}, listenerwire.CodePageTokenInvalid, 4},
		{"a token refused for other selectors fails", []listenerclienttest.Answer{first, refused(listenerwire.CodePageTokenFilters)}, listenerwire.CodePageTokenFilters, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := listenerclienttest.New(t)
			f.Script("GET", "/v1/sessions", tc.answers...)
			c := newClient(t, listenerclient.Options{BaseURL: f.URL()})
			list, err := c.AllSessions(t.Context(), listenerwire.SessionsQuery{Dir: "/repo"})
			req := f.Requests()
			if len(req) != tc.calls {
				t.Fatalf("%d requests %+v, want %d", len(req), req, tc.calls)
			}
			if tc.code != "" {
				wantError(t, err, tc.code, "no")
				if len(list.Items) != 0 {
					t.Fatalf("partial list %+v", list)
				}
				return
			}
			if err != nil || len(list.Items) != 2 || list.Items[0].SessionID != "a" || list.Items[1].SessionID != "b" {
				t.Fatalf("list = %+v, %v; want a then b once each", list, err)
			}
			if req[2].Query.Has("page_token") || req[2].Query.Encode() != req[0].Query.Encode() {
				t.Fatalf("the walk restarted with %v, want page 1 again (%v)", req[2].Query, req[0].Query)
			}
		})
	}
}
