package writeoutcome_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

type answer = listenerclienttest.Answer

const (
	no         = "no"
	yes        = "yes"
	unknown    = "unknown"
	answerLost = "answer_lost"
	conflict   = "conflict"
	receipt    = `{"event_id":"e1"}`
	kept       = `{"event_id":"e1","state":"no_receiver"}`
	refused    = `{"code":"refused","error":"not allowed"}`
	invalid    = `{"code":"invalid","error":"bad input"}`
)

var (
	ok200 = answer{Body: receipt}
	drop  = answer{Drop: true}
	hold  = answer{Hold: true}
)

func refusal(status int, body string) answer { return answer{Status: status, Body: body} }

func listenerCases() []listenerCase {
	firstConn, everyConn := []int{1}, allConns()
	scrubbed := `{"event_id":"e9","topic":"notifications.agent.other","source":"","payload_summary":"","dedupe_key":"k","duplicate":true}`
	return []listenerCase{
		{id: "A01", answers: []answer{{Body: " {\"event_id\":\"e1\", \"zz\": [1]}\n"}}, want: success(1, 1).with(func(o *outcome) { o.raw = " {\"event_id\":\"e1\", \"zz\": [1]}\n"; o.dials = 1 })},
		{id: "A02", fault: connFault{conns: firstConn, refused: true}, answers: []answer{ok200}, want: success(1, 1).with(func(o *outcome) { o.dials = 2; o.minElapsed = 125 * time.Millisecond })},
		{id: "A03", fault: connFault{conns: everyConn, refused: true}, answers: []answer{ok200}, want: failure(no, 0, 0).with(func(o *outcome) { o.dials = 2; o.effects = 0 })},
		{id: "A04", fault: connFault{conns: firstConn}, answers: []answer{ok200}, want: success(1, 1).with(func(o *outcome) { o.dials = 2 })},
		{id: "A05", fault: connFault{conns: everyConn}, answers: []answer{ok200}, want: failure(no, 0, 0).with(func(o *outcome) { o.dials = 2; o.effects = 0 })},
		{id: "A08", fault: connFault{conns: firstConn, prefix: 10}, answers: []answer{ok200}, want: success(1, 1).with(func(o *outcome) { o.dials = 2 })},
		{id: "A09/ordinary-key", answers: []answer{drop, {Body: `{"event_id":"e1","duplicate":true}`}}, want: success(2, 1).with(func(o *outcome) { o.raw = `{"event_id":"e1","duplicate":true}` })},
		{id: "A09/grant-key", key: grantKey, answers: []answer{drop, {Body: `{"event_id":"e1","duplicate":true}`}}, want: success(2, 1).with(func(o *outcome) { o.raw = `{"event_id":"e1","duplicate":true}` })},
		{id: "A10/prefix", fault: connFault{conns: everyConn, prefix: 10}, answers: []answer{ok200}, want: failure(unknown, 0, 0).with(func(o *outcome) { o.dials = 2 })},
		{id: "A10/all-bytes", answers: []answer{drop, drop}, want: failure(unknown, 0, 2).with(func(o *outcome) { o.dials = 2 })},
		{id: "A10/attempt-deadline", answers: []answer{hold, hold}, want: failure(unknown, 0, 2).with(func(o *outcome) { o.dials = 2 })},
		{id: "A11", answers: []answer{drop, refusal(400, invalid)}, want: failure(unknown, 0, 2).with(func(o *outcome) { o.detail = []string{"400", "bad input"} })},
		{id: "A12/second-sends-no-byte", fault: connFault{conns: []int{2}}, answers: []answer{drop, ok200}, want: failure(unknown, 0, 1).with(func(o *outcome) { o.dials = 2 })},
		{id: "A12/second-429", answers: []answer{drop, refusal(429, `{"code":"rate_limited","error":"slow"}`)}, want: failure(unknown, 0, 2)},
		{id: "A12/second-409-key-taken", answers: []answer{drop, refusal(409, `{"code":"key_taken","error":"key belongs to another message"}`)}, want: failure(unknown, 0, 2)},
		{id: "A13/408", answers: []answer{refusal(408, `{"error":"timed out"}`), ok200}, want: success(2, 1)},
		{id: "A13/408-cut", answers: []answer{{Status: 408, Body: `{"error":"timed out"}`, Cut: true}, ok200}, want: success(2, 1)},
		{id: "A14/500", answers: []answer{refusal(500, `{"error":"internal"}`), ok200}, want: success(2, 1)},
		{id: "A14/500-cut", answers: []answer{{Status: 500, Body: `{"error":"internal"}`, Cut: true}, ok200}, want: success(2, 1)},
		{id: "A14/503-no-definite-code", answers: []answer{refusal(503, `{"code":"bus_unanswered","error":"the bus did not answer"}`), ok200}, want: success(2, 1)},
		{id: "A15/408-then-500", answers: []answer{refusal(408, `{"error":"timed out"}`), refusal(500, `{"error":"internal"}`)}, want: failure(unknown, anyValue, 2)},
		{id: "A15/500-then-408", answers: []answer{refusal(500, `{"error":"internal"}`), refusal(408, `{"error":"timed out"}`)}, want: failure(unknown, anyValue, 2)},
		{id: "A15/500-then-no-answer", answers: []answer{refusal(500, `{"error":"internal"}`), drop}, want: failure(unknown, anyValue, 2)},
		{id: "A15/408-then-400", answers: []answer{refusal(408, `{"error":"timed out"}`), refusal(400, invalid)}, want: failure(unknown, anyValue, 2)},
		{id: "A17", answers: []answer{refusal(429, `{"code":"rate_limited","error":"slow","retry_after_seconds":1}`)}, want: failure(no, 429, 1).with(func(o *outcome) { o.code = "rate_limited" })},
		{id: "A18", answers: []answer{refusal(400, `{"code":"invalid","error":"bad input","retry_after_seconds":1}`)}, want: failure(no, 400, 1).with(func(o *outcome) { o.code = "invalid"; o.effects = 0 })},
		{id: "A19", answers: []answer{{Status: 403, Body: refused, Cut: true}}, want: failure(no, 403, 1)},
		{id: "A20", answers: []answer{{Status: 403, Body: refused, Stall: true}}, want: failure(no, 403, 1)},
		{id: "A21/plain-text", answers: []answer{refusal(400, "bad input")}, want: failure(no, 400, 1)},
		{id: "A21/number-code", answers: []answer{refusal(400, `{"code":7,"error":"bad input"}`)}, want: failure(no, 400, 1).with(func(o *outcome) { o.notCode = "7" })},
		{id: "A24/stream-full", answers: []answer{refusal(503, `{"code":"stream_full","error":"queue has reached capacity"}`)}, want: failure(no, 503, 2).with(func(o *outcome) { o.code = "stream_full"; o.effects = 0 })},
		{id: "A24/stream-full-other-words", answers: []answer{refusal(503, `{"code":"stream_full","error":"the stream is out of room"}`)}, want: failure(no, 503, 2).with(func(o *outcome) { o.code = "stream_full"; o.effects = 0 })},
		{id: "A24/control-unrelated-code-same-words", answers: []answer{refusal(503, `{"code":"bus_unanswered","error":"queue has reached capacity"}`)}, want: failure(unknown, 503, 2)},
		{id: "A24/control-not-sent-words-no-code", answers: []answer{refusal(503, `{"error":"`+contracts.MessageNotSentPrefix+`"}`)}, want: failure(unknown, 503, 2)},
		{id: "A25/not-sent-twice", answers: []answer{refusal(503, `{"code":"not_sent","error":"capacity refused this write before storage"}`)}, want: failure(no, 503, 2).with(func(o *outcome) { o.code = "not_sent"; o.effects = 0 })},
		{id: "A25/lost-then-not-sent", answers: []answer{drop, refusal(503, `{"code":"not_sent","error":"capacity refused this write before storage"}`)}, want: failure(unknown, 0, 2)},
		{id: "A26/cut", answers: []answer{{Body: receipt, Cut: true}}, want: failure(answerLost, 200, 1)},
		{id: "A26/stall", answers: []answer{{Body: receipt, Stall: true}}, want: failure(answerLost, 200, 1)},
		{id: "A27/204", answers: []answer{{Status: 204}}, want: silent(1)},
		{id: "A27/not-json", answers: []answer{{Body: "not JSON"}}, want: silent(1)},
		{id: "A28", answers: []answer{refusal(202, kept)}, want: failure(yes, 202, 1).with(func(o *outcome) { o.effects = 1 })},
		{id: "A29/cut", answers: []answer{{Status: 202, Body: kept, Cut: true}}, want: failure(yes, 202, 1)},
		{id: "A29/stall", answers: []answer{{Status: 202, Body: kept, Stall: true}}, want: failure(yes, 202, 1)},
		{id: "A29/malformed", answers: []answer{refusal(202, `{"event_id":`)}, want: failure(yes, 202, 1)},
		{id: "A30/empty-object", answers: []answer{refusal(202, `{}`)}, want: failure(yes, 202, 1)},
		{id: "A30/empty-event-id", answers: []answer{refusal(202, `{"event_id":""}`)}, want: failure(yes, 202, 1)},
		{id: "A30/number-event-id", answers: []answer{refusal(202, `{"event_id":12}`)}, want: failure(yes, 202, 1)},
		{id: "A31/lost-then-202", answers: []answer{drop, refusal(202, kept)}, want: failure(yes, 202, 2).with(func(o *outcome) { o.effects = 1 })},
		{id: "A31/500-then-202", answers: []answer{refusal(500, `{"error":"internal"}`), refusal(202, kept)}, want: failure(yes, 202, 2).with(func(o *outcome) { o.effects = 1 })},
		{id: "A32", answers: []answer{refusal(409, `{"code":"key_taken","error":"key belongs to another message"}`)}, want: failure(conflict, 409, 1).with(func(o *outcome) { o.code = "key_taken"; o.effects = 0 })},
		{id: "A33", answers: []answer{{Body: scrubbed}}, want: failure("", anyValue, 1)},
		{id: "A35/before-dial", cancel: cancelBefore, answers: []answer{ok200}, want: failure(no, 0, 0).with(func(o *outcome) { o.dials = 0 })},
		{id: "A35/open-no-byte", cancel: cancelBlocked, fault: connFault{conns: everyConn}, answers: []answer{ok200}, want: failure(no, 0, 0).with(func(o *outcome) { o.dials = 1 })},
		{id: "A36/before-headers", cancel: cancelReached, answers: []answer{hold}, want: failure(unknown, 0, 1).with(func(o *outcome) { o.dials = 1 })},
		{id: "A36/short-write", cancel: cancelBlocked, fault: connFault{conns: everyConn, prefix: 10}, answers: []answer{ok200}, want: failure(unknown, 0, 0).with(func(o *outcome) { o.dials = 1 })},
		{id: "A37/200", cancel: cancelBodyReached, answers: []answer{{Body: receipt, Stall: true}}, want: failure(answerLost, 200, 1)},
		{id: "A37/202", cancel: cancelBodyReached, answers: []answer{{Status: 202, Body: kept, Stall: true}}, want: failure(yes, 202, 1)},
		{id: "A38", cancel: cancelBodyReached, answers: []answer{{Status: 403, Body: refused, Stall: true}}, want: failure(no, 403, 1)},
		{id: "A39/after-sent", cancel: cancelInPause, answers: []answer{drop, ok200}, want: failure(unknown, 0, 1).with(func(o *outcome) { o.dials = 1 })},
		{id: "A39/after-no-byte", cancel: cancelInPause, fault: connFault{conns: everyConn}, answers: []answer{ok200}, want: failure(no, 0, 0).with(func(o *outcome) { o.dials = 1 })},
		{id: "A40", roundTrip: true, answers: []answer{ok200}, want: failure(unknown, 0, 0).with(func(o *outcome) { o.trips = 2 })},
		{id: "A45", answers: []answer{{Status: 400, EchoCredentials: true}}, want: failure(no, 400, 1)},
		{id: "A49", fault: connFault{conns: firstConn}, answers: []answer{refusal(403, refused)}, want: failure(no, 403, 1).with(func(o *outcome) { o.dials = 2 })},
		{id: "interface/refused-first", refuseFrom: 1, answers: []answer{ok200}, want: failure(no, 409, 0).with(func(o *outcome) { o.code = "turn_over"; o.effects = 0; o.trips = 1 })},
		{id: "interface/unknown-then-refused", refuseFrom: 2, answers: []answer{drop, ok200}, want: failure(unknown, 0, 1).with(func(o *outcome) { o.code = "TRANSPORT"; o.detail = []string{"turn_over"}; o.trips = 2 })},
	}
}

type local = agentsockettest.Answer

func socketCases() []socketCase {
	shut := sessionA()
	shut.Shut = true
	silentSocket := socketOutcome{status: anyValue, posts: 1, effects: anyValue, dials: anyValue}
	var cases []socketCase
	for _, route := range agentsockettest.LocalWrites {
		cases = append(cases, socketCase{id: "A16" + route, route: route, answers: []local{{Drop: true}}, want: sfail(unknown, 0, 1).with(func(o *socketOutcome) { o.code = "OUTCOME_UNKNOWN"; o.effects = anyValue })})
	}
	return append(cases,
		socketCase{id: "A01", answers: []local{{Body: `{"added":["notifications.team.infra.all"]}`}}, want: sdone(1)},
		socketCase{id: "A02", refuse: func(n int) bool { return n <= 2 }, answers: []local{{Body: `{}`}}, want: sdone(1).with(func(o *socketOutcome) { o.dials = 3 })},
		socketCase{id: "A03/no-socket", noSocket: true, bound: 400 * time.Millisecond, want: sfail(no, anyValue, 0).with(func(o *socketOutcome) { o.code = "not_connected" })},
		socketCase{id: "A03/closes-unanswered", refuse: func(int) bool { return true }, bound: 400 * time.Millisecond, answers: []local{{Body: `{}`}}, want: sfail(no, anyValue, 0).with(func(o *socketOutcome) { o.code = "not_connected"; o.effects = 0 })},
		socketCase{id: "A06", session: []local{shut, sessionA()}, answers: []local{{Body: `{}`}}, want: sdone(1).with(func(o *socketOutcome) { o.dials = 2 })},
		socketCase{id: "A07", session: []local{shut, shut, sessionA()}, answers: []local{{Body: `{}`}}, want: sfail(no, anyValue, 0).with(func(o *socketOutcome) { o.effects = 0; o.dials = 2 })},
		socketCase{id: "A17", answers: []local{{Status: 429, Body: `{"code":"rate_limited","error":"slow","retry_after_seconds":1}`}}, want: sfail(no, 429, 1).with(func(o *socketOutcome) { o.code = "rate_limited"; o.effects = 0 })},
		socketCase{id: "A18", answers: []local{{Status: 400, Body: `{"code":"invalid","error":"bad input","retry_after_seconds":1}`}}, want: sfail(no, 400, 1).with(func(o *socketOutcome) { o.code = "invalid"; o.effects = 0 })},
		socketCase{id: "A19", answers: []local{{Status: 403, Body: refused, Cut: true}}, want: sfail(no, 403, 1)},
		socketCase{id: "A20", bound: 500 * time.Millisecond, answers: []local{{Status: 403, Body: refused, Stall: true}}, want: sfail(no, 403, 1)},
		socketCase{id: "A21/plain-text", answers: []local{{Status: 400, Body: "bad input"}}, want: sfail(no, 400, 1)},
		socketCase{id: "A21/number-code", answers: []local{{Status: 400, Body: `{"code":7,"error":"bad input"}`}}, want: sfail(no, 400, 1).with(func(o *socketOutcome) { o.notCode = "7" })},
		socketCase{id: "A22/role", route: "/role", answers: []local{{Status: 503, Body: `{"code":"not_connected","error":"offline"}`}}, want: sfail(no, 503, 1).with(func(o *socketOutcome) { o.code = "not_connected"; o.effects = 0 })},
		socketCase{id: "A22/unsubscribe-all", route: "/unsubscribe", answers: []local{{Status: 503, Body: `{"code":"not_connected","error":"offline"}`}}, want: sfail(no, 503, 1).with(func(o *socketOutcome) { o.code = "not_connected"; o.effects = 0 })},
		socketCase{id: "A23/408", answers: []local{{Status: 408, Body: `{}`}}, want: silentSocket},
		socketCase{id: "A23/500", answers: []local{{Status: 500, Body: `{}`}}, want: silentSocket},
		socketCase{id: "A26/cut", answers: []local{{Body: `{"added":[]}`, Cut: true}}, want: sfail(unknown, 200, 1).with(func(o *socketOutcome) { o.code = "OUTCOME_UNKNOWN" })},
		socketCase{id: "A26/stall", bound: 500 * time.Millisecond, answers: []local{{Body: `{"added":[]}`, Stall: true}}, want: sfail(unknown, 200, 1).with(func(o *socketOutcome) { o.code = "OUTCOME_UNKNOWN" })},
		socketCase{id: "A35/before-dial", cancel: cancelBefore, answers: []local{{Body: `{}`}}, want: sfail(no, anyValue, 0)},
		socketCase{id: "A35/open-no-byte", cancel: cancelReached, session: []local{shut, {Hold: true}}, answers: []local{{Body: `{}`}}, want: sfail(no, anyValue, 0)},
		socketCase{id: "A36", cancel: cancelReached, answers: []local{{Hold: true}}, want: sfail(unknown, 0, 1).with(func(o *socketOutcome) { o.code = "OUTCOME_UNKNOWN" })},
		socketCase{id: "A37/200", cancel: cancelBodyReached, answers: []local{{Body: `{"added":[]}`, Stall: true}}, want: sfail(unknown, 200, 1).with(func(o *socketOutcome) { o.code = "OUTCOME_UNKNOWN" })},
		socketCase{id: "A38", cancel: cancelBodyReached, answers: []local{{Status: 403, Body: refused, Stall: true}}, want: sfail(no, 403, 1)},
		socketCase{id: "T16", session: []local{{Body: `{"session":123}`}}, answers: []local{{Body: `{}`}}, want: socketOutcome{invalidSession: true, status: anyValue, posts: 0, effects: 0, dials: anyValue}},
	)
}

// TestTheOutcomeOfACallFollowsCases13A drives the listener client, on HTTP/1.1 and on HTTP/2 over
// TLS, and the socket client through fakes that give each input class of cases13-A, one row each.
func TestTheOutcomeOfACallFollowsCases13A(t *testing.T) {
	t.Parallel()
	for _, tc := range listenerCases() {
		for _, tr := range transports() {
			if tc.only2 && !tr.tls {
				continue
			}
			t.Run(tc.id+"/"+tr.name, func(t *testing.T) {
				t.Parallel()
				runListener(t, tc, tr)
			})
		}
	}
	for _, tc := range socketCases() {
		t.Run(tc.id+"/U", func(t *testing.T) {
			t.Parallel()
			runSocket(t, tc)
		})
	}
	t.Run("control/L2-serves-HTTP2", func(t *testing.T) {
		t.Parallel()
		f := listenerclienttest.NewHTTP2(t)
		f.Script(http.MethodPost, sendRoute, ok200)
		transport, _ := f.Transport(t, nil)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL()+sendRoute, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if requests := f.Requests(); len(requests) != 1 || requests[0].Proto != 2 || response.ProtoMajor != 2 {
			t.Fatalf("requests %+v, answer over HTTP/%d; want one request and its answer over HTTP/2", requests, response.ProtoMajor)
		}
	})
}
