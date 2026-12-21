package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEachStandInTheRunStartedHasAGatedLine: each key of stand-ins.json has a gated line of its own,
// which passes on the answers of a stand-in alive at the window's start and end with no refusal, no
// abandoned call and no failed publish, and is unmeasured, saying why, where the step read nothing
// it served, it was not alive, it refused, a caller left before its answer or a publish failed;
// where its sample is of a day other than the mix's, the UTC date where the mix's day runs 04:00Z to
// 04:00Z among them. A stand-in that served nothing is unmeasured, even in a low-rate window:
// no answered call measured its replacement service. An unmeasured stand-in's line is named by
// the judge's exit, and a step with no stand-ins.json has no such line.
func TestEachStandInTheRunStartedHasAGatedLine(t *testing.T) {
	day := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	mixDay := &reportWindow{From: day, To: day.Add(24 * time.Hour)}
	sampleOf := func(answers int, served *standInServed) *standIn {
		return &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: day.Format(time.RFC3339), To: day.Add(24 * time.Hour).Format(time.RFC3339),
			Source: "the access log", Answers: answers, P50Seconds: 0.5, P95Seconds: 1, Served: served}
	}
	alive := func(answered int64) *standInServed { return &standInServed{Alive: true, Answered: answered} }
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
		{"a refusal", sampleOf(1440, &standInServed{Alive: true, Answered: 9, Refused: 1}), measureUnmeasured, "1 requests it refused"},
		{"an abandoned call", sampleOf(1440, &standInServed{Alive: true, Answered: 9, Abandoned: 2}), measureUnmeasured, "2 calls whose caller left"},
		{"a failed publish", sampleOf(1440, &standInServed{Alive: true, Answered: 9, FailedPublishes: 3}), measureUnmeasured, "3 messages it failed to publish"},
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

	noDay := judgeInput{StandIns: &stepStandIns{"chat": sampleOf(1440, alive(10))}}
	if m := measureByID(t, runJudgeMeasures(noDay), "standin.chat.served"); m.State != measureUnmeasured || !strings.Contains(m.Reason, "names no day") {
		t.Errorf("a sample beside a mix of no day is %s (%q), want unmeasured naming the mix's missing day", m.State, m.Reason)
	}
	for _, m := range runJudgeMeasures(judgeInput{}) {
		if strings.HasPrefix(m.ID, "standin.") {
			t.Errorf("a step with no %s has the line %s", standInsFileName, m.ID)
		}
	}
}

// TestTheStandInsSectionSaysASampleOfStubChatPredatesMainsModelChange: a sample of either of
// stub-chat's keys from a day before main's change that made Define and the command bar answer
// sooner is named beside that change; a sample of a later day, and another stand-in's of an earlier
// one, are not.
func TestTheStandInsSectionSaysASampleOfStubChatPredatesMainsModelChange(t *testing.T) {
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
