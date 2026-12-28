package session

import (
	"slices"
	"testing"
	"time"
)

const (
	positionStream = "s"
	positionAge    = 72 * time.Hour
)

var positionNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func anyExpiryAccess(ExpiryAccessFacts) bool { return true }

func positionRead(first uint64, proof ExpiryProof) ExpiryRead {
	if proof.Through > 0 && proof.At.IsZero() {
		proof.At = positionNow
	}
	return ExpiryRead{StreamID: positionStream, First: first, FirstAt: positionNow.Add(-positionAge).UnixMilli(), MaxAge: positionAge, Now: positionNow, Proof: proof}
}

func positionMail(sequence uint64, age time.Duration) ExpiryCandidate {
	return ExpiryCandidate{StreamID: positionStream, Sequence: sequence, StoredAt: positionNow.Add(-age).UnixMilli()}
}

func openAfter(sequence uint64, age time.Duration) []ExpiryOpenSet {
	return []ExpiryOpenSet{{StreamID: positionStream, Sequence: sequence, StoredAt: positionNow.Add(-age).UnixMilli()}}
}

func lossesOf(e *KnownExpiry) []uint64 {
	var sequences []uint64
	for _, lost := range e.Lost {
		sequences = append(sequences, lost.Sequence)
	}
	return sequences
}

func TestAnOpenSetClosesOnlyOnceItsSessionHasCaughtUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		age   time.Duration
		proof ExpiryProof
		place uint64
		open  bool
	}{
		{"the stored position lags", 60 * time.Hour, ExpiryProof{From: 1, Through: 9}, 9, true},
		{"the position has passed all old mail", 60 * time.Hour, ExpiryProof{From: 1, Through: 9, CaughtUp: true}, 0, false},
		{"the next message had a minute to live", positionAge - time.Minute, ExpiryProof{From: 1, Through: 9, CaughtUp: true}, 0, false},
		{"the next message had a second to live", positionAge - time.Second, ExpiryProof{From: 1, Through: 9, CaughtUp: true}, 4, true},
		{"the consumer began after the place", 60 * time.Hour, ExpiryProof{From: 8, Through: 9, CaughtUp: true}, 4, true},
		{"nothing is proven", 60 * time.Hour, ExpiryProof{}, 4, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := KnownExpiry{Open: openAfter(4, row.age)}
			e.Reconcile(positionRead(2, row.proof))
			if len(e.Lost) != 0 {
				t.Fatalf("nothing has left behind the place, and the record holds the losses %+v", e.Lost)
			}
			if open := len(e.Open) == 1; open != row.open || open && e.Open[0].Sequence != row.place {
				t.Fatalf("the record holds the open sets %+v, want open %t at %d", e.Open, row.open, row.place)
			}
		})
	}
}

func TestTheMarginIsCountedOnTheConsumersClock(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Open: openAfter(4, positionAge-time.Second)}
	read := positionRead(2, ExpiryProof{From: 1, Through: 9, CaughtUp: true, At: positionNow})
	read.Now = positionNow.Add(-time.Hour)
	e.Reconcile(read)
	if len(e.Open) != 1 || e.Open[0].Sequence != 4 {
		t.Fatalf("the next message had a second to live at the consumer's server, and the record holds %+v; a listener's clock an hour behind must not pass it", e.Open)
	}
}

func TestAPossibleLossIsToldAnHourAfterItWasFound(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Open: openAfter(1, 71*time.Hour)}
	e.Reconcile(positionRead(4, ExpiryProof{}))
	if len(e.Lost) != 1 || e.Lost[0].StreamID != AfterKeyStream(positionStream) || e.Lost[0].DueAt != positionNow.Add(time.Hour).UnixMilli() {
		t.Fatalf("the front passed an open place, and the record holds the losses %+v, want one possible loss, due in an hour", e.Lost)
	}
	for i := range 2 {
		later := positionRead(uint64(10*(i+1)), ExpiryProof{})
		later.Now = positionNow.Add(time.Duration(i+1) * 20 * time.Minute)
		e.Reconcile(later)
		if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(uint64(i+1))); report != nil {
			t.Fatalf("after %d minutes the session is told %+v, want nothing within the hour", 20*(i+1), report)
		}
	}
	if len(e.Lost) != 1 {
		t.Fatalf("later possible losses stand beside the first one: %+v", e.Lost)
	}
	due := positionRead(30, ExpiryProof{})
	due.Now = positionNow.Add(time.Hour)
	e.Reconcile(due)
	if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(3)); report == nil || !fresh {
		t.Fatalf("an hour after it was found the possible loss is not told: %+v", e)
	}
}

func TestAPossibleLossIsToldOnceTheSessionHasCaughtUp(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Open: openAfter(1, 71*time.Hour)}
	e.Reconcile(positionRead(4, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	if len(e.Open) != 0 {
		t.Fatalf("the session has caught up and the loss is recorded, and the sets %+v are open", e.Open)
	}
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1)); report == nil {
		t.Fatalf("the session has caught up and is not told of the possible loss: %+v", e)
	}
}

func TestAPossibleLossIsToldAtTheReturnAfterAStop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before bool
	}{
		{"found before the stop", true},
		{"found at the return", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := KnownExpiry{Open: openAfter(1, 71*time.Hour)}
			if row.before {
				e.Reconcile(positionRead(4, ExpiryProof{}))
			}
			e.Stop()
			e.Reconcile(positionRead(4, ExpiryProof{}))
			told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1))
			if told == nil {
				t.Fatalf("the session is back after a stop and is not told: %+v", e)
			}
			e.Confirm(told.Key)
			e.Reconcile(positionRead(20, ExpiryProof{}))
			e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 30})
			if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(2)); fresh {
				t.Fatalf("after the notice at its return the session is told again within the hour: %+v", report)
			}
		})
	}
}

func TestOneNoticeStandsUntilTheSessionAnswersOrReturns(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(e *KnownExpiry){
		"an answer":             func(e *KnownExpiry) { e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40}) },
		"a return after a stop": (*KnownExpiry).Stop,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var e KnownExpiry
			e.Lose(positionMail(1, positionAge))
			first, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1))
			if first == nil {
				t.Fatal("the first loss is not told")
			}
			e.Confirm(first.Key)
			for i := uint64(2); i <= 21; i++ {
				e.Lose(positionMail(i, positionAge))
				if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(i)); report != nil {
					t.Fatalf("a session that takes no mail is told again, of message %d", i)
				}
			}
			end(&e)
			if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(30)); report == nil {
				t.Fatalf("the losses after the first notice are not told: %+v", e)
			}
		})
	}
}

func TestAnAnswerSettlesOnlyItsOwnMessage(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Told: true, Open: openAfter(1, 71*time.Hour)}
	e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 8})
	if len(e.Open) != 1 || e.Open[0].Sequence != 1 || e.Told {
		t.Fatalf("after an answer to message 8 the record is %+v, want its place still at 1 and no mark", e)
	}
	e.Reconcile(positionRead(9, ExpiryProof{}))
	if len(e.Lost) != 1 {
		t.Fatalf("what left between the place and the answered message is not recorded: %+v", e)
	}
}

func TestAnOwedMessageBeforeTheFrontIsLostWhateverTheFloor(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Owed: []ExpiryCandidate{positionMail(3, 71*time.Hour)}}
	e.Reconcile(positionRead(5, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	if got := lossesOf(&e); !slices.Equal(got, []uint64{3}) || e.Lost[0].DueAt != 0 {
		t.Fatalf("message 3 expired unread, and the record holds the losses %+v, want message 3, to be told at once", e.Lost)
	}
}

func TestAMessageThatWasHandedOutExpiresUnderItsOwnNumber(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Open: openAfter(1, 71*time.Hour)}
	read := positionRead(6, ExpiryProof{From: 1, Through: 4})
	read.Unanswered = []ExpiryCandidate{positionMail(5, positionAge)}
	e.Reconcile(read)
	if !slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool {
		return lost.Key() == ExpiryKey{StreamID: positionStream, Sequence: 5} && lost.DueAt == 0
	}) {
		t.Fatalf("message 5 was handed out and expired, and the record holds the losses %+v", e.Lost)
	}
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1)); report == nil || len(report.Losses) != len(e.Lost) {
		t.Fatalf("the notice covers %+v, want each loss on the record, %+v", report, e.Lost)
	}
}

func TestAMessageThatIsHandedOutAfterItsLossIsNotLostAgain(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Owed: []ExpiryCandidate{positionMail(3, positionAge)}}
	e.Reconcile(positionRead(5, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1))
	if told == nil {
		t.Fatal("message 3 expired unread and is not told")
	}
	e.Confirm(told.Key)
	if len(e.Open) != 0 {
		t.Fatalf("UNKNOWN: the session has caught up, and the sets %+v are open", e.Open)
	}
	e.Stop()
	late := positionRead(5, ExpiryProof{})
	late.Unanswered = []ExpiryCandidate{positionMail(3, positionAge)}
	e.Reconcile(late)
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2)); report != nil {
		t.Fatalf("a server handed message 3 out after its loss was told, and the session is told again: %+v", report)
	}
}

func TestASetGoesOnFromTheNextWaitingMessageAfterALoss(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Owed: []ExpiryCandidate{positionMail(3, positionAge)}}
	waiting := positionMail(5, 60*time.Hour)
	read := positionRead(5, ExpiryProof{From: 1, Through: 4, StoredAt: waiting.StoredAt})
	read.Unanswered = []ExpiryCandidate{waiting}
	e.Reconcile(read)
	if got := lossesOf(&e); !slices.Equal(got, []uint64{3}) {
		t.Fatalf("message 3 expired unread, and the record holds the losses %+v", e.Lost)
	}
	e.Reconcile(positionRead(5, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	if len(e.Open) != 0 || len(e.Lost) != 1 {
		t.Fatalf("message 5 had twelve hours to live and is answered, and the record holds the open sets %+v and the losses %+v, want none and message 3", e.Open, e.Lost)
	}
}

func TestAFrontGapIsToldUnderItsOwnKeyWithEachLossBehindIt(t *testing.T) {
	t.Parallel()
	gone := ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 9}
	var e KnownExpiry
	e.Lose(positionMail(3, positionAge))
	e.ReportFront(anyExpiryAccess, gone)
	report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7))
	if report == nil || fresh || report.Key != gone || len(report.Losses) != 1 {
		t.Fatalf("beside the front gap that its frame carries the session is told %+v (new: %t), want the one notice under %+v with the loss", report, fresh, gone)
	}
	e.Confirm(gone)
	if len(e.Lost)+len(e.Notices)+len(e.Reports) != 0 || e.ConfirmedPosition(positionStream) != 9 {
		t.Fatalf("after its confirmation the record holds %+v", e)
	}
	var early KnownExpiry
	early.Confirm(gone)
	early.ReportFront(anyExpiryAccess, gone)
	if early.ConfirmedPosition(positionStream) != 9 || len(early.Reports) != 0 {
		t.Fatalf("a front gap that was confirmed before its write is told again: %+v", early)
	}
}
