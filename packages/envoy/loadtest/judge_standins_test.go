package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEachStandInTheRunStartedHasAGatedLine: each key of stand-ins.json has a gated line of its own,
// which passes on the answers of a stand-in alive at the window's start and end with no refusal, no
// abandoned call and at least 95% of its publishes taken, and is unmeasured, saying why, where the
// step read nothing it served, it was not alive, it refused, a caller left before its answer or
// more of its publishes failed; a caller that left the front of the real listener waited for that
// listener, so the line counts it;
// where its sample is of a day other than the mix's, the UTC date where the mix's day runs 04:00Z to
// 04:00Z among them. A stand-in that served nothing is unmeasured, even in a low-rate window:
// no answered call measured its replacement service. An unmeasured stand-in's line is named by
// the judge's exit, and a step with no stand-ins.json has no such line. Where the file store or
// the secrets broker is the stand-in, each time line of a route that calls it, and of its family
// and kind, says its time includes that stand-in's answer, with the answer's source and time; a
// route that calls neither, a line of no time and a run with no such stand-in say nothing of it.
func TestEachStandInTheRunStartedHasAGatedLine(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	mixDay := &reportWindow{From: day, To: day.Add(24 * time.Hour)}
	sampleOf := func(answers int, served *standInServed) *standIn {
		return &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: day.Format(time.RFC3339), To: day.Add(24 * time.Hour).Format(time.RFC3339),
			Source: "the access log", Answers: answers, P50Seconds: 0.5, P95Seconds: 1, Served: served}
	}
	alive := func(answered int64) *standInServed { return &standInServed{Alive: true, Answered: answered} }
	fronting := func(served *standInServed) *standIn {
		return &standIn{AnswerTime: standInListener, Sessions: &rosterSessions{}, Served: served}
	}
	utcDate := sampleOf(1440, alive(310))
	utcDate.From, utcDate.To = "", ""
	dayBefore := sampleOf(1440, alive(310))
	dayBefore.Day, dayBefore.From, dayBefore.To = "2026-11-29", day.Add(-24*time.Hour).Format(time.RFC3339), day.Format(time.RFC3339)
	for _, c := range []struct {
		name   string
		in     *standIn
		want   measureState
		reason string
	}{
		{"answers with nothing lost", sampleOf(1440, alive(310)), measurePass, "310 answers"},
		{"nothing read of what it served", sampleOf(1440, nil), measureUnmeasured, "read nothing it served"},
		{"not alive at an end of the window", sampleOf(1440, &standInServed{Answered: 5}), measureUnmeasured, "did not answer"},
		{"no count as the window opened", sampleOf(1440, &standInServed{FromBeforeWarmup: &standInServed{Alive: true, Answered: 310, Abandoned: 2}}), measureUnmeasured,
			"its count as the window opened is missing; from before the warm-up to the replay's end, the warm-up's calls among them, it holds 310 answers, 0 requests it refused, 2 calls"},
		{"a refusal", sampleOf(1440, &standInServed{Alive: true, Answered: 9, Refused: 1}), measureUnmeasured, "1 requests it refused"},
		{"an abandoned call", sampleOf(1440, &standInServed{Alive: true, Answered: 9, Abandoned: 2}), measureUnmeasured, "2 calls whose caller left"},
		{"a caller that left while the real listener worked", fronting(&standInServed{Alive: true, Answered: 9, Abandoned: 2}), measurePass, "9 answers, no refusal; 2 callers left"},
		{"a refusal in front of the real listener", fronting(&standInServed{Alive: true, Answered: 9, Refused: 1, Abandoned: 2}), measureUnmeasured, "1 requests it refused, beside"},
		{"a front that only lost its callers", fronting(&standInServed{Alive: true, Abandoned: 2}), measureUnmeasured, "served nothing"},
		{"a failed publish", sampleOf(1440, &standInServed{Alive: true, Answered: 9, FailedPublishes: 3}), measureUnmeasured, "3 messages it failed to publish"},
		{"under 95% of its publishes taken", sampleOf(1440, &standInServed{Alive: true, Answered: 9, FailedPublishes: 6, Published: 94}), measureUnmeasured, "6 messages it failed to publish"},
		{"95% of its publishes taken", sampleOf(1440, &standInServed{Alive: true, Answered: 9, FailedPublishes: 5, Published: 95}), measurePass, "95 of the 100 messages"},
		{"nothing served in a busy day", sampleOf(1440, alive(0)), measureUnmeasured, "served nothing"},
		{"nothing served in a quiet day", sampleOf(72, alive(0)), measureUnmeasured, "served nothing"},
		{"nothing served at the fallback", &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "no record", Served: alive(0)}, measureUnmeasured, "served nothing"},
		{"an unread record", nil, measureUnmeasured, "no readable record"},
		{"a sample of the mix's UTC date", utcDate, measureUnmeasured, "not of the mix's day"},
		{"a sample of the day before", dayBefore, measureUnmeasured, "not of the mix's day"},
	} {
		in := judgeInput{StandIns: &stepStandIns{"embed_documents": c.in}, MixDay: mixDay,
			Measured: reportWindow{From: winStart, To: winStart.Add(30 * time.Minute)}, Load: &loadFacts{RateMultiple: 1}}
		ms := runJudgeMeasures(in)
		id := "standin.embed_documents.served"
		m := measureByID(t, ms, id)
		if !m.Gated || m.State != c.want || !strings.Contains(m.Reason, c.reason) {
			t.Errorf("%s: %s is %s (gated %t, %q), want a gated %s naming %q", c.name, id, m.State, m.Gated, m.Reason, c.want, c.reason)
		}
		if _, named := reportExit(ms); slices.Contains(named, id) != (c.want == measureUnmeasured) {
			t.Errorf("%s: the judge's exit names %v, want %s named only where it is unmeasured", c.name, named, id)
		}
	}

	for _, key := range []string{stubChatKey, stubGatewayKey} {
		id := "standin." + key + ".served"
		for name, c := range map[string]struct {
			served *standInServed
			gated  bool
		}{"no call": {alive(0), false}, "a refused call": {&standInServed{Alive: true, Refused: 1}, true}, "not alive": {&standInServed{}, true}} {
			ms := runJudgeMeasures(judgeInput{StandIns: &stepStandIns{key: sampleOf(1440, c.served)}, MixDay: mixDay})
			if m := measureByID(t, ms, id); m.State != measureUnmeasured || m.Gated != c.gated || m.Reason == "" {
				t.Errorf("%s with %s is %+v, want it unmeasured with a reason, gated %t: a day may hold no question for it", id, name, m, c.gated)
			}
		}
	}

	noDay := judgeInput{StandIns: &stepStandIns{"chat": sampleOf(1440, alive(10))}}
	if m := measureByID(t, runJudgeMeasures(noDay), "standin.chat.served"); m.State != measureUnmeasured || !strings.Contains(m.Reason, "names no day") {
		t.Errorf("a sample beside a mix of no day is %s (%q), want unmeasured naming the mix's missing day", m.State, m.Reason)
	}
	for _, m := range runJudgeMeasures(judgeInput{}) {
		if strings.HasPrefix(m.ID, "standin.") {
			t.Errorf("a step with no %s has the line %s", standInsFileName, m.ID)
		}
	}

	delta := map[string]float64{}
	httpObs(delta, "POST", "/api/v1/issues/{key}/artifacts", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	httpObs(delta, "GET", "/api/v1/credentials/capabilities", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	answerWindow := func(standIns stepStandIns) judgeInput {
		return judgeInput{Window: windowSeries{Delta: delta}, Families: []routeClass{{familyDocuments, kindWrite}, {familyOther, kindRead}, {familyIssueRead, kindRead}},
			RouteDaily: map[string]int64{"POST /api/v1/issues/{key}/artifacts": 5000, "GET /api/v1/credentials/capabilities": 5000, "GET /api/v1/issues/{key}": 5000},
			StandIns:   &standIns}
	}
	const read = "route.GET /api/v1/issues/{key}"
	answering := []struct{ key, note, route, family string }{
		{stubFileStoreKey, "file-store stand-in", "route.POST /api/v1/issues/{key}/artifacts", "family.documents.write"},
		{stubBrokerKey, "secrets-broker stand-in", "route.GET /api/v1/credentials/capabilities", "family.other.read"},
	}
	for _, s := range answering {
		for _, c := range []struct {
			name  string
			in    *standIn
			facts []string
		}{
			{"a fallback", &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "no sample of the named day", Served: alive(10)},
				[]string{s.note, "fallback", "1s", "no sample of the named day"}},
			{"a sample", sampleOf(1440, alive(10)), []string{s.note, "1440", "2026-11-30", "the access log", "p95 1s"}},
			{"an unread record", nil, []string{s.note, standInsFileName}},
		} {
			ms := runJudgeMeasures(answerWindow(stepStandIns{s.key: c.in}))
			for _, id := range []string{s.route + ".p50", s.route + ".p95", s.route + ".p99", s.family + ".p50", s.family + ".p95", s.family + ".p99"} {
				m := measureByID(t, ms, id)
				for _, fact := range c.facts {
					if !strings.Contains(m.Reason, fact) {
						t.Errorf("%s of the %s: %s says %q, which does not name %q", c.name, s.note, id, m.Reason, fact)
					}
				}
			}
			for _, id := range []string{read + ".p95", read + ".p99", "family.issue-read.read.p95", s.route + ".count", s.route + ".5xx_rate", s.family + ".5xx_rate"} {
				if m := measureByID(t, ms, id); strings.Contains(m.Reason, s.note) {
					t.Errorf("%s of the %s: %s says %q, want nothing of it", c.name, s.note, id, m.Reason)
				}
			}
			for _, other := range answering {
				if other.key == s.key {
					continue
				}
				for _, m := range ms {
					if strings.Contains(m.Reason, other.note) {
						t.Errorf("%s of the %s alone: %s says %q", c.name, s.note, m.ID, m.Reason)
					}
				}
			}
		}
	}
	for _, m := range runJudgeMeasures(answerWindow(stepStandIns{"chat": sampleOf(1440, alive(10))})) {
		for _, s := range answering {
			if strings.Contains(m.Reason, s.note) {
				t.Errorf("a run with no %s has %s saying %q", s.note, m.ID, m.Reason)
			}
		}
	}
}

// TestTheStandInsSectionSaysASampleOfStubChatPredatesMainsModelChange: a sample of either of
// stub-chat's keys from a day before main's change that made Define and the command bar answer
// sooner is named beside that change; a sample of a later day, and another stand-in's of an earlier
// one, are not.
func TestTheStandInsSectionSaysASampleOfStubChatPredatesMainsModelChange(t *testing.T) {
	t.Parallel()
	sampleOf := func(day string) *standIn {
		return &standIn{AnswerTime: standInSample, Day: day, Source: "the access log", Answers: 10, P50Seconds: 1, P95Seconds: 2}
	}
	var b strings.Builder
	renderStandInsMarkdown(&b, &stepStandIns{"chat": sampleOf("2026-11-30"), "model_gateway": sampleOf("2026-12-21"), "embed": sampleOf("2026-11-30")}, nil)
	got := b.String()
	if !strings.Contains(got, stubChatModelChange) || !strings.Contains(got, "chat (2026-11-30)") || strings.Contains(got, "model_gateway (") || strings.Contains(got, "embed (") {
		t.Errorf("the section names stub-chat's earlier sample beside %s alone, want chat's of 2026-11-30 and no other:\n%s", stubChatModelChange, got)
	}
	b.Reset()
	renderStandInsMarkdown(&b, &stepStandIns{"chat": sampleOf("2026-12-21")}, nil)
	if strings.Contains(b.String(), stubChatModelChange) {
		t.Errorf("a sample of stub-chat after %s is named beside it:\n%s", stubChatModelChange, b.String())
	}
}

// TestAFallbackAsLongAsTheLimitFailsNoRun: where a stand-in answers at a stated fallback that is at a
// line's limit or over it, and answered more of the line's requests than the limit lets pass, the
// line's failure is reported and not gated, saying so. It stays gated where the fallback is under
// the limit, where a sample times the answers, where the stand-in answered too few of the line's
// requests to make it fail or may have answered another line's, and where the line passes.
func TestAFallbackAsLongAsTheLimitFailsNoRun(t *testing.T) {
	t.Parallel()
	const upload, uploads = "POST /api/v1/issues/{key}/artifacts", 100
	fallback := func(latency string, answered int64) *standIn {
		return &standIn{AnswerTime: standInFallback, Latency: latency, Why: "no sample", Served: &standInServed{Alive: true, Answered: answered}}
	}
	sample := &standIn{AnswerTime: standInSample, Day: "2026-11-30", Source: "the access log", Answers: 1440, P50Seconds: 0.5, P95Seconds: 1, Served: &standInServed{Alive: true, Answered: uploads}}
	for _, c := range []struct {
		name   string
		in     *standIn
		took   float64
		others int
		state  measureState
		gated  bool
	}{
		{"a fallback over the limit", fallback("1s", uploads), 1.1, 0, measureFail, false},
		{"a fallback under the limit", fallback("100ms", uploads), 1.1, 0, measureFail, true},
		{"a sample", sample, 1.1, 0, measureFail, true},
		{"too few of the line's requests answered", fallback("1s", 4), 1.1, 0, measureFail, true},
		{"answers another line's requests may have had", fallback("1s", uploads), 1.1, uploads, measureFail, true},
		{"a line that passes", fallback("1s", uploads), 0.1, 0, measurePass, true},
	} {
		delta := map[string]float64{}
		httpObs(delta, "POST", "/api/v1/issues/{key}/artifacts", "2xx", slices.Repeat([]float64{c.took}, uploads)...)
		httpObs(delta, "GET", "/api/v1/artifacts/{id}/versions/{number}", "2xx", slices.Repeat([]float64{0.1}, c.others)...)
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, Families: []routeClass{{familyDocuments, kindWrite}},
			RouteDaily: map[string]int64{upload: 5000}, StandIns: &stepStandIns{stubFileStoreKey: c.in}})
		for _, id := range []string{"route." + upload + ".p95", "family.documents.write.p95"} {
			if m := measureByID(t, ms, id); m.State != c.state || m.Gated != c.gated || strings.Contains(m.Reason, standInFallbackFails) == c.gated {
				t.Errorf("%s: %s is %+v, want %s, gated %t", c.name, id, m, c.state, c.gated)
			}
		}
	}
}
