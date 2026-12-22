package main

import (
	"testing"
	"time"
)

// Each pass real Dispatch ran with due needs is matched to the first GitHub request its repair
// client sent after the pass started and before the next pass started: the elapsed time from the
// pass's start to that send is the reading. A pass with due needs and no such send makes the
// reading FAIL, and no pass with due needs makes it UNKNOWN, never a pass. Requests of another
// client, and the repair client's requests before the pass started, are not its send. Mutants: the
// first request of any client taken (the other client's earlier request; fails); a pass with no send
// counted as a pass (fails).
func TestEachDispatchPassWithDueNeedsHasATimedFirstGitHubSend(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	passes := []d7DispatchPass{
		{Started: at, Due: 3},
		{Started: at.Add(5 * time.Minute), Due: 0},
		{Started: at.Add(10 * time.Minute), Due: 2},
	}
	requests := []RequestLine{
		{At: at.Add(-time.Second), UserAgent: d7RepairUserAgent, Kind: ReadCheckRun},
		{At: at.Add(200 * time.Millisecond), UserAgent: "envoy-dispatch-ci-reconcile", Kind: ReadCheckRun},
		{At: at.Add(900 * time.Millisecond), UserAgent: d7RepairUserAgent, Kind: "token"},
		{At: at.Add(1200 * time.Millisecond), UserAgent: d7RepairUserAgent, Kind: ReadSuite},
		{At: at.Add(10*time.Minute + 1500*time.Millisecond), UserAgent: d7RepairUserAgent, Kind: ReadCheckRun},
	}
	sends := d7FirstSends(passes, requests)
	if len(sends) != 2 {
		t.Fatalf("the sends are %+v, want one for each of the two passes with due needs", sends)
	}
	if got := sends[0].FirstSendMs; got != 900 {
		t.Errorf("the first pass's first send came %v ms after its start, want 900 (the repair client's token mint)", got)
	}
	if got := sends[0].FirstReadMs; got != 1200 {
		t.Errorf("the first pass's first object read came %v ms after its start, want 1200", got)
	}
	if got := sends[1].FirstSendMs; got != 1500 {
		t.Errorf("the third pass's first send came %v ms after its start, want 1500", got)
	}
	v := d7SendVerdict(sends)
	if v.Verdict != "PASS" {
		t.Errorf("the verdict over passes that each sent is %+v, want PASS", v)
	}

	unsent := d7FirstSends(passes[:1], requests[:2])
	if len(unsent) != 1 || unsent[0].Sent {
		t.Fatalf("the sends of a pass whose client sent nothing are %+v, want one, not sent", unsent)
	}
	if v := d7SendVerdict(unsent); v.Verdict != "FAIL" {
		t.Errorf("the verdict over a pass with due needs and no send is %+v, want FAIL", v)
	}
	if v := d7SendVerdict(d7FirstSends(passes[1:2], requests)); v.Verdict != "UNKNOWN" {
		t.Errorf("the verdict with no pass holding due needs is %+v, want UNKNOWN", v)
	}
}

func TestFrontierBenchmarkDistinguishesFalseFromMissingFlags(t *testing.T) {
	at := time.Unix(1, 123456789).UTC()
	raw := at.Format(time.RFC3339Nano)
	for _, line := range []string{
		`msg="dispatch ci repair: frontier selected" pending_marks_present=false complete=false pre_send_at=` + raw,
		`{"msg":"dispatch ci repair: frontier selected","pending_marks_present":false,"complete":false,"pre_send_at":"` + raw + `"}`,
	} {
		got, err := d7FrontierParseLog([]byte(line))
		if err != nil || got.PendingMarks == nil || *got.PendingMarks || got.Complete == nil || *got.Complete || !got.PreSendAt.Equal(at) {
			t.Errorf("explicit false flags and nanosecond timing: got %+v (%v)", got, err)
		}
	}
	got, err := d7FrontierParseLog([]byte(`msg="dispatch ci repair: frontier selected"`))
	if err != nil || got.PendingMarks != nil || got.Complete != nil {
		t.Errorf("missing flags are unknown, not false: got %+v (%v)", got, err)
	}
}
