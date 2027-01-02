package session

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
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

func TestTheKeyOfARelaysOwnStartIsExactInJavaScriptAndMovesNoFront(t *testing.T) {
	t.Parallel()
	const maxSafeInteger = 1<<53 - 1
	key := StartKey(positionStream, time.Date(2026, 12, 31, 6, 0, 0, 123456789, time.UTC))
	want := ExpiryKey{StreamID: "front:start:" + positionStream, Sequence: 1798696800123456}
	if key == nil || *key != want || key.Sequence > maxSafeInteger {
		t.Fatalf("the key is %+v; want %+v, a sequence that a client reads exactly", key, want)
	}
	if key := StartKey(positionStream, time.Time{}); key != nil {
		t.Fatalf("a start whose consumer has no known creation has the key %+v; want none", key)
	}
	expiry := &KnownExpiry{StreamID: positionStream}
	expiry.Confirm(ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 4})
	expiry.Notice(*key)
	expiry.Confirm(*key)
	if !expiry.HasConfirmed(*key) || expiry.ConfirmedPosition(positionStream) != 4 || expiry.EffectivePosition(positionStream, 2, key) != 4 {
		t.Fatalf("after the confirmation the record holds %+v, with the front at %d and the position at %d; want the key kept and both at 4",
			expiry.Confirmed, expiry.ConfirmedPosition(positionStream), expiry.EffectivePosition(positionStream, 2, key))
	}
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

func TestNoProofPassesWhatARelayWaitsFor(t *testing.T) {
	t.Parallel()
	old := positionNow.Add(-47 * time.Hour)
	for _, row := range []struct {
		name     string
		waiting  []ExpiryCandidate
		through  uint64
		caughtUp bool
	}{
		{"nothing waits", nil, 9, true},
		{"old mail waits", []ExpiryCandidate{positionMail(4, 60*time.Hour)}, 3, false},
		{"mail that is stored ahead of this clock waits", []ExpiryCandidate{positionMail(4, -time.Hour)}, 3, true},
	} {
		relay := StartExpiryProgress(bus.SessionPosition{StreamID: positionStream, Start: 1}, time.Time{}, nil)
		for _, message := range row.waiting {
			relay.Take(message, message.Sequence)
		}
		if proof := relay.Limit(ExpiryProof{From: 1, Through: 9, CaughtUp: true, At: positionNow}, 1, old); proof.Through != row.through || proof.CaughtUp != row.caughtUp {
			t.Errorf("%s: the proof is %+v, want it through %d and caught up: %t", row.name, proof, row.through, row.caughtUp)
		}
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
		if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(uint64(i+1)), time.Time{}); report != nil {
			t.Fatalf("after %d minutes the session is told %+v, want nothing within the hour", 20*(i+1), report)
		}
	}
	if len(e.Lost) != 1 {
		t.Fatalf("later possible losses stand beside the first one: %+v", e.Lost)
	}
	due := positionRead(30, ExpiryProof{})
	due.Now = positionNow.Add(time.Hour)
	e.Reconcile(due)
	if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(3), time.Time{}); report == nil || !fresh {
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
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{}); report == nil {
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
			told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
			if told == nil {
				t.Fatalf("the session is back after a stop and is not told: %+v", e)
			}
			e.Confirm(told.Key)
			e.Reconcile(positionRead(20, ExpiryProof{}))
			e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 30})
			if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(2), time.Time{}); fresh {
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
			first, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
			if first == nil {
				t.Fatal("the first loss is not told")
			}
			e.Confirm(first.Key)
			for i := uint64(2); i <= 21; i++ {
				e.Lose(positionMail(i, positionAge))
				if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(i), time.Time{}); report != nil {
					t.Fatalf("a session that takes no mail is told again, of message %d", i)
				}
			}
			end(&e)
			if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(30), time.Time{}); report == nil {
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

func TestWhatTakesAMessageThatWasShownAgainOffTheRecord(t *testing.T) {
	t.Parallel()
	made := positionNow.Add(-time.Hour)
	shown := ExpiryDelivery{Created: made, Number: 5}
	withhold := func(delivery ExpiryDelivery) func(e *KnownExpiry) {
		return func(e *KnownExpiry) { e.Withhold(ExpiryKey{StreamID: positionStream, Sequence: 3}, delivery) }
	}
	settled := ExpirySettled{StreamID: positionStream, FirstSequence: 1, Sequence: 9}
	for _, row := range []struct {
		name   string
		change func(e *KnownExpiry)
		marked bool
		owed   bool
	}{
		{"withheld at an earlier delivery", withhold(ExpiryDelivery{Created: made, Number: 4}), true, true},
		{"withheld at that delivery", withhold(shown), true, false},
		{"withheld at a later delivery", withhold(ExpiryDelivery{Created: made, Number: 6}), true, false},
		{"withheld at a delivery of the consumer before", withhold(ExpiryDelivery{Created: made.Add(-time.Minute), Number: 9}), true, true},
		{"withheld at a delivery of a later consumer", withhold(ExpiryDelivery{Created: made.Add(time.Minute), Number: 1}), true, false},
		{"withheld at no known delivery", withhold(ExpiryDelivery{}), true, true},
		{"withheld at no known delivery, not shown again", withhold(ExpiryDelivery{}), false, false},
		{"answered", func(e *KnownExpiry) { e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 3}) }, true, false},
		{"passed by the consumer", func(e *KnownExpiry) { e.Reconcile(positionRead(2, ExpiryProof{From: 1, Through: 9})) }, true, true},
		{"passed by the consumer, not shown again", func(e *KnownExpiry) { e.Reconcile(positionRead(2, ExpiryProof{From: 1, Through: 9})) }, false, false},
		{"behind a saved position", func(e *KnownExpiry) { e.KeepSettled(settled); e.Reconcile(positionRead(2, ExpiryProof{})) }, true, true},
		{"behind a saved position, not shown again", func(e *KnownExpiry) { e.KeepSettled(settled); e.Reconcile(positionRead(2, ExpiryProof{})) }, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owed := positionMail(3, 60*time.Hour)
			e := KnownExpiry{Owed: []ExpiryCandidate{owed}}
			if row.marked {
				owed.Shown = &shown
				e.Show(owed)
			}
			row.change(&e)
			if e.Owes(owed.Key()) != row.owed {
				t.Fatalf("the record owes %+v, want message 3 owed %t", e.Owed, row.owed)
			}
			e.Reconcile(positionRead(5, ExpiryProof{}))
			if lost := slices.Contains(lossesOf(&e), 3); lost != row.owed {
				t.Fatalf("message 3 left the stream, and the record holds the losses %+v, want message 3 among them %t", e.Lost, row.owed)
			}
		})
	}
}

func TestAMessageThatWasShownAgainKeepsItsLastDelivery(t *testing.T) {
	t.Parallel()
	made := positionNow.Add(-time.Hour)
	last := ExpiryDelivery{Created: made, Number: 5}
	e := KnownExpiry{Owed: []ExpiryCandidate{positionMail(3, 60*time.Hour)}}
	for _, delivery := range []*ExpiryDelivery{{Created: made, Number: 4}, &last, {Created: made, Number: 2}, {Created: made.Add(-time.Minute), Number: 7}, nil} {
		shown := positionMail(3, 60*time.Hour)
		shown.Shown = delivery
		if delivery == nil {
			e.Pass(shown)
		} else {
			e.Show(shown)
		}
	}
	if len(e.Owed) != 1 || e.Owed[0].Shown == nil || *e.Owed[0].Shown != last {
		t.Fatalf("the record owes %+v, want message 3 once, shown last at %+v", e.Owed, last)
	}
}

func TestAMarkedMessageStandsBesideAnOlderOwedMessage(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{}
	older, shown, later := positionMail(1, 60*time.Hour), positionMail(3, time.Hour), positionMail(5, time.Hour)
	delivery := ExpiryDelivery{Created: positionNow.Add(-2 * time.Hour), Number: 7}
	shown.Shown = &delivery
	e.Pass(older)
	e.Show(shown)
	e.Pass(later)
	if len(e.Owed) != 2 || !e.ShownAgain(shown.Key()) || !e.Owes(older.Key()) {
		t.Fatalf("the marked message must stand beside the older owed one: %+v", e.Owed)
	}
	e.Withhold(shown.Key(), ExpiryDelivery{Created: delivery.Created, Number: 6})
	e.Answer(older.Key())
	if !e.Owes(shown.Key()) {
		t.Fatalf("an earlier withholding and the older message's answer removed the marked message: %+v", e)
	}
	e.Reconcile(positionRead(4, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	if !slices.Contains(lossesOf(&e), shown.Sequence) {
		t.Fatalf("the marked message expired behind a floor advanced by an earlier acknowledgement, without a loss: %+v", e)
	}
}

func TestAMarkedMessageNeitherCoversNorReplacesItsSet(t *testing.T) {
	t.Parallel()
	var e KnownExpiry
	shown := positionMail(3, time.Hour)
	delivery := ExpiryDelivery{Created: positionNow.Add(-2 * time.Hour), Number: 7}
	shown.Shown = &delivery
	e.Show(shown)
	later, earlier := positionMail(5, time.Hour), positionMail(1, 60*time.Hour)
	if !e.Covers(shown) || e.Covers(later) || e.Covers(earlier) {
		t.Fatalf("a mark must cover its own message alone: %+v", e)
	}
	e.Pass(later)
	e.Pass(earlier)
	if len(e.Owed) != 2 || !e.Owes(earlier.Key()) || !e.ShownAgain(shown.Key()) {
		t.Fatalf("the earlier walked message replaced a mark or was covered by it: %+v", e.Owed)
	}
}

func TestAMarkedMessageOpensNoSetByItself(t *testing.T) {
	t.Parallel()
	for _, answer := range []bool{false, true} {
		t.Run(fmt.Sprintf("answered=%t", answer), func(t *testing.T) {
			t.Parallel()
			var e KnownExpiry
			shown := positionMail(3, time.Hour)
			delivery := ExpiryDelivery{Created: positionNow.Add(-2 * time.Hour), Number: 7}
			shown.Shown = &delivery
			e.Show(shown)
			if answer {
				e.Answer(shown.Key())
			} else {
				e.Withhold(shown.Key(), delivery)
			}
			if len(e.Owed)+len(e.Open) != 0 {
				t.Fatalf("settling a stand-alone mark opened its set: %+v", e)
			}
		})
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
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{}); report == nil || len(report.Losses) != len(e.Lost) {
		t.Fatalf("the notice covers %+v, want each loss on the record, %+v", report, e.Lost)
	}
}

func TestAMessageThatIsHandedOutAfterItsLossIsNotLostAgain(t *testing.T) {
	t.Parallel()
	e := KnownExpiry{Owed: []ExpiryCandidate{positionMail(3, positionAge)}}
	e.Reconcile(positionRead(5, ExpiryProof{From: 1, Through: 9, CaughtUp: true}))
	told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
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
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2), time.Time{}); report != nil {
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
	e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
	report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7), time.Time{})
	if report == nil || fresh || report.Key != gone || len(report.Losses) != 1 {
		t.Fatalf("beside the front gap that its frame carries the session is told %+v (new: %t), want the one notice under %+v with the loss", report, fresh, gone)
	}
	e.Confirm(gone)
	if len(e.Lost)+len(e.Notices)+len(e.Reports) != 0 || e.ConfirmedPosition(positionStream) != 9 {
		t.Fatalf("after its confirmation the record holds %+v", e)
	}
	var early KnownExpiry
	early.Confirm(gone)
	early.ReportFront(anyExpiryAccess, gone, false, time.Time{})
	if early.ConfirmedPosition(positionStream) != 9 || len(early.Reports) != 0 {
		t.Fatalf("a front gap that was confirmed before its write is told again: %+v", early)
	}
	waits := KnownExpiry{Notices: []ExpiryKey{gone}}
	waits.Confirm(gone)
	if len(waits.Notices) != 0 {
		t.Fatalf("a front gap that was confirmed while it waited still waits: %+v", waits)
	}
}

func noFrontAnswered(ExpiryKey) bool { return false }

func reportUnder(e *KnownExpiry, key ExpiryKey) *ExpiryReport {
	for _, report := range e.Reports {
		if report.Key == key {
			return &report
		}
	}
	return nil
}

func TestAFrontGapThatItsFrameTellsLeavesTheRestOfTheRecordToBeTold(t *testing.T) {
	t.Parallel()
	front := func(sequence uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: sequence}
	}
	first, second := front(9), front(12)
	reported := func(fronts ...ExpiryKey) KnownExpiry {
		var e KnownExpiry
		for _, gone := range fronts {
			e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
		}
		return e
	}
	withLoss := KnownExpiry{}
	withLoss.Lose(positionMail(3, positionAge))
	withLoss.ReportFront(anyExpiryAccess, first, false, time.Time{})
	for _, row := range []struct {
		name    string
		record  KnownExpiry
		fronts  []ExpiryKey
		pending bool
		aside   []ExpiryKey
		losses  int
	}{
		{"no front that a frame tells", reported(first), nil, true, nil, 0},
		{"the one front", reported(first), []ExpiryKey{first}, false, []ExpiryKey{first}, 0},
		{"both fronts", reported(first, second), []ExpiryKey{second, first}, false, []ExpiryKey{first, second}, 0},
		{"one front of two", reported(first, second), []ExpiryKey{second}, true, []ExpiryKey{second}, 0},
		{"a front whose report took in a loss", withLoss, []ExpiryKey{first}, true, []ExpiryKey{first}, 1},
		{"a front that the record does not hold", reported(first), []ExpiryKey{second}, true, nil, 0},
		{"a front whose report is not written yet", KnownExpiry{Notices: []ExpiryKey{first}}, []ExpiryKey{first}, false, []ExpiryKey{first}, 0},
		{"another front whose report is not written yet", KnownExpiry{Notices: []ExpiryKey{first}}, []ExpiryKey{second}, true, nil, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if pending := row.record.PendingBeside(row.fronts); pending != row.pending {
				t.Errorf("beside %+v the record %+v is pending %t, want %t", row.fronts, row.record, pending, row.pending)
			}
			e := row.record
			report, fresh := e.ReportBeside(row.fronts, noFrontAnswered, anyExpiryAccess, ExpiryReportKey(7), time.Time{})
			if told := report != nil; told != row.pending {
				t.Fatalf("beside %+v the session is told %+v, want a notice: %t", row.fronts, report, row.pending)
			}
			if row.losses > 0 && (!fresh || len(report.Losses) != row.losses || len(report.Notices) != 0) {
				t.Errorf("the notice beside the front is %+v (new: %t), want a new one of %d losses alone", report, fresh, row.losses)
			}
			for _, gone := range row.aside {
				if report != nil && report.Key == gone {
					t.Errorf("the session is told the front %+v, which its frame tells", gone)
				}
				want, got := reportUnder(&row.record, gone), reportUnder(&e, gone)
				if want != nil {
					want.Losses = want.Losses[:0]
				}
				if !reflect.DeepEqual(got, want) || !slices.Contains(e.Notices, gone) {
					t.Errorf("the front %+v goes back with the report %+v, want %+v: a loss has one report; the record holds %+v", gone, got, want, e)
				}
			}
		})
	}
}

func TestALossIsToldWhereTheRelayRestartsDuringTheJudgement(t *testing.T) {
	t.Parallel()
	at := func(created time.Duration, position bus.SessionPosition, later time.Duration) bus.SessionPosition {
		position.StreamID, position.Created, position.Start, position.At = positionStream, positionNow.Add(created), 1, positionNow.Add(later)
		return position
	}
	mail := func(sequence uint64, left time.Duration) ExpiryCandidate {
		return positionMail(sequence, positionAge-left)
	}
	lost, next, last := mail(1, 8*time.Second), mail(2, time.Hour), mail(3, 2*time.Hour)
	for _, row := range []struct {
		name    string
		created time.Duration
		restart bus.SessionPosition
		first   uint64
	}{
		{"and makes the consumer again, so its numbers begin at 1", time.Second, bus.SessionPosition{}, 1},
		{"on the same consumer, whose floor has passed the message that expired", -time.Hour, bus.SessionPosition{Stream: 2, Consumer: 2, Floor: 1, FloorConsumer: 2}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := at(-time.Hour, bus.SessionPosition{Stream: 1, Consumer: 2}, 0)
			answer := ExpiryAnswer{Position: before, Relay: StartExpiryProgress(before, time.Time{}, nil)}
			relay := StartExpiryProgress(at(row.created, row.restart, 9*time.Second), time.Time{}, nil)
			for i, message := range []ExpiryCandidate{next, last} {
				relay.Take(message, row.first+uint64(i))
				relay.Answer(message.Sequence)
			}
			read := func(first ExpiryCandidate, answer ExpiryAnswer, later time.Duration) ExpiryRead {
				now := positionNow.Add(later)
				old := now.Add(-47 * time.Hour)
				return ExpiryRead{StreamID: positionStream, First: first.Sequence, FirstAt: first.StoredAt, MaxAge: positionAge, Now: now,
					Proof: answer.Prove(relay, 100, old), Unanswered: relay.Unanswered(old, 0)}
			}
			e := KnownExpiry{StreamID: positionStream, Owed: []ExpiryCandidate{lost}}
			e.Reconcile(read(lost, answer, 10*time.Second))
			count := row.first + 1
			after := at(row.created, bus.SessionPosition{Stream: 200, Consumer: count, Floor: 200, FloorConsumer: count}, time.Minute)
			e.Reconcile(read(next, ExpiryAnswer{Position: after, Relay: relay}, time.Minute))
			if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{}); report == nil {
				t.Fatalf("message 1 expired unread and is not told: %+v", e)
			}
		})
	}
}

func TestALossMovesASetPastNoMailBeforeTheConsumersStart(t *testing.T) {
	t.Parallel()
	at := bus.SessionPosition{StreamID: positionStream, Created: positionNow.Add(-time.Hour), Start: 5, Stream: 8, Consumer: 2, Floor: 8, FloorConsumer: 2, At: positionNow}
	proof := ExpiryAnswer{Position: at}.Prove(nil, 0, positionNow.Add(-47*time.Hour))
	if proof.From != 5 || proof.Through != 8 {
		t.Fatalf("UNKNOWN: a consumer that began at 5 proves %+v, want the messages 5 to 8", proof)
	}
	e := KnownExpiry{StreamID: positionStream, Owed: []ExpiryCandidate{positionMail(1, positionAge)}}
	e.Reconcile(positionRead(2, proof))
	if got := lossesOf(&e); !slices.Equal(got, []uint64{1}) || len(e.Open) != 1 || e.Open[0].Sequence != 1 {
		t.Fatalf("message 1 expired and 2 to 4 were never handed out: the losses are %v and the sets %+v, want the loss of 1 and its set left there", got, e.Open)
	}
	e.Reconcile(positionRead(5, proof))
	if !slices.ContainsFunc(e.Lost, func(lost ExpiryCandidate) bool { return lost.StreamID == AfterKeyStream(positionStream) }) {
		t.Fatalf("messages 2 to 4 expired and no loss stands for them: %+v", e)
	}
}

func TestAMessageWhoseAccessFactsChangedIsLostOnce(t *testing.T) {
	t.Parallel()
	walked, taken := positionMail(1, positionAge), positionMail(1, positionAge)
	walked.AccessFacts = ExpiryAccessFacts{Projects: []string{"OLD"}}
	taken.AccessFacts = ExpiryAccessFacts{Projects: []string{"NEW"}}
	e := KnownExpiry{StreamID: positionStream, Owed: []ExpiryCandidate{walked}}
	read := positionRead(1, ExpiryProof{})
	read.Unanswered = []ExpiryCandidate{taken}
	e.Reconcile(read)
	if len(e.Owed) != 1 {
		t.Errorf("message 1 waits for one answer and is owed %d times: %+v", len(e.Owed), e.Owed)
	}
	e.Lose(walked)
	e.Lose(taken)
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{}); report == nil || len(report.Losses) != 1 {
		t.Fatalf("message 1 was lost and the report is %+v, want it named once", report)
	}
}

func TestAFrontGapIsToldUnderTheKeyThatItsFrameHas(t *testing.T) {
	t.Parallel()
	gone := ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 9}
	for _, row := range []struct {
		name   string
		beside func(e *KnownExpiry)
		want   ExpiryKey
	}{
		{"alone", func(*KnownExpiry) {}, gone},
		{"with a loss behind it", func(e *KnownExpiry) { e.Lose(positionMail(3, positionAge)) }, gone},
		{"with a loss after it", func(e *KnownExpiry) { e.Lose(positionMail(11, positionAge)) }, ExpiryReportKey(7)},
		{"with a loss behind it that stands for one after it", func(e *KnownExpiry) {
			e.Judged = ExpiryKey{StreamID: positionStream, Sequence: 11}
			e.Lose(positionMail(3, positionAge))
		}, ExpiryReportKey(7)},
		{"beside the notice of a record that was replaced unread", func(e *KnownExpiry) {
			e.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: 3})
		}, ExpiryReportKey(7)},
		{"after the session confirmed that notice alone", func(e *KnownExpiry) {
			e.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: 3})
			e.Report(anyExpiryAccess, ExpiryReportKey(4), time.Time{})
			e.Confirm(ExpiryReportKey(4))
			e.Answer(ExpiryKey{})
		}, ExpiryReportKey(7)},
		{"after the session confirmed that notice and a front gap beside it", func(e *KnownExpiry) {
			e.Notice(ExpiryKey{StreamID: DamagedRecordStream, Sequence: 3})
			e.Notice(ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 5})
			e.Report(anyExpiryAccess, ExpiryReportKey(4), time.Time{})
			e.Confirm(ExpiryReportKey(4))
			e.Answer(ExpiryKey{})
		}, gone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := KnownExpiry{StreamID: positionStream}
			row.beside(&e)
			e.Notice(gone)
			report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7), time.Time{})
			if report == nil || !fresh || report.Key != row.want || !slices.Contains(report.Notices, gone) {
				t.Fatalf("a registration tells the front gap by %+v (new: %t), want a new notice of it under %+v", report, fresh, row.want)
			}
			e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
			if len(e.Reports) != 1 {
				t.Fatalf("after the frame that tells the same gap the record holds the reports %+v, want the one", e.Reports)
			}
		})
	}
}

func TestAGapBehindAToldFrontIsNotToldAfterIt(t *testing.T) {
	t.Parallel()
	front := func(streamID string, sequence uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(streamID), Sequence: sequence}
	}
	for _, row := range []struct {
		name        string
		told, later ExpiryKey
		want        bool
	}{
		{"a gap behind it", front(positionStream, 9), front(positionStream, 7), false},
		{"a gap past it", front(positionStream, 9), front(positionStream, 12), true},
		{"a gap of the stream that was made anew", front("the stream before", 9), front(positionStream, 7), true},
		{"a second record that was replaced unread", ExpiryKey{StreamID: DamagedRecordStream, Sequence: 9}, ExpiryKey{StreamID: DamagedRecordStream, Sequence: 7}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := KnownExpiry{StreamID: positionStream}
			e.Notice(row.told)
			told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
			if told == nil {
				t.Fatalf("UNKNOWN: the notice %+v is not told", row.told)
			}
			e.Notice(row.later)
			e.Answer(ExpiryKey{})
			e.Confirm(told.Key)
			if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2), time.Time{}); (report != nil) != row.want {
				t.Fatalf("after %+v was told and confirmed the session is told %+v, want a notice of %+v: %t", row.told, report, row.later, row.want)
			}
		})
	}
}

func TestAFrontGapWrittenAfterItsAnswerHoldsBackNoLaterLoss(t *testing.T) {
	t.Parallel()
	gone := ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 9}
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("answered before the write: %t", answered), func(t *testing.T) {
			t.Parallel()
			e := KnownExpiry{StreamID: positionStream}
			e.ReportFront(anyExpiryAccess, gone, answered, time.Time{})
			e.Confirm(gone)
			e.Lose(positionMail(11, positionAge))
			if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2), time.Time{}); (report != nil) != answered {
				t.Fatalf("the later loss is told: %t, want %t, since the session has answered a message after the notice: %+v", report != nil, answered, e)
			}
		})
	}
}

func positionFront(sequence uint64) ExpiryKey {
	return ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: sequence}
}

func toldAnHourAfterConfirming(e *KnownExpiry, front ExpiryKey, first uint64) *ExpiryReport {
	e.Confirm(front)
	e.Answer(ExpiryKey{})
	later := positionRead(first, ExpiryProof{})
	later.Now = positionNow.Add(ExpiryLossPatience)
	e.Reconcile(later)
	report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(8), time.Time{})
	return report
}

func TestALossThatARegistrationFindsBesideAFrontReportHasANoticeOfItsOwn(t *testing.T) {
	t.Parallel()
	gone := positionFront(4)
	e := &KnownExpiry{StreamID: positionStream, Open: openAfter(2, positionAge)}
	e.Reconcile(positionRead(5, ExpiryProof{}))
	e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
	before := reportUnder(e, gone)
	if before == nil || len(before.Losses) != 1 {
		t.Fatalf("UNKNOWN: the front is reported by %+v, want it with the possible loss before it", before)
	}
	e.Reconcile(positionRead(6, ExpiryProof{}))
	if report, _ := e.ReportBeside([]ExpiryKey{gone}, noFrontAnswered, anyExpiryAccess, ExpiryReportKey(7), time.Time{}); report != nil {
		t.Fatalf("the registration tells %+v, want nothing: the possible losses are due in an hour", report)
	}
	if after := reportUnder(e, gone); !reflect.DeepEqual(after, before) {
		t.Errorf("the front goes back with the report %+v, want what it covered before, %+v", after, before)
	}
	if report := toldAnHourAfterConfirming(e, gone, 6); report == nil || !slices.Equal(report.Losses, []ExpiryKey{{StreamID: AfterKeyStream(positionStream), Sequence: 5}}) {
		t.Errorf("after the confirmation of the front the session is told %+v, want the possible loss at 5; the record holds %+v", report, e)
	}
}

func TestAFrontReportThatIsWrittenAfterTheFrontMovedStandsForNoLoss(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]ExpiryKey{"the stream's front": positionFront(4), "a relay's own start": *StartKey(positionStream, positionNow)} {
		for _, moved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, moved: %t", name, moved), func(t *testing.T) {
				t.Parallel()
				e := &KnownExpiry{StreamID: positionStream, Open: openAfter(2, positionAge)}
				if gone != positionFront(4) {
					e.Confirm(positionFront(4))
				}
				first := uint64(5)
				if moved {
					first++
				}
				e.Reconcile(positionRead(first, ExpiryProof{}))
				e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
				if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7), time.Time{}); report == nil || fresh || report.Key != gone {
					t.Fatalf("beside the frame that carries the gap the session is told %+v (new: %t), want the notice under %+v", report, fresh, gone)
				}
				if report := toldAnHourAfterConfirming(e, gone, first); (report != nil) != moved {
					t.Fatalf("after the confirmation of the gap through 4, with the front at %d at its write, the session is told %+v, want a notice of the possible loss: %t", first, report, moved)
				}
			})
		}
	}
}

func markedMail(sequence uint64) ExpiryCandidate {
	mail := positionMail(sequence, positionAge)
	mail.Shown = &ExpiryDelivery{Created: positionNow, Number: sequence}
	return mail
}

func walkedRead(first, walked uint64) ExpiryRead {
	read := positionRead(first, ExpiryProof{})
	read.NotedFrom, read.NotedThrough = 1, walked
	return read
}

func TestAFrontReportThatIsWrittenAfterTheFrontMovedStandsForALossThatEndsInItsGap(t *testing.T) {
	t.Parallel()
	passed := func(messages ...ExpiryCandidate) func(e *KnownExpiry) {
		return func(e *KnownExpiry) {
			for _, message := range messages {
				e.Pass(message)
			}
		}
	}
	ofOtherRights := notedMail(5, positionAge)
	ofOtherRights.AccessFacts.Projects = []string{"B"}
	for _, row := range []struct {
		name     string
		first    uint64
		record   func(e *KnownExpiry)
		hidden   bool
		reported []uint64
		later    []uint64
	}{
		{"before the front moves", 5, passed(notedMail(4, positionAge)), false, []uint64{4}, nil},
		{"a message that the walk named", 6, passed(notedMail(4, positionAge)), false, []uint64{4}, nil},
		{"a message that was shown again", 6, func(e *KnownExpiry) {
			e.Pass(notedMail(4, positionAge))
			e.Show(markedMail(4))
		}, false, []uint64{4}, nil},
		{"a message behind an open set of its rights", 6, func(e *KnownExpiry) {
			e.Open = openAfter(2, positionAge)
			e.Pass(notedMail(4, positionAge))
		}, false, []uint64{4}, nil},
		{"a message with another behind it that is still stored", 6, passed(notedMail(4, positionAge), notedMail(6, positionAge)), false, []uint64{4}, nil},
		{"a message and one after the gap of other rights", 6, passed(notedMail(4, positionAge), ofOtherRights), false, []uint64{4}, []uint64{5}},
		{"a message after the gap alone", 6, passed(notedMail(5, positionAge)), false, nil, []uint64{5}},
		{"a message that the session may not read", 6, passed(notedMail(4, positionAge)), true, nil, []uint64{4}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gone := positionFront(4)
			e := &KnownExpiry{StreamID: positionStream}
			row.record(e)
			e.Reconcile(walkedRead(row.first, row.first-1))
			e.ReportFront(func(ExpiryAccessFacts) bool { return !row.hidden }, gone, false, time.Time{})
			if reported := reportedBy(t, e, gone); !slices.Equal(reported, row.reported) {
				t.Errorf("the gap through 4, with the front at %d at its write, stands for the losses at %v, want %v", row.first, reported, row.reported)
			}
			var later []uint64
			if report := toldAnHourAfterConfirming(e, gone, row.first); report != nil {
				later = sequencesOf(report.Losses)
			}
			if !slices.Equal(later, row.later) {
				t.Errorf("after the confirmation of the gap through 4 the session is told of %v, want %v", later, row.later)
			}
		})
	}
}

func sequencesOf(losses []ExpiryKey) []uint64 {
	var sequences []uint64
	for _, loss := range losses {
		sequences = append(sequences, loss.Sequence)
	}
	return sequences
}

func reportedBy(t *testing.T, e *KnownExpiry, front ExpiryKey) []uint64 {
	t.Helper()
	report := reportUnder(e, front)
	if report == nil {
		t.Fatalf("UNKNOWN: the record holds the reports %+v, want one under %+v", e.Reports, front)
	}
	return sequencesOf(report.Losses)
}

func TestAFrontReportLeavesALossToBeToldThatCanStandForMailAfterItsGap(t *testing.T) {
	t.Parallel()
	named, unnamed := notedMail(4, positionAge), positionMail(4, positionAge)
	notedSince := walkedRead(6, 5)
	notedSince.NotedFrom = 6
	caughtUp := walkedRead(6, 7)
	caughtUp.Proof = ExpiryProof{From: 10, Through: 12, At: positionNow, CaughtUp: true}
	stored := func(t *testing.T, e *KnownExpiry) {
		t.Helper()
		record, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("UNKNOWN: encode the record: %v", err)
		}
		*e = KnownExpiry{}
		if err := json.Unmarshal(record, e); err != nil {
			t.Fatalf("UNKNOWN: decode the record: %v", err)
		}
	}
	for _, row := range []struct {
		name   string
		lost   uint64
		record func(e *KnownExpiry)
		read   ExpiryRead
		then   func(t *testing.T, e *KnownExpiry)
	}{
		{"a later message that is named behind it has left too", 4, func(e *KnownExpiry) {
			e.Pass(named)
			e.Pass(notedMail(5, positionAge))
		}, walkedRead(6, 5), nil},
		{"it takes in a later loss", 4, func(e *KnownExpiry) {
			e.Pass(named)
			e.Show(markedMail(4))
			e.Pass(notedMail(5, positionAge))
		}, walkedRead(6, 5), nil},
		{"it takes in a later loss of which the last message is not known", 4, func(e *KnownExpiry) {
			e.Pass(named)
			e.Show(markedMail(4))
			e.Pass(positionMail(5, positionAge))
		}, walkedRead(6, 5), nil},
		{"it takes in a later loss, and its own last message is not known", 3, func(e *KnownExpiry) {
			e.Pass(positionMail(3, positionAge))
			e.Show(markedMail(3))
			e.Pass(named)
		}, walkedRead(6, 5), nil},
		{"it is lost once more, and the last message is not known", 4, func(e *KnownExpiry) { e.Pass(named) }, walkedRead(6, 5), func(_ *testing.T, e *KnownExpiry) { e.Lose(unnamed) }},
		{"it takes in mail from before the start of the session's consumer", 4, func(e *KnownExpiry) {
			e.Pass(named)
			e.Pass(notedMail(7, positionAge))
		}, caughtUp, nil},
		{"the walk stands behind a message that has left", 4, func(e *KnownExpiry) { e.Pass(named) }, walkedRead(6, 4), nil},
		{"a walker that notes nothing passed the mail behind it", 4, func(e *KnownExpiry) { e.Pass(named) }, notedSince, nil},
		{"nothing says how far the walk has noted", 4, func(e *KnownExpiry) { e.Pass(named) }, positionRead(6, ExpiryProof{}), nil},
		{"the walk has not noted what waits behind it", 4, func(e *KnownExpiry) { e.Pass(unnamed) }, walkedRead(6, 5), nil},
		{"more messages wait behind it than the record names", 4, func(e *KnownExpiry) {
			e.Pass(named)
			for behind := range uint64(ExpiryBehindMost + 1) {
				e.Pass(notedMail(7+behind, positionAge))
			}
		}, walkedRead(6, 40), nil},
		{"a shown message with an open set beside it", 4, func(e *KnownExpiry) {
			e.Pass(unnamed)
			e.Show(markedMail(4))
		}, walkedRead(6, 5), nil},
		{"an older message took the place of the one behind it, and was answered", 4, func(e *KnownExpiry) {
			e.Pass(named)
			e.Pass(notedMail(5, positionAge))
			e.Show(markedMail(4))
			older := positionMail(3, positionAge)
			e.Pass(older)
			e.Answer(older.Key())
		}, walkedRead(6, 5), nil},
		{"another write found it", 4, func(e *KnownExpiry) { e.Pass(named) }, walkedRead(6, 5), stored},
	} {
		t.Run(row.name, func(t *testing.T) {
			gone := positionFront(4)
			e := &KnownExpiry{StreamID: positionStream}
			row.record(e)
			e.Reconcile(row.read)
			if row.then != nil {
				row.then(t, e)
			}
			if !slices.Equal(lossesOf(e), []uint64{row.lost}) {
				t.Fatalf("UNKNOWN: the record holds the losses at %v, want the one at %d", lossesOf(e), row.lost)
			}
			e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
			if reported := reportedBy(t, e, gone); len(reported) > 0 {
				t.Errorf("the gap through 4 stands for the losses at %v, want none: the one at %d can stand for mail that left after the frame", reported, row.lost)
			}
			if report := toldAnHourAfterConfirming(e, gone, row.read.First); report == nil || !slices.Equal(sequencesOf(report.Losses), []uint64{row.lost}) {
				t.Errorf("after the confirmation of the gap through 4 the session is told %+v, want the loss that stands for the mail after it", report)
			}
		})
	}
}

func TestTheLossOfAnOlderMessageLeavesWhatWaitsUnnamedBehindItToBeTold(t *testing.T) {
	t.Parallel()
	older, shown, unnamed := positionMail(3, positionAge), notedMail(4, positionAge), notedMail(5, positionAge)
	replaced := func(e *KnownExpiry) {
		e.Pass(shown)
		e.Pass(unnamed)
		e.Show(markedMail(4))
		e.Pass(older)
	}
	covered := func(e *KnownExpiry) {
		e.Pass(shown)
		e.Show(markedMail(4))
		e.Pass(older)
		e.Pass(unnamed)
	}
	for _, row := range []struct {
		name   string
		record func(e *KnownExpiry)
		first  uint64
		told   uint64
	}{
		{"it took the place of 5, and 4 expires after it", replaced, 4, 4},
		{"it took the place of 5, and 4 expires with it", replaced, 5, 5},
		{"the walk passed 5 behind it, and 4 expires after it", covered, 4, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gone := positionFront(4)
			e := &KnownExpiry{StreamID: positionStream}
			row.record(e)
			if !e.Owes(older.Key()) || !e.ShownAgain(shown.Key()) || e.Owes(unnamed.Key()) {
				t.Fatalf("UNKNOWN: the record owes %+v, want 3, and 4 as shown again, and not 5", e.Owed)
			}
			if told := hearsThrough(e, row.first, 1); !slices.Equal(told, []uint64{3}) {
				t.Fatalf("UNKNOWN: with the front at %d the session is told of %v, want 3", row.first, told)
			}
			e.Reconcile(walkedRead(6, 5))
			e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
			if report := toldAnHourAfterConfirming(e, gone, 6); report == nil || !slices.Equal(sequencesOf(report.Losses), []uint64{row.told}) {
				t.Errorf("5 has expired, and after the confirmation of the gap through 4 the session is told %+v, want the loss at %d, which stands for 5", report, row.told)
			}
		})
	}
}

func TestAFrontThatTheSessionConfirmedBeforeItsReportLeavesItsLossesToBeTold(t *testing.T) {
	t.Parallel()
	other := ExpiryKey{StreamID: "an-earlier-report", Sequence: 1}
	for _, row := range []struct {
		name      string
		confirmed ExpiryKey
		stays     bool
	}{
		{"it confirmed that front", positionFront(4), false},
		{"it confirmed a later front", positionFront(6), false},
		{"it confirmed another notice", other, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := &KnownExpiry{StreamID: positionStream}
			e.Lose(positionMail(2, positionAge))
			e.Reports = []ExpiryReport{{Key: other, Losses: []ExpiryKey{positionMail(2, positionAge).Key()}}}
			e.Lose(positionMail(3, positionAge))
			e.ReportFront(anyExpiryAccess, positionFront(4), false, time.Time{})
			before, fronts := reportUnder(e, positionFront(4)), []ExpiryKey{positionFront(4)}
			if before == nil || !slices.Equal(before.Losses, []ExpiryKey{positionMail(3, positionAge).Key()}) {
				t.Fatalf("UNKNOWN: the front is reported by %+v, want it with the loss of 3", before)
			}
			e.ConfirmBeside(fronts, row.confirmed)
			after := reportUnder(e, positionFront(4))
			if row.stays {
				if !reflect.DeepEqual(after, before) || !e.Told || !slices.Equal(lossesOf(e), []uint64{3}) {
					t.Fatalf("after the confirmation of %+v the record holds %+v, want the front with its loss, and the wait for a further notice", row.confirmed, e)
				}
				return
			}
			if after != nil || slices.Contains(e.Notices, positionFront(4)) {
				t.Errorf("after the confirmation of %+v the record still holds the front: %+v", row.confirmed, e)
			}
			e.Confirm(other)
			if report, fresh := e.ReportBeside(fronts, noFrontAnswered, anyExpiryAccess, ExpiryReportKey(7), time.Time{}); !fresh || !slices.Equal(report.Losses, before.Losses) {
				t.Errorf("the session is told %+v (new: %t), want the loss of 3, which its confirmation did not name", report, fresh)
			}
		})
	}
}

func TestTheWaitForAFurtherNoticeBesideAFrontThatItsFrameTells(t *testing.T) {
	t.Parallel()
	gone := positionFront(9)
	for _, row := range []struct {
		name     string
		replaced bool
		lost     bool
		told     bool
		answered bool
		want     bool
	}{
		{"the session has answered nothing since", false, false, true, false, true},
		{"the session has answered since", false, false, true, true, false},
		{"the wait was over before", false, false, false, false, false},
		{"a new notice is told", false, true, false, false, true},
		{"a new notice is told, and the session has answered the front's frame", false, true, true, true, true},
		{"a new notice is told on a record that was replaced unread", true, false, false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := &KnownExpiry{StreamID: positionStream}
			if row.replaced {
				e = e.replacedUnread(3)
			}
			e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
			if row.lost {
				e.Lose(positionMail(11, positionAge))
			}
			e.Told = row.told
			report, fresh := e.ReportBeside([]ExpiryKey{gone}, func(front ExpiryKey) bool { return row.answered && front == gone }, anyExpiryAccess, ExpiryReportKey(7), time.Time{})
			if want := row.lost || row.replaced; (report != nil) != want || fresh != want {
				t.Fatalf("beside the front the session is told %+v (new: %t), want a new notice: %t", report, fresh, want)
			}
			if reportUnder(e, gone) == nil {
				t.Errorf("the record holds the reports %+v, want the front's back", e.Reports)
			}
			if e.Told != row.want {
				t.Errorf("the record says that the session waits for its answer before a further notice: %t, want %t", e.Told, row.want)
			}
		})
	}
}

func TestTheWaitForAFurtherNoticeEndsOnceTheSessionHasAnsweredEachFront(t *testing.T) {
	t.Parallel()
	earlier, later := positionFront(9), positionFront(12)
	for _, row := range []struct {
		name     string
		answered []ExpiryKey
		want     bool
	}{
		{"neither", nil, true},
		{"the earlier one alone", []ExpiryKey{earlier}, true},
		{"the later one alone", []ExpiryKey{later}, true},
		{"both", []ExpiryKey{earlier, later}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := &KnownExpiry{StreamID: positionStream}
			e.ReportFront(anyExpiryAccess, earlier, false, time.Time{})
			e.ReportFront(anyExpiryAccess, later, false, time.Time{})
			if !e.Told || reportUnder(e, earlier) == nil || reportUnder(e, later) == nil {
				t.Fatalf("UNKNOWN: the record holds %+v, want both fronts reported and the wait for a further notice", e)
			}
			if report, _ := e.ReportBeside([]ExpiryKey{earlier, later}, func(front ExpiryKey) bool { return slices.Contains(row.answered, front) }, anyExpiryAccess, ExpiryReportKey(7), time.Time{}); report != nil {
				t.Fatalf("beside the fronts the session is told %+v, want nothing", report)
			}
			if e.Told != row.want {
				t.Errorf("the record says that the session waits for its answer before a further notice: %t, want %t", e.Told, row.want)
			}
		})
	}
}

func TestThatASessionHasCaughtUpIsWrittenOnlyBesideTheServersTime(t *testing.T) {
	t.Parallel()
	server := time.Now()
	for _, row := range []struct {
		name string
		now  time.Time
		age  time.Duration
		want bool
	}{
		{"at once", server, positionAge, true},
		{"after a judgement that took a whole cycle", server.Add(40 * time.Second), positionAge, true},
		{"after ten minutes", server.Add(10 * time.Minute), positionAge, true},
		{"after more", server.Add(10*time.Minute + time.Second), positionAge, false},
		{"after a night in which the machine slept", clocktest.AfterSleep(t, server, 10*time.Hour), positionAge, false},
		{"by a clock that is ten minutes behind the server's", server.Add(-10 * time.Minute), positionAge, true},
		{"by a clock that is further behind", server.Add(-10*time.Minute - time.Second), positionAge, false},
		{"on a stream whose mail lives a third as long", server.Add(4 * time.Minute), positionAge / 3, false},
	} {
		read := ExpiryRead{MaxAge: row.age, Proof: ExpiryProof{From: 1, Through: 9, At: server, CaughtUp: true}}
		written := read.WrittenAt(row.now)
		if written.Proof.CaughtUp != row.want {
			t.Errorf("%s it is written that the session has caught up: %t, want %t", row.name, written.Proof.CaughtUp, row.want)
		}
		if written.Proof.CaughtUp = true; written.Proof != read.Proof {
			t.Errorf("%s the proof is written as %+v, want everything else in %+v", row.name, written.Proof, read.Proof)
		}
		if read.Proof.CaughtUp = false; read.WrittenAt(row.now).Proof.CaughtUp {
			t.Errorf("%s it is written that a session has caught up which has not", row.name)
		}
	}
}

func TestASetThatClosesBesideAHiddenLossIsStillTold(t *testing.T) {
	t.Parallel()
	hidden := positionMail(2, 60*time.Hour)
	hidden.AccessFacts = ExpiryAccessFacts{Projects: []string{"HIDDEN"}}
	e := KnownExpiry{Open: openAfter(1, 70*time.Hour), Lost: []ExpiryCandidate{hidden}}
	e.Reconcile(positionRead(1, ExpiryProof{Began: positionNow.Add(-time.Hour), From: 5, Through: 6, CaughtUp: true}))
	report, _ := e.Report(func(facts ExpiryAccessFacts) bool { return !facts.Equal(hidden.AccessFacts) }, ExpiryReportKey(1), time.Time{})
	want := ExpiryKey{StreamID: AfterKeyStream(positionStream), Sequence: 2}
	if report == nil || !slices.Equal(report.Losses, []ExpiryKey{want}) || len(e.Open) > 0 {
		t.Fatalf("beside a loss that the session may not read its other set is told by %+v, want a report of %+v and the set closed; the record is %+v", report, want, e)
	}
}

func TestAGapOfTheFrontWaitsWhereTheSessionHasConfirmedItsLastNotice(t *testing.T) {
	t.Parallel()
	hidden := func(ExpiryAccessFacts) bool { return false }
	front := func(sequence uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: sequence}
	}
	e := KnownExpiry{Lost: []ExpiryCandidate{positionMail(2, 60*time.Hour)}}
	told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
	if told == nil {
		t.Fatal("UNKNOWN: the first loss is not told")
	}
	unconfirmed := e
	unconfirmed.Notice(front(4))
	if report, fresh := unconfirmed.Report(hidden, ExpiryReportKey(2), time.Time{}); !fresh || !slices.Equal(report.Notices, []ExpiryKey{front(4)}) {
		t.Fatalf("beside an unconfirmed report that may not be told now the front's gap is told by %+v, want a report of its own", report)
	}
	e.Confirm(told.Key)
	e.Notice(front(4))
	if report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(3), time.Time{}); report != nil {
		t.Fatalf("with no message answered since its last notice the session is told %+v, want nothing", report)
	}
	e.Notice(front(6))
	e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40})
	report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(4), time.Time{})
	if report == nil || !slices.Equal(report.Notices, []ExpiryKey{front(6)}) {
		t.Fatalf("after its next answer the session is told %+v, want one notice through 6", report)
	}
}

func notedMail(sequence uint64, age time.Duration) ExpiryCandidate {
	message := positionMail(sequence, age)
	message.Noted = true
	return message
}

func positionReadBeforeAYoungFront(first uint64, proof ExpiryProof) ExpiryRead {
	read := positionRead(first, proof)
	read.FirstAt = positionNow.Add(2*time.Hour - positionAge).UnixMilli()
	return read
}

// hearsThrough lets the front reach first, with walkers that note since notedFrom, and returns the messages that the
// session is then told of. It confirms each notice. The second look comes once a possible loss has waited long enough.
func hearsThrough(e *KnownExpiry, first, notedFrom uint64) (told []uint64) {
	for _, later := range []time.Duration{0, 2 * ExpiryLossPatience} {
		read := positionReadBeforeAYoungFront(first, ExpiryProof{})
		read.NotedFrom, read.Now = notedFrom, positionNow.Add(later)
		e.Reconcile(read)
		if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(first*10+uint64(later/ExpiryLossPatience)), time.Time{}); fresh {
			for _, lost := range report.Losses {
				told = append(told, lost.Sequence)
			}
			e.Confirm(report.Key)
		}
	}
	return told
}

func TestALossIsToldOnceUnlessMoreOfItsSetIsLost(t *testing.T) {
	t.Parallel()
	const lost, behind = 2, 5
	caughtUp := ExpiryProof{From: 1, Through: 40, CaughtUp: true}
	for _, row := range []struct {
		name          string
		behind        bool
		notedFrom     uint64
		before, after func(e *KnownExpiry)
		want          []uint64
	}{
		{name: "alone", notedFrom: 1, want: []uint64{lost}},
		{name: "with a later message lost too", behind: true, notedFrom: 1, want: []uint64{lost, behind}},
		{name: "with a later message that the session answers in time", behind: true, notedFrom: 1, after: func(e *KnownExpiry) {
			e.Answer(ExpiryKey{StreamID: positionStream, Sequence: behind})
			e.Reconcile(positionReadBeforeAYoungFront(lost+1, caughtUp))
		}, want: []uint64{lost}},
		{name: "alone, and shown again before", notedFrom: 1, before: func(e *KnownExpiry) {
			shown := positionMail(lost, 71*time.Hour)
			shown.Shown = &ExpiryDelivery{Created: positionNow.Add(-2 * time.Hour), Number: 7}
			e.Show(shown)
		}, want: []uint64{lost}},
		{name: "alone, and a walker that notes nothing came after it", notedFrom: behind, want: []uint64{lost, lost + 1}},
		{name: "alone, and nothing says since when the walkers note", want: []uint64{lost, lost + 1}},
	} {
		for name, early := range map[string]bool{"the front moves on after the next answer": false, "the front moves on and the session catches up before it": true} {
			t.Run(row.name+", and "+name, func(t *testing.T) {
				t.Parallel()
				var e KnownExpiry
				e.Pass(notedMail(lost, 71*time.Hour))
				if row.behind {
					e.Pass(notedMail(behind, 71*time.Hour))
				}
				if row.before != nil {
					row.before(&e)
				}
				told := hearsThrough(&e, lost+1, row.notedFrom)
				if row.after != nil {
					row.after(&e)
				}
				if early {
					told = append(told, hearsThrough(&e, behind+3, row.notedFrom)...)
					e.Reconcile(positionReadBeforeAYoungFront(behind+3, caughtUp))
					if len(e.Open) > 0 {
						t.Fatalf("UNKNOWN: the session has caught up and the record holds the open sets %+v, want none", e.Open)
					}
				}
				e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40})
				told = append(told, hearsThrough(&e, behind+3, row.notedFrom)...)
				if !slices.Equal(told, row.want) {
					t.Fatalf("the session is told of %v, want %v; the record is %+v", told, row.want, e)
				}
			})
		}
	}
}

func TestALossPastWhatARecordNamesIsStillTold(t *testing.T) {
	t.Parallel()
	const first, named = 2, 2 + ExpiryBehindMost
	var e KnownExpiry
	for sequence := uint64(first); sequence <= named+2; sequence++ {
		e.Pass(notedMail(sequence, 71*time.Hour))
	}
	if len(e.Owed) != 1 || len(e.Owed[0].Behind) != ExpiryBehindMost {
		t.Fatalf("the record owes %+v, want one message with %d behind it", e.Owed, ExpiryBehindMost)
	}
	for sequence := uint64(first); sequence <= named; sequence++ {
		if told := hearsThrough(&e, sequence+1, 1); !slices.Equal(told, []uint64{sequence}) {
			t.Fatalf("once message %d has left the stream the session is told of %v, want that one", sequence, told)
		}
		e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40})
	}
	if told := hearsThrough(&e, named+3, 1); !slices.Equal(told, []uint64{named + 1}) {
		t.Fatalf("once those that the record does not name have left the stream the session is told of %v, want one notice after %d", told, named)
	}
}

func TestAPlaceIsJudgedByTheTimeOfTheMessageAfterIt(t *testing.T) {
	t.Parallel()
	const lost, end, through = 32, 289, 541
	at := positionNow.Add(time.Hour)
	moves := map[string]func(t *testing.T, e *KnownExpiry){
		"a loss moved it": func(t *testing.T, e *KnownExpiry) {
			p := startedProgress(bus.SessionPosition{})
			read := positionRead(lost+2, ExpiryProof{})
			read.Proof = p.Looked(bus.SessionLook{Stream: end}).Prove(p, 0, positionNow.Add(-47*time.Hour))
			e.Reconcile(read.WrittenAt(positionNow))
			if told := hearsThrough(e, lost+2, 0); !slices.Equal(told, []uint64{lost + 1}) {
				t.Fatalf("UNKNOWN: once the front has passed the place the session is told of %v, want what followed %d", told, lost)
			}
		},
		"a saved position moved it": func(_ *testing.T, e *KnownExpiry) {
			e.KeepSettled(ExpirySettled{StreamID: positionStream, FirstSequence: 1, Sequence: end})
			e.Reconcile(positionRead(lost+2, ExpiryProof{}))
		},
	}
	for _, row := range []struct {
		name     string
		first    uint64
		next     time.Time
		caughtUp bool
		place    uint64
		told     []uint64
	}{
		{"the session has caught up", lost + 8, positionNow, true, 0, nil},
		{"older mail can still wait", lost + 8, positionNow, false, through, []uint64{through + 1}},
		{"the next message has left the stream", end + 2, positionNow, true, 0, []uint64{end + 1}},
		{"the next message had a second to live", lost + 8, at.Add(time.Second - positionAge), true, end, []uint64{end + 1}},
		{"nothing says when the next message was stored", lost + 8, time.UnixMilli(0), true, end, []uint64{end + 1}},
	} {
		for how, moved := range moves {
			t.Run(how+", and "+row.name, func(t *testing.T) {
				t.Parallel()
				e := KnownExpiry{Open: openAfter(lost, positionAge)}
				moved(t, &e)
				if len(e.Open) != 1 || e.Open[0].Sequence != end {
					t.Fatalf("UNKNOWN: the record holds the open sets %+v, want one at %d", e.Open, end)
				}
				e.Answer(ExpiryKey{StreamID: positionStream, Sequence: through})
				read := positionRead(row.first, ExpiryProof{From: 1, Through: through, CaughtUp: row.caughtUp, At: at})
				read.Now = at
				read.StoredFrom = func(sequence uint64) int64 {
					if sequence != end+1 {
						t.Errorf("the rule asks when the message at %d was stored, want the one after the place at %d", sequence, end)
					}
					return row.next.UnixMilli()
				}
				e.Reconcile(read)
				if open := len(e.Open) == 1; open != (row.place > 0) || open && e.Open[0].Sequence != row.place {
					t.Errorf("by a position at %d the record holds the open sets %+v, want the place %d (0: none)", through, e.Open, row.place)
				}
				if told := hearsThrough(&e, through+60, 0); !slices.Equal(told, row.told) {
					t.Fatalf("once the front has passed all of these the session is told of %v, want %v", told, row.told)
				}
			})
		}
	}
}

func TestANoticeThatLeavesOutHiddenMailLeavesItToBeTold(t *testing.T) {
	t.Parallel()
	began := positionNow.Add(-time.Hour)
	hidden := positionMail(3, 50*time.Hour)
	hidden.AccessFacts = ExpiryAccessFacts{Projects: []string{"HIDDEN"}}
	e := KnownExpiry{Lost: []ExpiryCandidate{positionMail(2, 60*time.Hour)}, Owed: []ExpiryCandidate{hidden}}
	told, _ := e.Report(func(facts ExpiryAccessFacts) bool { return !facts.Equal(hidden.AccessFacts) }, ExpiryReportKey(1), began)
	if told == nil {
		t.Fatal("UNKNOWN: the loss that the session may read is not told")
	}
	e.Confirm(told.Key)
	e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40})
	e.Reconcile(positionRead(1, ExpiryProof{Began: began, From: 5, Through: 6, CaughtUp: true}))
	report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2), began)
	if report == nil || !slices.Equal(report.Losses, []ExpiryKey{hidden.Key()}) {
		t.Fatalf("once the session may read it, the message that its first notice left out is told by %+v, want a report of it; the record is %+v", report, e)
	}
}

func TestOneNoticeEndsWhatLiesBeforeTheConsumersStart(t *testing.T) {
	t.Parallel()
	began := positionNow.Add(-time.Hour)
	caughtUp := ExpiryProof{Began: began, From: 5, Through: 6, CaughtUp: true}
	behind := caughtUp
	behind.CaughtUp = false
	for _, row := range []struct {
		name    string
		under   time.Time
		proof   ExpiryProof
		notices int
		waits   int
	}{
		{"never told", time.Time{}, caughtUp, 1, 1},
		{"told a second before the consumer was made", began.Add(-time.Second), caughtUp, 1, 1},
		{"told since the consumer was made", began, caughtUp, 0, 1},
		{"the session has not caught up", began, behind, 3, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			other := positionMail(3, 50*time.Hour)
			other.AccessFacts = ExpiryAccessFacts{Projects: []string{"OTHER"}}
			e := KnownExpiry{
				Open: openAfter(1, 70*time.Hour),
				Owed: []ExpiryCandidate{positionMail(2, 60*time.Hour), other, positionMail(8, 49*time.Hour)},
				Lost: []ExpiryCandidate{{StreamID: AfterKeyStream(positionStream), Sequence: 1}},

				ToldUnder: row.under,
			}
			notices := 0
			for first := uint64(1); first <= 6; first++ {
				e.Reconcile(positionRead(first, row.proof))
				if first == 1 && len(e.Owed) != row.waits {
					t.Fatalf("the record still owes %+v, want %d messages", e.Owed, row.waits)
				}
				if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(first), time.Time{}); fresh {
					notices++
					e.Confirm(report.Key)
				}
				e.Answer(ExpiryKey{StreamID: positionStream, Sequence: 40})
			}
			if notices != row.notices {
				t.Fatalf("while the front passes the consumer's start the session hears of %d losses, want %d; the record is %+v", notices, row.notices, e)
			}
			if len(e.Owed) != 1 || e.Owed[0].Sequence != 8 {
				t.Fatalf("the record owes %+v, want the message after the consumer's start", e.Owed)
			}
		})
	}
}

func TestALaterLossHasNoKeyThatTheSessionHasConfirmed(t *testing.T) {
	t.Parallel()
	front := func(sequence uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: sequence}
	}
	for _, row := range []struct {
		name  string
		start func(t *testing.T) *KnownExpiry
	}{
		{"the session confirmed the front gap of a frame whose report the record never got", func(t *testing.T) *KnownExpiry {
			e := &KnownExpiry{StreamID: positionStream}
			e.Notice(front(5))
			told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
			if told == nil {
				t.Fatal("UNKNOWN: the first front gap is not told")
			}
			e.Confirm(told.Key)
			e.Notice(front(9))
			if waits, _ := e.Report(anyExpiryAccess, ExpiryReportKey(2), time.Time{}); waits != nil {
				t.Fatalf("UNKNOWN: the second front gap is told at once: %+v", waits)
			}
			e.Confirm(front(9))
			return e
		}},
		{"the session confirmed the front gap before its record was replaced unread", func(t *testing.T) *KnownExpiry {
			e := (&KnownExpiry{StreamID: positionStream}).replacedUnread(3)
			told, _ := e.Report(anyExpiryAccess, ExpiryReportKey(4), time.Time{})
			if told == nil {
				t.Fatal("UNKNOWN: the replaced record is not told")
			}
			e.Confirm(told.Key)
			e.Notice(front(9))
			if waits, _ := e.Report(anyExpiryAccess, ExpiryReportKey(5), time.Time{}); waits != nil {
				t.Fatalf("UNKNOWN: the front gap is told at once: %+v", waits)
			}
			return e
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := row.start(t)
			e.Answer(ExpiryKey{})
			e.Lose(positionMail(11, positionAge))
			report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7), time.Time{})
			if report == nil || !fresh || !slices.Contains(report.Losses, positionMail(11, positionAge).Key()) {
				t.Fatalf("UNKNOWN: the later loss of 11 is told by %+v (new: %t)", report, fresh)
			}
			if report.Key == front(9) {
				t.Errorf("the later loss of 11 is told under %+v, which the session has confirmed: its client shows nothing, and its next confirmation clears the loss", report.Key)
			}
		})
	}
}

func TestAFrameStandsForItsGapAloneWhereTheRecordWasReplacedUnread(t *testing.T) {
	t.Parallel()
	gone := ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: 9}
	e := (&KnownExpiry{StreamID: positionStream}).replacedUnread(3)
	e.Lose(positionMail(4, positionAge))
	e.ReportFront(anyExpiryAccess, gone, false, time.Time{})
	if report, fresh := e.Report(anyExpiryAccess, ExpiryReportKey(7), time.Time{}); report == nil || fresh || report.Key != gone {
		t.Fatalf("beside the frame that carries the front gap the session is told %+v (new: %t), want the notice under %+v", report, fresh, gone)
	}
	e.Confirm(gone)
	report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(8), time.Time{})
	if report == nil || report.Key == gone || !slices.Equal(report.Notices, []ExpiryKey{{StreamID: DamagedRecordStream, Sequence: 3}}) || len(report.Losses) != 1 {
		t.Fatalf("the session can have seen the front gap before its record was replaced, and is then told %+v, want the replaced record and the loss under another key", report)
	}
}

func TestAFrameOnAReplacedRecordWithAnOlderConfirmationStandsForItsGapAlone(t *testing.T) {
	t.Parallel()
	front := func(sequence uint64) ExpiryKey {
		return ExpiryKey{StreamID: FrontKeyStream(positionStream), Sequence: sequence}
	}
	copied := &KnownExpiry{StreamID: positionStream}
	copied.Notice(front(5))
	told, _ := copied.Report(anyExpiryAccess, ExpiryReportKey(1), time.Time{})
	if told == nil {
		t.Fatal("UNKNOWN: the first front gap is not told")
	}
	copied.Confirm(told.Key)
	if at := copied.ConfirmedPosition(positionStream); at != 5 {
		t.Fatalf("UNKNOWN: the listener's copy has the confirmed front %d, want 5", at)
	}
	e := copied.replacedUnread(3)
	e.ReportFront(anyExpiryAccess, front(9), false, time.Time{})
	e.Confirm(front(9))
	report, _ := e.Report(anyExpiryAccess, ExpiryReportKey(8), time.Time{})
	if report == nil || !slices.Contains(report.Notices, ExpiryKey{StreamID: DamagedRecordStream, Sequence: 3}) {
		t.Fatalf("the session confirmed the front gap of 9 before its record was replaced, its client showed nothing for the frame, and it is then told %+v, want the replaced record; the record is %+v", report, e)
	}
}
