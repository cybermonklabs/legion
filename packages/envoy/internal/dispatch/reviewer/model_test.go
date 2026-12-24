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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"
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
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	// The first try's reply is no JSON, so it gave no piece; the try that answered did.
	if got.FirstPiece.IsZero() {
		t.Error("the call holds no moment for the first piece of a reply")
	}
	got.Usage.CostUSD, got.Elapsed, got.FirstPiece = 0, 0, time.Time{}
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
	rewritten, err := Rewrite(t.Context(), chatModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	defined, err := Define(t.Context(), chatModel(stand.URL, "definer"), []RuleSet{RuleNoslop}, askRecord(), []string{"store"}, Answer{}, nil)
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
	rewritten, err := Rewrite(t.Context(), anthropicModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 2 || len(stand.Requests()) != 2 {
		t.Fatalf("calls = %+v over %d requests, want one call of two tries", rewritten.Calls, len(stand.Requests()))
	}
}

// A call whose first try streamed part of its reply and broke, and whose retry streamed too, keeps
// the first try's first piece: the run's first words are its first draft's (first_text_at), so
// the model's first piece is that try's too, and never later than those words.
func TestACallKeepsTheFirstPieceOfItsFirstTry(t *testing.T) {
	full := rewriteReply(t, keptRewrite())
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: full[:len(full)/2], CutBeforeStop: true}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: full}},
	)
	// The draft callback gets the zero Text as each try starts, on the call's own goroutine.
	var starts []time.Time
	rewritten, err := Rewrite(t.Context(), anthropicModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", func(text Text) {
		if reflect.ValueOf(text).IsZero() {
			starts = append(starts, time.Now())
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rewritten.Calls) != 1 || rewritten.Calls[0].Attempts != 2 || len(starts) != 2 {
		t.Fatalf("calls = %+v over %d tries started, want one call of two tries", rewritten.Calls, len(starts))
	}
	if piece := rewritten.Calls[0].FirstPiece; piece.IsZero() || !piece.Before(starts[1]) {
		t.Errorf("the call's first piece came at %v, the retry started at %v: want the first try's piece, before the retry", piece, starts[1])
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
			rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	// The test moves the fake through the pacer's wait alone: the call's own deadline is armed on
	// the fake too, and a move to it would end the call.
	done := rewriteAside(t, m)
	fake.AwaitArmedAt(t, "the try's wait for the pacer", fake.Now().Add(30*time.Second))
	fake.Advance(30 * time.Second)
	got := testwait.Receive(t, "the rewrite's end", done)
	rewritten, err := got.rewritten, got.err
	if err != nil || len(rewritten.Calls) != 1 {
		t.Fatalf("Rewrite = %+v, %v, want the one rewrite call", rewritten.Calls, err)
	}
	if got := rewritten.Calls[0]; got.Queued != 30*time.Second || got.Elapsed != held {
		t.Errorf("the call queued %s and took %s, want 30s of queue, a charge at a quota of two a minute, and the %s the model took", got.Queued, got.Elapsed, held)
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
		rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	if _, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil); err != nil {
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
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
			rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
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

// rewriteResult is what one Rewrite answered.
type rewriteResult struct {
	rewritten Rewritten
	err       error
}

// rewriteAside runs a Rewrite of askRecord with m on a goroutine of its own, and answers on the
// channel it returns.
func rewriteAside(t *testing.T, m Model) <-chan rewriteResult {
	done := make(chan rewriteResult, 1)
	go func() {
		rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", nil)
		done <- rewriteResult{rewritten, err}
	}()
	return done
}

// heldStandIn is a stand-in that holds every reply open until the test ends, so a call to it ends
// only on its own bound.
func heldStandIn(t *testing.T) *modeltest.Model {
	hold := make(chan struct{})
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite()), Hold: hold}})
	t.Cleanup(func() { close(hold) })
	return stand
}

// endedOnItsBound fails t unless err is a call that ended on its time bound: a *ModelError whose
// run ended because the call's context reached its deadline, as a call past its bound ends.
func endedOnItsBound(t *testing.T, err error) {
	t.Helper()
	var failure *ModelError
	if !errors.As(err, &failure) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Rewrite = %v, want a *ModelError of a call that ended on its deadline", err)
	}
}

// A call's time bound runs on the model's clock: under a fake clock, a call whose model holds its
// reply ends on its bound as soon as the test moves the clock past it, and does not wait for the
// wall clock to get there.
func TestACallsDeadlineFollowsTheInjectedClock(t *testing.T) {
	stand := heldStandIn(t)
	fake := clocktest.New(time.Now())
	m := chatModel(stand.URL, "rewriter")
	m.Clock, m.Timeout = fake, time.Hour
	done := rewriteAside(t, m)
	testwait.Until(t, "the try's request to reach the stand-in", func() (int, bool) {
		n := len(stand.Requests())
		return n, n == 1
	})
	fake.Advance(time.Hour)
	got := testwait.Receive(t, "the rewrite's end on its time bound", done)
	endedOnItsBound(t, got.err)
	if len(got.rewritten.Calls) != 1 || got.rewritten.Calls[0].Attempts != 1 {
		t.Errorf("calls = %+v, want one call of one try", got.rewritten.Calls)
	}
}

// A call the pacer cannot serve before the call's deadline is refused at once under a fake clock
// too, whose deadline contexts report no deadline: the pacer weighs the call's own deadline, and
// never sleeps on the fake for a wait that would pass it.
func TestAReservationPastTheCallsDeadlineIsRefusedUnderAFakeClock(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}})
	charge := rewriteCharge(t)
	fake := clocktest.New(time.Now())
	var slept atomic.Int32
	sleep := func(ctx context.Context, d time.Duration) error {
		slept.Add(1)
		return fake.Sleep(ctx, d)
	}
	m := chatModel(stand.URL, "rewriter")
	m.Clock, m.Timeout = fake, 30*time.Second
	m.Pace = modelpace.New(modelpace.Config{Quotas: map[string]int{"rewriter": charge}, Now: fake.Now, Sleep: sleep}).Join(modelpace.Share{
		Deployment: modelpace.Deployment{Kind: "azure", Host: "stand-in", Name: "rewriter"},
	})
	if _, err := m.Pace.Reserve(t.Context(), 0, charge); err != nil {
		t.Fatalf("spend the minute's quota: %v", err)
	}
	// The try needs the whole minute's quota again, a minute's refill, and the call has 30 s.
	got := testwait.Receive(t, "the rewrite's end", rewriteAside(t, m))
	if !errors.Is(got.err, modelpace.ErrPastDeadline) || len(got.rewritten.Calls) != 1 || got.rewritten.Calls[0].Attempts != 0 {
		t.Fatalf("Rewrite = %+v, %v, want one call of no try, refused by the pacer with ErrPastDeadline", got.rewritten.Calls, got.err)
	}
	if n := slept.Load(); n != 0 {
		t.Errorf("the pacer slept %d times on the fake clock, want none: it waited for a call it could not serve in time", n)
	}
	if requests := len(stand.Requests()); requests != 0 {
		t.Errorf("the stand-in got %d requests, want none", requests)
	}
}

// A try gives its model run the time the call has left on the model's clock: after a pacer wait of
// 10 s on a fake clock, the run's own bound, which it arms on that clock, ends with the call's
// deadline, the call's Timeout less those 10 s after the run starts. The fake folds a deadline no
// later than its parent's into the parent's timer, so the test reads the bound where the run asks
// the clock for it.
func TestATriesTimeLeftIsTheCallsDeadlineUnderAFakeClock(t *testing.T) {
	const timeout, wait = 2 * time.Minute, 10 * time.Second
	stand := heldStandIn(t)
	charge := rewriteCharge(t)
	fake := clocktest.New(time.Now())
	m := chatModel(stand.URL, "rewriter")
	m.Timeout = timeout
	// A quota of six tries a minute, all spent: the try's charge refills in 10 s.
	m = pacedOn(m, fake, 6*charge)
	bounds := &boundClock{Fake: fake}
	m.Clock = bounds
	if _, err := m.Pace.Reserve(t.Context(), 0, 6*charge); err != nil {
		t.Fatalf("spend the minute's quota: %v", err)
	}
	deadline := fake.Now().Add(timeout)
	done := rewriteAside(t, m)
	fake.AwaitArmedAt(t, "the try's wait for the pacer", fake.Now().Add(wait))
	fake.Advance(wait)
	testwait.Until(t, "the try's request to reach the stand-in", func() (int, bool) {
		n := len(stand.Requests())
		return n, n == 1
	})
	// The run arms its own bound before it sends the try's request.
	if got := bounds.ends(); len(got) != 1 || !got[0].Equal(deadline) {
		t.Errorf("the run's own bounds on the model's clock end at %v, want one that ends at the call's deadline %s, the %s the call had left after the pacer's wait",
			got, deadline, timeout-wait)
	}
	fake.Advance(timeout)
	endedOnItsBound(t, testwait.Receive(t, "the rewrite's end on its time bound", done).err)
}

// boundClock is a fake clock that records where each bound armed through WithTimeout ends.
type boundClock struct {
	*clocktest.Fake
	mu  sync.Mutex
	end []time.Time
}

func (c *boundClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	c.end = append(c.end, c.Fake.Now().Add(d))
	c.mu.Unlock()
	return c.Fake.WithTimeout(ctx, d)
}

func (c *boundClock) ends() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.end)
}

// Each try first hands the draft callback the zero value, so words a try streamed before it failed
// never stay: a first try whose stream breaks after part of its rewrite, and a second that writes
// the whole, hand on the zero rewrite, the first try's part, the zero rewrite again, and then only
// the second try's drafts, the last of them the rewrite itself.
func TestADraftStartsAgainWithEachTry(t *testing.T) {
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Once: true, Reply: modeltest.Reply{Text: `{"body":"MARK-FIRST-TRY`, CutBeforeStop: true}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}},
	)
	var drafts []Text
	rewritten, err := Rewrite(t.Context(), anthropicModel(stand.URL, "rewriter"), []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", func(draft Text) {
		drafts = append(drafts, draft)
	})
	if err != nil || rewritten.Calls[0].Attempts != 2 {
		t.Fatalf("Rewrite = %+v, %v, want the second try's rewrite", rewritten.Calls, err)
	}
	var starts []int
	for i, draft := range drafts {
		if reflect.DeepEqual(draft, Text{}) {
			starts = append(starts, i)
		}
	}
	if len(starts) != 2 || starts[0] != 0 {
		t.Fatalf("the drafts %+v start again at %v, want the zero rewrite first in each of the two tries", drafts, starts)
	}
	first, second := drafts[1:starts[1]], drafts[starts[1]+1:]
	holdsFirst := func(draft Text) bool { return strings.Contains(draft.Body, "MARK-FIRST-TRY") }
	if !slices.ContainsFunc(first, holdsFirst) {
		t.Errorf("the first try's drafts %+v hold none of its words", first)
	}
	if slices.ContainsFunc(second, holdsFirst) || len(second) == 0 || !reflect.DeepEqual(second[len(second)-1], rewritten.Text) {
		t.Errorf("the second try's drafts %+v, want none of the first try's words and the rewrite %+v last", second, rewritten.Text)
	}
}

// A draft is read as the final reply is: a reply that writes the message's escape of a tag, as a
// model copies the text's words, reads back the text's own words, in the last draft as in the
// answer, for a rewrite and for a definition.
func TestADraftIsReadAsTheFinalReplyIs(t *testing.T) {
	const words = "The page writes </text> for </words>."
	reply := keptRewrite()
	reply.Body = embedded(reply.Body + "\n" + words)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: rewriteReply(t, reply)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: asJSON(t, map[string]any{
			"definitions": []map[string]any{{"words": "store", "meaning": embedded(words), "links": []string{}}},
		})}},
	)
	m := anthropicModel(stand.URL, "reviewer")
	var texts []Text
	rewritten, err := Rewrite(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), Answer{}, "", func(draft Text) { texts = append(texts, draft) })
	if err != nil || !strings.Contains(rewritten.Text.Body, words) {
		t.Fatalf("Rewrite = %+v, %v, want the text's own words back", rewritten.Text, err)
	}
	if len(texts) == 0 || !reflect.DeepEqual(texts[len(texts)-1], rewritten.Text) {
		t.Errorf("the last draft of the rewrite is %+v, want the rewrite %+v", texts[max(len(texts)-1, 0):], rewritten.Text)
	}
	var definitions [][]Definition
	defined, err := Define(t.Context(), m, []RuleSet{RuleNoslop}, askRecord(), []string{"store"}, Answer{}, func(draft []Definition) {
		definitions = append(definitions, draft)
	})
	if err != nil || len(defined.Definitions) != 1 || defined.Definitions[0].Meaning != words {
		t.Fatalf("Define = %+v, %v, want the text's own words back", defined.Definitions, err)
	}
	if len(definitions) == 0 || !reflect.DeepEqual(definitions[len(definitions)-1], defined.Definitions) {
		t.Errorf("the last draft of the definition is %+v, want the definitions %+v", definitions[max(len(definitions)-1, 0):], defined.Definitions)
	}
}
