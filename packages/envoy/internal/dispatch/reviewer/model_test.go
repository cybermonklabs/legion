package reviewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// standInTokens is what the stand-in reports a text costs in tokens (modeltest's own count).
func standInTokens(text string) int { return max(utf8.RuneCountInString(text)/4, 1) }

// A reply that is not the object its schema names is asked again, and the call holds every try:
// their number, their tokens and their cost summed, and the last reply's model.
func TestAMalformedReplyIsAskedAgainAndEachTryIsRecorded(t *testing.T) {
	const notJSON = "I will rewrite the text first, then write the object."
	good := rewriteReply(t, keptRewrite())
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: notJSON}},
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: good}},
	)
	m := chatModel(stand.URL, "rewriter")
	m.Model.Price = agentloop.Price{Input: 2, Output: 10}
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
	if err != nil {
		t.Fatal(err)
	}
	if want := keptRewrite(); !reflect.DeepEqual(rewritten.Text, want) || rewritten.NotApplied != nil {
		t.Errorf("the second try's rewrite = %+v, not applied %v; want %+v applied", rewritten.Text, rewritten.NotApplied, want)
	}
	requests := stand.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests, want the malformed try and one more", len(requests))
	}
	input := standInTokens(requests[0].Text) + standInTokens(requests[1].Text)
	output := standInTokens(notJSON) + standInTokens(good)
	want := Call{Purpose: PurposeRewrite, Deployment: "rewriter", Attempts: 2, Served: "rewriter",
		Usage: agentloop.Usage{Input: input, Output: output, Metered: true}}
	if len(rewritten.Calls) != 1 {
		t.Fatalf("calls = %+v, want the one rewrite call", rewritten.Calls)
	}
	got := rewritten.Calls[0]
	cost := got.Usage.CostUSD
	got.Usage.CostUSD, got.Elapsed = 0, 0
	if got != want {
		t.Errorf("call = %+v, want %+v", got, want)
	}
	if wantCost := float64(2*input+10*output) / 1e6; math.Abs(cost-wantCost) > 1e-12 {
		t.Errorf("the call cost %v, want both tries' %v", cost, wantCost)
	}
}

// A call makes three tries at most: a reply malformed on each ends the call on that fault, with
// the three tries recorded.
func TestAMalformedReplyIsAskedAgainTwiceAtMost(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: "No object here."}})
	rewritten, err := Rewrite(t.Context(), chatModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{})
	var failure *ModelError
	if !errors.As(err, &failure) || failure.Fault != agentloop.FaultMalformed {
		t.Fatalf("err = %v, want a malformed reply", err)
	}
	if got := len(stand.Requests()); got != 3 {
		t.Errorf("%d requests, want 3: the try and two more", got)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 3 || rewritten.Calls[0].Fault != agentloop.FaultMalformed {
		t.Errorf("calls = %+v, want one call of 3 tries that ended malformed", rewritten.Calls)
	}

	// A reply that fits the schema and that the caller still cannot use is malformed too.
	stand = modeltest.New(t,
		modeltest.Rule{Contains: defineMarker, Once: true, Reply: modeltest.Reply{Text: `{"definitions":[]}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The database.","links":[]}]}`}},
	)
	defined, err := Define(t.Context(), chatModel(stand.URL, "definer"), []RuleSet{RuleNoslop}, askRecord(), []string{"store"}, Answer{})
	if err != nil || len(defined.Definitions) != 1 {
		t.Fatalf("Define = %+v, %v, want the second try's definition", defined, err)
	}
	if len(defined.Calls) != 1 || defined.Calls[0].Attempts != 2 || defined.Calls[0].Fault != "" {
		t.Errorf("calls = %+v, want one call of 2 tries that answered", defined.Calls)
	}
}

// A try whose Anthropic stream a proxy ended before its message_stop is a stream that broke, not
// a refusal, so it is asked again as a malformed reply is, and the second try's answer is the
// call's.
func TestAStreamThatBrokeIsAskedAgain(t *testing.T) {
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: `{"rewritten":`, CutBeforeStop: true}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}},
	)
	rewritten, err := Rewrite(t.Context(), anthropicModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 2 || len(stand.Requests()) != 2 {
		t.Fatalf("calls = %+v over %d requests, want one call of two tries", rewritten.Calls, len(stand.Requests()))
	}
}

// Only a malformed reply or a stream that broke is asked again: a provider's error status, a
// refusal, a reply cut at its length or a call past its bound ends the call on the first try.
func TestOnlyAMalformedReplyIsAskedAgain(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply modeltest.Reply
		fault agentloop.Fault
	}{
		{"a request the provider refuses", modeltest.Reply{Status: http.StatusBadRequest, Text: "the request is refused"}, agentloop.FaultProviderError},
		{"a reply past the time bound", modeltest.Reply{Text: rewriteReply(t, keptRewrite()), Delay: 5 * time.Second}, agentloop.FaultTime},
	} {
		t.Run(test.name, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: test.reply})
			m := chatModel(stand.URL, "rewriter")
			m.Timeout = 500 * time.Millisecond
			rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
			var failure *ModelError
			if !errors.As(err, &failure) {
				t.Fatalf("err = %v, want a *ModelError", err)
			}
			if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 1 {
				t.Errorf("calls = %+v, want one call of one try", rewritten.Calls)
			}
			if got := len(stand.Requests()); got != 1 {
				t.Errorf("%d requests, want 1", got)
			}
		})
	}
}

// Every try runs inside the call's one time bound: a second try gets what time the first left,
// and the call ends at the bound.
func TestATryAgainEndsAtTheCallsBound(t *testing.T) {
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: "No object here.", Delay: 600 * time.Millisecond}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite()), Delay: 5 * time.Second}},
	)
	m := chatModel(stand.URL, "rewriter")
	m.Timeout = time.Second
	started := time.Now()
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
	took := time.Since(started)
	var failure *ModelError
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a *ModelError", err)
	}
	if took > m.Timeout+500*time.Millisecond {
		t.Errorf("the call took %s, past its bound of %s", took, m.Timeout)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 2 {
		t.Errorf("calls = %+v, want one call of 2 tries", rewritten.Calls)
	}
}

// A try again that the pacer cannot serve inside the call's bound is not made: the call ends on
// the malformed reply before it, and only the try made is recorded.
func TestATryAgainThatCannotStartInsideTheBoundIsNotMade(t *testing.T) {
	// The malformed reply holds the whole reply bound, by the stand-in's count, so the first
	// try's settlement gives back next to nothing of its charge.
	notJSON := strings.Repeat("No object here. ", DefaultOutputTokens*4/len("No object here. "))
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: notJSON}})
	m := chatModel(stand.URL, "rewriter")
	m.Timeout = 5 * time.Second
	// A quota of one and a half tries a minute serves the first try at once, and the second only
	// about 20 s later, well past the call's bound; nothing moves the pacer's clock.
	tokens := rewriteCharge(t)
	m = pacedOn(m, clocktest.New(time.Now()), tokens+tokens/2)
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
	var failure *ModelError
	if !errors.As(err, &failure) || failure.Fault != agentloop.FaultMalformed {
		t.Fatalf("err = %v, want the first try's malformed reply", err)
	}
	if got := len(stand.Requests()); got != 1 {
		t.Errorf("%d requests, want the one try the pacer served", got)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 1 {
		t.Errorf("calls = %+v, want one call of one try", rewritten.Calls)
	}
}

// rewriteCharge is what the pacer charges each try of a rewrite of askRecord: its prompt's
// estimated tokens and its whole reply bound.
func rewriteCharge(t *testing.T) int {
	t.Helper()
	p, err := prepare(PurposeRewrite, []RuleSet{RuleNoslop}, askRecord(), extra{})
	if err != nil {
		t.Fatal(err)
	}
	return modelpace.Charge(utf8.RuneCountInString(p.system)+utf8.RuneCountInString(p.input), DefaultOutputTokens)
}

// pacedOn is m paced on a deployment whose quota is quota tokens a minute, with fake as the clock of
// the pacer and of m's bound, which stands still until the test moves it, so nothing the calls take
// refills.
func pacedOn(m Model, fake *clocktest.Fake, quota int) Model {
	m.Pace = modelpace.New(modelpace.Config{Quotas: map[string]int{"rewriter": quota}, Now: fake.Now, Sleep: fake.Sleep}).Join(modelpace.Share{
		Deployment: modelpace.Deployment{Kind: "azure", Host: "stand-in", Name: "rewriter"},
	})
	m.Clock = fake
	return m
}

// holds says whether pace serves tokens at once. A reservation that would wait is refused rather
// than waited on, since its context's deadline is the pacer's present, and a refused one takes
// nothing; a served one takes the tokens.
func holds(t *testing.T, pace *modelpace.Caller, fake *clocktest.Fake, tokens int) bool {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), fake.Now())
	defer cancel()
	_, err := pace.Reserve(ctx, 0, tokens)
	if err != nil && !errors.Is(err, modelpace.ErrPastDeadline) {
		t.Fatalf("reserve %d tokens: %v", tokens, err)
	}
	return err == nil
}

// chatHandler is a Chat Completions deployment that streams reply in one chunk, then its finish,
// then a chunk that carries usage where usage is not nil, then the stream's end. Where cut, it
// breaks the stream after the reply's chunk, as a connection lost mid-reply does.
func chatHandler(reply string, usage map[string]int, cut bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(choices []any, usage any) {
			data, err := json.Marshal(map[string]any{"id": "chatcmpl-test", "object": "chat.completion.chunk", "created": 1, "model": "rewriter", "choices": choices, "usage": usage})
			if err != nil {
				panic(err)
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			w.(http.Flusher).Flush()
		}
		send([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": reply}, "finish_reason": nil}}, nil)
		if cut {
			panic(http.ErrAbortHandler)
		}
		send([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, nil)
		if usage != nil {
			send([]any{}, usage)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

// serve is handler's URL on a test server of its own.
func serve(t *testing.T, handler http.Handler) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

// A try records how long it waited for the pacer and how long its model call took, apart, on the
// model's clock: a try that waits for half a minute's tokens records half a minute of queue, and a
// reply the model takes 200 ms to give that much of model time.
func TestATryRecordsItsQueueAndModelTimes(t *testing.T) {
	const held = 200 * time.Millisecond
	fake := clocktest.New(time.Now())
	reply := chatHandler(rewriteReply(t, keptRewrite()), nil, false)
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.Advance(held)
		reply(w, r)
	}))
	charge := rewriteCharge(t)
	m := chatModel(url, "rewriter")
	m.Timeout = time.Minute
	m = pacedOn(m, fake, 2*charge)
	if _, err := m.Pace.Reserve(t.Context(), 0, 2*charge); err != nil {
		t.Fatalf("spend the minute's quota: %v", err)
	}
	// The try's run arms its bound on the fake too, so the test moves the fake through the
	// pacer's wait alone, as the stand-in moves it through the model's time.
	type outcome struct {
		rewritten Rewritten
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
		done <- outcome{rewritten, err}
	}()
	armed := fake.AwaitArmed(t, "the try's wait for half the minute's quota", 1)
	fake.Set(armed[0])
	got := testwait.Receive(t, "the rewrite's end", done)
	if got.err != nil || len(got.rewritten.Calls) != 1 {
		t.Fatalf("Rewrite = %+v, %v, want the one rewrite call", got.rewritten.Calls, got.err)
	}
	if call := got.rewritten.Calls[0]; call.Queued != 30*time.Second || call.Elapsed != held {
		t.Errorf("the call queued %s and took %s, want 30s of queue, a charge at a quota of two a minute, and the %s the model took", call.Queued, call.Elapsed, held)
	}
}

// A try the pacer refuses after it waited records that wait as queue too: a settlement's debt,
// 10 s into the try's wait, makes the wait longer than the time the call has left.
func TestATryRefusedAfterItWaitedRecordsItsQueue(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}})
	charge := rewriteCharge(t)
	fake := clocktest.New(time.Now())
	m := pacedOn(chatModel(stand.URL, "rewriter"), fake, charge)
	m.Timeout = 90 * time.Second
	spent, err := m.Pace.Reserve(t.Context(), 0, charge)
	if err != nil {
		t.Fatalf("spend the minute's quota: %v", err)
	}
	type outcome struct {
		rewritten Rewritten
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
		done <- outcome{rewritten, err}
	}()
	fake.AwaitArmed(t, "the try's wait for the minute's quota", 1)
	fake.Advance(10 * time.Second)
	spent.Settle(2 * charge)
	got := testwait.Receive(t, "the rewrite's end", done)
	if !errors.Is(got.err, modelpace.ErrPastDeadline) || len(got.rewritten.Calls) != 1 || got.rewritten.Calls[0].Attempts != 0 {
		t.Fatalf("Rewrite = %+v, %v, want one call of no try, refused by the pacer", got.rewritten.Calls, got.err)
	}
	if queued := got.rewritten.Calls[0].Queued; queued != 10*time.Second {
		t.Errorf("the refused try recorded %s of queue, want the 10s it waited", queued)
	}
	if requests := len(stand.Requests()); requests != 0 {
		t.Errorf("the stand-in got %d requests, want none", requests)
	}
}

// A try whose usage the provider reported settles its reservation to that usage: what the
// deployment holds after it is the quota less the tokens the stand-in counted, exactly.
func TestAMeteredTrySettlesToItsUsage(t *testing.T) {
	good := rewriteReply(t, keptRewrite())
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: good}})
	charge := rewriteCharge(t)
	fake := clocktest.New(time.Now())
	m := pacedOn(chatModel(stand.URL, "rewriter"), fake, charge)
	if _, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}); err != nil {
		t.Fatal(err)
	}
	requests := stand.Requests()
	if len(requests) != 1 {
		t.Fatalf("%d requests, want one", len(requests))
	}
	left := charge - standInTokens(requests[0].Text) - standInTokens(good)
	if holds(t, m.Pace, fake, left+1) {
		t.Errorf("the deployment serves %d tokens after the try, more than its quota of %d less what the try used", left+1, charge)
	}
	if !holds(t, m.Pace, fake, left) {
		t.Errorf("the deployment does not serve %d tokens after the try, its quota of %d less what the try used: the try kept more of its charge", left, charge)
	}
}

// anthropicStream is an Anthropic Messages service that streams reply in one text block, with
// start as message_start's usage and delta as message_delta's.
func anthropicStream(t *testing.T, reply string, start, delta map[string]int) string {
	t.Helper()
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string, data any) {
			encoded, err := json.Marshal(data)
			if err != nil {
				panic(err)
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, encoded)
			w.(http.Flusher).Flush()
		}
		send("message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": "rewriter", "content": []any{},
			"stop_reason": nil, "stop_sequence": nil, "usage": start,
		}})
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": reply}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": delta})
		send("message_stop", map[string]any{"type": "message_stop"})
	}))
}

// A metered try on Anthropic Messages, the kind Rewrite and Define's group speaks in production,
// settles to all four counts it reported: input, cache writes, cache reads and output. The
// deployment holds the quota less their sum after it, exactly.
func TestAnAnthropicTrySettlesToItsCacheCountsToo(t *testing.T) {
	charge := rewriteCharge(t)
	url := anthropicStream(t, rewriteReply(t, keptRewrite()),
		map[string]int{"input_tokens": 100, "output_tokens": 1, "cache_creation_input_tokens": 2_000, "cache_read_input_tokens": 3_000},
		map[string]int{"output_tokens": 400})
	fake := clocktest.New(time.Now())
	m := pacedOn(anthropicModel(url, "rewriter"), fake, charge)
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
	if err != nil || len(rewritten.Calls) != 1 {
		t.Fatalf("Rewrite = %+v, %v, want one call", rewritten.Calls, err)
	}
	u := rewritten.Calls[0].Usage
	if !u.Metered || u.CacheWrite == 0 || u.CacheRead == 0 {
		t.Fatalf("usage %+v, want it metered with the stream's cache writes and reads", u)
	}
	left := charge - (u.Input + u.CacheWrite + u.CacheRead + u.Output)
	if holds(t, m.Pace, fake, left+1) {
		t.Errorf("the deployment serves %d tokens after the try, more than its quota less every token the try used: the settlement left out a count", left+1)
	}
	if !holds(t, m.Pace, fake, left) {
		t.Errorf("the deployment does not serve %d tokens after the try, its quota less what the try used", left)
	}
}

// A try settles only to usage the provider reported: a report of zero tokens is a free call, which
// gives back the whole charge, and a try the provider reported no usage for, or whose stream broke
// before its usage came, keeps its whole reservation, since what it used is unknown.
func TestATrySettlesOnlyToReportedUsage(t *testing.T) {
	good := rewriteReply(t, keptRewrite())
	for _, row := range []struct {
		name  string
		reply string
		usage map[string]int
		cut   bool
		// keeps says the try keeps its whole charge, so the deployment serves no token after it;
		// else it gives back the whole charge.
		keeps bool
	}{
		{name: "AMeteredZeroUsageTrySettlesToZero", reply: good, usage: map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}},
		{name: "AnUnmeteredTryKeepsItsReservation", reply: good, keeps: true},
		{name: "AnInterruptedStreamKeepsItsReservation", reply: strings.Repeat("The rewrite begins ", 50), usage: map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}, cut: true, keeps: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			charge := rewriteCharge(t)
			fake := clocktest.New(time.Now())
			m := pacedOn(chatModel(serve(t, chatHandler(row.reply, row.usage, row.cut)), "rewriter"), fake, charge)
			rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
			var failure *ModelError
			if (err != nil) != row.cut || (row.cut && !errors.As(err, &failure)) || len(rewritten.Calls) != 1 || rewritten.Calls[0].Usage.Metered == row.keeps {
				t.Fatalf("Rewrite = %+v, %v, want one call, metered %t, failed %t", rewritten.Calls, err, !row.keeps, row.cut)
			}
			if row.keeps && holds(t, m.Pace, fake, 1) {
				t.Error("the deployment serves a token after the try, want its whole charge kept")
			}
			if !row.keeps && !holds(t, m.Pace, fake, charge) {
				t.Errorf("the deployment does not serve its whole quota of %d after the try", charge)
			}
		})
	}
}

// A try the pacer served when the call's time was spent is never sent, so it gives back its whole
// charge: the try waits the whole minute of its bound for the deployment to refill.
func TestATryThatIsNeverSentGivesBackItsCharge(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}})
	charge := rewriteCharge(t)
	fake := clocktest.New(time.Now())
	m := pacedOn(chatModel(stand.URL, "rewriter"), fake, charge)
	m.Timeout = time.Minute
	if _, err := m.Pace.Reserve(t.Context(), 0, charge); err != nil {
		t.Fatalf("spend the minute's quota: %v", err)
	}
	fake.MoveAtEachArm(t)
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
	if !errors.Is(err, context.DeadlineExceeded) || len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 0 {
		t.Fatalf("Rewrite = %+v, %v, want one call of no try, ended on its deadline", rewritten.Calls, err)
	}
	if requests := len(stand.Requests()); requests != 0 {
		t.Fatalf("the stand-in got %d requests, want none", requests)
	}
	if !holds(t, m.Pace, fake, charge) {
		t.Errorf("the deployment does not serve its whole quota of %d after a try that was never sent", charge)
	}
}

// gatewayReply is one answer of heldGateway: how long it holds the request before it answers;
// then a 429 that names retryAfter seconds, where that is set, else reply, generated for
// generation more.
type gatewayReply struct {
	hold, generation time.Duration
	retryAfter       int
	reply            string
}

// heldGateway is the URL of an Anthropic Messages service that answers its requests with
// replies in turn, the last again once they run out, and moves fake through each hold and each
// generation as it answers, as the model gateway takes that time on the model's clock; and the
// count of the requests it got.
func heldGateway(t *testing.T, fake *clocktest.Fake, replies ...gatewayReply) (string, *atomic.Int32) {
	t.Helper()
	var got atomic.Int32
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r := replies[min(int(got.Add(1)), len(replies))-1]
		fake.Advance(r.hold)
		if r.retryAfter > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", strconv.Itoa(r.retryAfter))
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"every deployment of the pool is cooling down"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string, data any) {
			encoded, err := json.Marshal(data)
			if err != nil {
				panic(err)
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, encoded)
			w.(http.Flusher).Flush()
		}
		send("message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_gateway", "type": "message", "role": "assistant", "model": "rewriter", "content": []any{},
			"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 100, "output_tokens": 1},
		}})
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		fake.Advance(r.generation)
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": r.reply}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 400}})
		send("message_stop", map[string]any{"type": "message_stop"})
	}))
	return url, &got
}

// gatewayModel is the model gateway's model at url, with the gateway's bound and hold, on fake.
func gatewayModel(url string, fake *clocktest.Fake) Model {
	m := anthropicModel(url, "rewriter")
	m.Timeout, m.Hold, m.Clock = GatewayTimeout, GatewayHold, fake
	return m
}

// gatewayCall is the end of one call made on a goroutine of its own: the calls it made and its
// error.
type gatewayCall struct {
	calls []Call
	err   error
}

// callFor starts a call of purpose to m on a goroutine of its own, a rewrite of askRecord or a
// definition of its "store", and answers where its end arrives.
func callFor(t *testing.T, m Model, purpose string) <-chan gatewayCall {
	t.Helper()
	done := make(chan gatewayCall, 1)
	go func() {
		if purpose == PurposeDefine {
			defined, err := Define(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), []string{"store"}, Answer{})
			done <- gatewayCall{defined.Calls, err}
			return
		}
		rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{})
		done <- gatewayCall{rewritten.Calls, err}
	}()
	return done
}

// A call of the model gateway's model may take 270 s (GatewayTimeout), its wait for the pacer
// included. A rewrite the gateway holds for its whole hold (GatewayHold, 60.75 s) and then
// generates until a second before that bound is answered; one it generates until a second past
// the bound ends on its run's time fault.
func TestAGatewayCallEndsAtTheGatewaysBound(t *testing.T) {
	if GatewayTimeout != 270*time.Second || GatewayHold != 60*time.Second+750*time.Millisecond {
		t.Fatalf("the gateway's bound is %s and its hold %s, want 4m30s and 1m0.75s", GatewayTimeout, GatewayHold)
	}
	for _, row := range []struct {
		name     string
		ends     time.Duration
		answered bool
	}{
		{name: "answered a second inside the bound", ends: GatewayTimeout - time.Second, answered: true},
		{name: "answered a second past the bound", ends: GatewayTimeout + time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			url, _ := heldGateway(t, fake, gatewayReply{hold: GatewayHold, generation: row.ends - GatewayHold, reply: rewriteReply(t, keptRewrite())})
			got := testwait.Receive(t, "the rewrite's end", callFor(t, gatewayModel(url, fake), PurposeRewrite))
			var failure *ModelError
			switch {
			case row.answered && (got.err != nil || len(got.calls) != 1 || got.calls[0].Elapsed != row.ends):
				t.Fatalf("Rewrite = %+v, %v, want one call answered after %s", got.calls, got.err, row.ends)
			case !row.answered && (!errors.As(got.err, &failure) || failure.Fault != agentloop.FaultTime):
				t.Fatalf("Rewrite = %+v, %v, want the run's time fault at %s", got.calls, got.err, GatewayTimeout)
			}
		})
	}
}

// The gateway answers a held request with its 429 where its own retry was refused too, and the
// model's run waits the retry-after it names, a minute, and sends the request again, which the
// gateway can hold again. That is answered within the gateway's bound, in one try: 60.75 s held,
// 60 s waited, 60.75 s held again and the longest rewrite (RewriteReplyTime), 251.5 s. The test
// moves the model's fake clock through the run's wait once it is armed; the gateway moves it
// through each hold and the generation.
func TestAGatewayCallOutlastsAResendTheGatewayHoldsAgain(t *testing.T) {
	fake := clocktest.New(time.Now())
	url, requests := heldGateway(t, fake,
		gatewayReply{hold: GatewayHold, retryAfter: 60},
		gatewayReply{hold: GatewayHold, generation: RewriteReplyTime, reply: rewriteReply(t, keptRewrite())})
	resent := fake.Now().Add(GatewayHold + time.Minute)
	done := callFor(t, gatewayModel(url, fake), PurposeRewrite)
	fake.AwaitArmedAt(t, "the run's wait for the retry-after the gateway named", resent)
	fake.Set(resent)
	got := testwait.Receive(t, "the rewrite's end", done)
	if want := 2*GatewayHold + time.Minute + RewriteReplyTime; got.err != nil || len(got.calls) != 1 || got.calls[0].Attempts != 1 || got.calls[0].Elapsed != want {
		t.Fatalf("Rewrite = %+v, %v, want one call of one try answered after %s", got.calls, got.err, want)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("the gateway got %d requests, want the held one and the one sent again", n)
	}
}

// The pacer serves a try of the gateway's model only while the call has one hold (GatewayHold)
// and its purpose's longest reply (RewriteReplyTime, DefineReplyTime) left after the wait, so it
// sends no try that a hold would leave no time to answer. A minute's wait for a deployment whose
// quota the test spent is served where the call's bound has that much and a second more after it,
// and the try, held and answered, ends a second inside the bound; where the bound is a second
// short of it the try is refused at once, and no request is sent. A call whose bound is shorter
// than a hold and its reply has its try served at once where the pacer needs no wait.
func TestTheGatewaysPacerServesATryOnlyWithTimeForAHoldAndItsReply(t *testing.T) {
	const defined = `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`
	rewritten := rewriteReply(t, keptRewrite())
	for _, row := range []struct {
		name, purpose, reply string
		bound                time.Duration
		spent, served        bool
	}{
		{name: "a rewrite with a hold and its reply left after the wait", purpose: PurposeRewrite, reply: rewritten,
			bound: time.Minute + GatewayHold + RewriteReplyTime + time.Second, spent: true, served: true},
		{name: "a rewrite a second short of that", purpose: PurposeRewrite, reply: rewritten,
			bound: time.Minute + GatewayHold + RewriteReplyTime - time.Second, spent: true},
		{name: "a definition with a hold and its reply left after the wait", purpose: PurposeDefine, reply: defined,
			bound: time.Minute + GatewayHold + DefineReplyTime + time.Second, spent: true, served: true},
		{name: "a definition a second short of that", purpose: PurposeDefine, reply: defined,
			bound: time.Minute + GatewayHold + DefineReplyTime - time.Second, spent: true},
		{name: "a rewrite whose bound is shorter than a hold and its reply, with no wait", purpose: PurposeRewrite, reply: rewritten,
			bound: GatewayHold, served: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			answer := gatewayReply{hold: GatewayHold, generation: replyTime(row.purpose), reply: row.reply}
			if !row.spent {
				answer = gatewayReply{reply: row.reply}
			}
			url, requests := heldGateway(t, fake, answer)
			var words extra
			if row.purpose == PurposeDefine {
				words.words = []string{"store"}
			}
			p, err := prepare(row.purpose, []RuleSet{RuleNoslop}, askRecord(), words)
			if err != nil {
				t.Fatal(err)
			}
			charge := modelpace.Charge(utf8.RuneCountInString(p.system)+utf8.RuneCountInString(p.input), DefaultOutputTokens)
			m := pacedOn(gatewayModel(url, fake), fake, charge)
			m.Timeout = row.bound
			if row.spent {
				if _, err := m.Pace.Reserve(t.Context(), 0, charge); err != nil {
					t.Fatalf("spend the minute's quota: %v", err)
				}
			}
			done := callFor(t, m, row.purpose)
			if row.served && row.spent {
				armed := fake.AwaitArmed(t, "the try's wait for the minute's quota", 1)
				fake.Set(armed[0])
			}
			got := testwait.Receive(t, "the call's end", done)
			if !row.served {
				if !errors.Is(got.err, modelpace.ErrPastDeadline) || len(got.calls) != 1 || got.calls[0].Attempts != 0 || got.calls[0].Queued != 0 || requests.Load() != 0 {
					t.Fatalf("the call = %+v, %v after %d requests, want no try, refused at once", got.calls, got.err, requests.Load())
				}
				return
			}
			wantQueued := time.Duration(0)
			if row.spent {
				wantQueued = time.Minute
			}
			if got.err != nil || len(got.calls) != 1 || got.calls[0].Attempts != 1 || got.calls[0].Queued != wantQueued || requests.Load() != 1 {
				t.Fatalf("the call = %+v, %v after %d requests, want one try answered after %s of queue", got.calls, got.err, requests.Load(), wantQueued)
			}
		})
	}
}
