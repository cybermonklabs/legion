package session

import (
	"testing"
	"time"
)

func TestAnOpenExpirySetClosesOnlyAtAProvenConsumerPosition(t *testing.T) {
	for _, caughtUp := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored position lags", true: "next cycle reads stored position"}[caughtUp], func(t *testing.T) {
			e := KnownExpiry{Open: []ExpiryOpenSet{{StreamID: "s", Sequence: 4}}}
			e.Reconcile(ExpiryRead{StreamID: "s", First: 1, Places: []ExpirySettled{{StreamID: "s", FirstSequence: 1, Sequence: 9}}, CaughtUp: caughtUp})
			if got := len(e.Open) == 0; got != caughtUp {
				t.Fatalf("closed %t, want %t: %+v", got, caughtUp, e)
			}
		})
	}
}

func TestAPossibleExpiryLossKeepsItsDeadlineAcrossRestarts(t *testing.T) {
	const began = int64(10000000)
	e := KnownExpiry{Open: []ExpiryOpenSet{{StreamID: "s", Sequence: 1}}}
	read := ExpiryRead{StreamID: "s", First: 4, Now: began}
	e.Reconcile(read)
	if len(e.Lost) != 1 || e.Lost[0].DueAt != began+time.Hour.Milliseconds() {
		t.Fatalf("possible loss has no stable deadline: %+v", e)
	}
	for i := range 2 {
		read.Now = began+int64(i+1)*time.Minute.Milliseconds()
		e.Reconcile(read)
		if report, _ := e.Report(func(ExpiryAccessFacts) bool { return true }, ExpiryReportKey(uint64(i+1))); report != nil {
			t.Fatalf("possible loss was told before its deadline: %+v", report)
		}
	}
	read.Now = began+time.Hour.Milliseconds()
	e.Reconcile(read)
	if report, _ := e.Report(func(ExpiryAccessFacts) bool { return true }, ExpiryReportKey(3)); report == nil {
		t.Fatal("possible loss was not told one hour after it was found")
	}
}

func TestANoticeKeepsLaterLossesUntilAnAnswerOrReturn(t *testing.T) {
	for _, returned := range []bool{false, true} {
		t.Run(map[bool]string{false: "answer", true: "return"}[returned], func(t *testing.T) {
			e := KnownExpiry{}
			permits := func(ExpiryAccessFacts) bool { return true }
			e.Lose(ExpiryCandidate{StreamID: "s", Sequence: 1})
			first, _ := e.Report(permits, ExpiryReportKey(1))
			if first == nil { t.Fatal("first loss was not told") }
			e.Confirm(first.Key)
			for i := uint64(2); i <= 21; i++ {
				e.Lose(ExpiryCandidate{StreamID: "s", Sequence: i})
				if report, _ := e.Report(permits, ExpiryReportKey(i)); report != nil { t.Fatalf("idle session got another notice at %d", i) }
			}
			if returned { e.Stop(); e.Return() } else { e.Answer(ExpiryKey{StreamID: "s", Sequence: 22}, "s", 23) }
			if report, _ := e.Report(permits, ExpiryReportKey(23)); report == nil { t.Fatal("losses after the first notice were discarded") }
		})
	}
}

func TestAnAnswerDoesNotPassAnUnrecordedExpiryLoss(t *testing.T) {
	e := KnownExpiry{Open: []ExpiryOpenSet{{StreamID: "s", Sequence: 1, Told: true}}, Told: true}
	e.Answer(ExpiryKey{StreamID: "s", Sequence: 8}, "s", 9)
	if len(e.Open) != 1 || e.Open[0].Sequence != 1 { t.Fatalf("answer passed unseen mail: %+v", e) }
	e.Reconcile(ExpiryRead{StreamID: "s", First: 9, Now: 1})
	if len(e.Lost) != 1 { t.Fatalf("loss between the place and answer disappeared: %+v", e) }
}

func TestAnExpiredOwedMessageIsNotReadByANewConsumersFloor(t *testing.T) {
	e := KnownExpiry{Owed: []ExpiryCandidate{{StreamID: "s", Sequence: 3}}}
	e.Reconcile(ExpiryRead{StreamID: "s", First: 5, Floor: 9, Now: 1})
	if len(e.Lost) != 1 || e.Lost[0].Sequence != 3 { t.Fatalf("new consumer hid pre-create loss: %+v", e) }
}
