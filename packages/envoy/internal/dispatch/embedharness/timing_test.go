package embedharness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// The variables that configure a run of TestQueryEmbeddingTimes, which
// packages/envoy/scripts/embed-timing.sh sets from its arguments. No server process reads any
// of them.
const (
	// timingEnv turns TestQueryEmbeddingTimes on.
	timingEnv = "DISPATCH_EMBED_TIMING"
	// timingSetEnv is the set dump the queries are read from (embed-harness.sh dump-set).
	timingSetEnv = "DISPATCH_EMBED_TIMING_SET"
	// timingCandidatesEnv is the candidates, one a line, as ParseCandidates reads them.
	timingCandidatesEnv = "DISPATCH_EMBED_TIMING_CANDIDATES"
	// timingSpanEnv is how long the calls are spread over, as time.ParseDuration reads it.
	timingSpanEnv = "DISPATCH_EMBED_TIMING_SPAN"
)

const (
	// timingRounds is how many times each query of the set is embedded with each model (RC6 of
	// dispatch://INFRA-5538).
	timingRounds = 3
	// timingSpan is the least time RC6 spreads the calls over, one hour, so that more than one
	// minute's load is in the timing; it is the span when timingSpanEnv is unset.
	timingSpan = time.Hour
	// queryBound is the bound a search gives its query embedding, api's searchEmbedTimeout:
	// past it, the search answers by keywords alone.
	queryBound = 3 * time.Second
	// controlBound is the bound of cc-query-time's negative control. No call to a model service
	// over a network answers within 1 ms, so every call of the control's model is past it, and a
	// timer that counts fewer does not count misses.
	controlBound = time.Millisecond
	// timingCallBound bounds one timed call: the Azure client's own bound on a request (60 s), so
	// that a call slower than queryBound is timed to its end and not cut at the bound.
	timingCallBound = time.Minute
)

// timedCall is one timed query embedding: how long it took, and whether it failed. A failed call
// is a search that answers by keywords alone, as a call past queryBound is.
type timedCall struct {
	took   time.Duration
	failed bool
}

// modelTiming is the timed calls of one model, and how its failed calls failed.
type modelTiming struct {
	calls                      []timedCall
	throttled, outages, others int
	firstError                 error
}

// record adds one call: its time, and its error, nil for a call that answered one vector.
func (m *modelTiming) record(took time.Duration, err error) {
	m.calls = append(m.calls, timedCall{took: took, failed: err != nil})
	switch {
	case err == nil:
		return
	case embed.IsThrottled(err):
		m.throttled++
	case embed.IsOutage(err):
		m.outages++
	default:
		m.others++
	}
	if m.firstError == nil {
		m.firstError = err
	}
}

// ranked is the calls in the order the percentiles read them: the answered calls by their time,
// then every failed call, which ranks above any answered call.
func (m modelTiming) ranked() []timedCall {
	ranked := slices.Clone(m.calls)
	slices.SortStableFunc(ranked, func(a, b timedCall) int {
		switch {
		case a.failed != b.failed:
			if a.failed {
				return 1
			}
			return -1
		case a.took < b.took:
			return -1
		case a.took > b.took:
			return 1
		}
		return 0
	})
	return ranked
}

// percentile is the call at the nearest rank of p percent of ranked (ranked's order): the call at
// rank ceil(p/100 × n), counted from 1.
func percentile(ranked []timedCall, p int) timedCall {
	rank := max((p*len(ranked)+99)/100, 1)
	return ranked[rank-1]
}

// pastBound is how many of the calls failed or took longer than bound.
func (m modelTiming) pastBound(bound time.Duration) int {
	past := 0
	for _, call := range m.calls {
		if call.failed || call.took > bound {
			past++
		}
	}
	return past
}

// shownTime is a percentile's call as the report gives it: its time, or that it failed.
func shownTime(call timedCall) string {
	if call.failed {
		return "a failed call"
	}
	return call.took.Round(time.Millisecond).String()
}

// TestQueryEmbeddingTimes times each candidate's query embedding beside Cohere Embed v4's, as
// RC6 of dispatch://INFRA-5538 and its check cc-query-time say: each query of the set embedded as
// a query three times with each candidate, the models in turn, the calls spread evenly over at
// least an hour (timingSpanEnv). It runs in a builds Job as the evaluation identity, which
// packages/envoy/scripts/embed-timing.sh starts it in, and only with DISPATCH_EMBED_TIMING=1, so
// CI never runs it.
//
// The candidates are read as embed-harness.sh's are (ParseCandidates) and their clients built
// through ClientKinds, the harness's one place for a candidate's client. The candidate marked
// current is Cohere Embed v4 on its evaluation deployment, production's model. Each client makes
// one untimed call first, so that a sign-in and a connection's first handshake, which a serving
// process has made long before, are in no timed call.
//
// It gives each model's call count, its 50th and 95th percentile and its share of calls past
// queryBound (3 s), a failed call counted as past it and ranked above every call that answered,
// as a search falls back on either. The negative control is the current candidate's calls counted
// against controlBound (1 ms): it fails unless every one of them is past it. No query text is
// logged.
func TestQueryEmbeddingTimes(t *testing.T) {
	// Not parallel: a measurement through model services, whose calls are spaced on the clock.
	if os.Getenv(timingEnv) != "1" {
		t.Skip(timingEnv + "=1 times each candidate's query embedding (scripts/embed-timing.sh); CI leaves it unset")
	}
	set, err := ReadSet(os.Getenv(timingSetEnv))
	if err != nil {
		t.Fatalf("%s: %v", timingSetEnv, err)
	}
	texts := queryTexts(set.Queries)
	if len(texts) == 0 {
		t.Fatalf("%s holds no query", timingSetEnv)
	}
	candidates, err := ParseCandidates(os.Getenv(timingCandidatesEnv))
	if err != nil {
		t.Fatalf("%s: %v", timingCandidatesEnv, err)
	}
	// The current candidate first, so the control's model leads each turn.
	slices.SortStableFunc(candidates, func(a, b Candidate) int {
		switch {
		case a.Current == b.Current:
			return 0
		case a.Current:
			return -1
		}
		return 1
	})
	span := timingSpan
	if value := os.Getenv(timingSpanEnv); value != "" {
		if span, err = time.ParseDuration(value); err != nil || span <= 0 {
			t.Fatalf("%s=%q: expected a duration above zero", timingSpanEnv, value)
		}
	}
	if span < timingSpan {
		t.Logf("the calls are spread over %s, less than the hour RC6 times over: this run is no measurement of cc-query-time", span)
	}
	signIn := signInFromEnv(t)
	ctx := context.Background()
	clients := make([]Client, len(candidates))
	for index, candidate := range candidates {
		if clients[index], err = NewClient(candidate, signIn); err != nil {
			t.Fatal(err)
		}
		first, cancel := context.WithTimeout(ctx, timingCallBound)
		_, err := clients[index].Embed(first, []string{texts[0]}, embed.InputQuery)
		cancel()
		if err != nil {
			t.Fatalf("candidate %s: the untimed first call: %v", candidate.Name, err)
		}
	}

	total := timingRounds * len(texts) * len(clients)
	interval := span / time.Duration(max(total-1, 1))
	timings := make([]modelTiming, len(clients))
	started := time.Now()
	call := 0
	for round := range timingRounds {
		for _, text := range texts {
			for model, client := range clients {
				// Each call starts at its place on the span, or at once where the calls before it
				// ran late: the last starts no sooner than the span's end.
				if wait := time.Until(started.Add(time.Duration(call) * interval)); wait > 0 {
					time.Sleep(wait)
				}
				timed, cancel := context.WithTimeout(ctx, timingCallBound)
				begun := time.Now()
				vectors, err := client.Embed(timed, []string{text}, embed.InputQuery)
				took := time.Since(begun)
				cancel()
				if err == nil && len(vectors) != 1 {
					err = fmt.Errorf("the client answered %d vectors for one query", len(vectors))
				}
				timings[model].record(took, err)
				call++
			}
		}
		t.Logf("round %d of %d: %d calls in %s", round+1, timingRounds, call, time.Since(started).Round(time.Second))
	}
	ended := time.Now()
	t.Logf("timed %d calls of %d models, each of the set's %d queries %d times (set version %d), from %s to %s UTC (%s; one call every %s)",
		call, len(clients), len(texts), timingRounds, set.Version, started.UTC().Format(time.RFC3339), ended.UTC().Format(time.RFC3339),
		ended.Sub(started).Round(time.Second), interval.Round(time.Millisecond))

	for model, candidate := range candidates {
		timing := timings[model]
		ranked := timing.ranked()
		failed := timing.throttled + timing.outages + timing.others
		past := timing.pastBound(queryBound)
		role := ""
		if candidate.Current {
			role = " (current: Cohere Embed v4, the control's model)"
		}
		t.Logf("%s%s, %s: %d calls, %d answered, %d failed (%d throttled, %d outages, %d other); 50th percentile %s, 95th percentile %s; past %s: %d of %d (%.2f%%)",
			candidate.Name, role, clients[model].Identity(), len(timing.calls), len(timing.calls)-failed, failed,
			timing.throttled, timing.outages, timing.others, shownTime(percentile(ranked, 50)), shownTime(percentile(ranked, 95)),
			queryBound, past, len(timing.calls), 100*float64(past)/float64(len(timing.calls)))
		if timing.firstError != nil {
			t.Logf("%s: its first failed call: %v", candidate.Name, timing.firstError)
		}
		if candidate.Current {
			control := timing.pastBound(controlBound)
			t.Logf("the negative control: %s's %d calls against %s: %d past it (%.2f%%)",
				candidate.Name, len(timing.calls), controlBound, control, 100*float64(control)/float64(len(timing.calls)))
			if control != len(timing.calls) {
				t.Errorf("the negative control counts %d of %s's %d calls past %s, want every one: the timer does not count misses",
					control, candidate.Name, len(timing.calls), controlBound)
			}
		}
	}
}

// TestTheTimingRanksAFailedCallAboveEveryAnsweredCall holds the reading TestQueryEmbeddingTimes
// gives: the nearest-rank percentiles, a failed call ranked above every call that answered and
// counted past any bound, as a search falls back on it, and the control's 1 ms bound, which a
// call of a model service never answers within.
func TestTheTimingRanksAFailedCallAboveEveryAnsweredCall(t *testing.T) {
	t.Parallel()
	var timing modelTiming
	for _, took := range []time.Duration{900, 100, 500, 4000, 300, 200, 700, 600, 800, 400} {
		timing.record(took*time.Millisecond, nil)
	}
	ranked := timing.ranked()
	if p50, p95 := percentile(ranked, 50), percentile(ranked, 95); p50.took != 500*time.Millisecond || p95.took != 4*time.Second {
		t.Errorf("the 50th and 95th percentiles of ten calls are %s and %s, want the 5th and the 10th, 500ms and 4s", p50.took, p95.took)
	}
	if past := timing.pastBound(queryBound); past != 1 {
		t.Errorf("%d calls are past %s, want the one of 4 s", past, queryBound)
	}
	timing.record(time.Millisecond/2, errors.New("refused"))
	ranked = timing.ranked()
	if last := ranked[len(ranked)-1]; !last.failed || shownTime(percentile(ranked, 100)) != "a failed call" {
		t.Errorf("a failed call of 0.5 ms ranks as %+v, want above every answered call", last)
	}
	if past := timing.pastBound(queryBound); past != 2 {
		t.Errorf("%d calls are past %s with a failed one, want 2", past, queryBound)
	}
	if past := timing.pastBound(controlBound); past != len(timing.calls) {
		t.Errorf("%d of %d calls are past the control's %s, want every one", past, len(timing.calls), controlBound)
	}
	if timing.others != 1 || timing.firstError == nil {
		t.Errorf("the failed call is counted as %+v", timing)
	}
}
