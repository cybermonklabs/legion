package session

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var expiryProgressNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

const expiryProgressYoung = 200

func takenMail(sequence uint64, age time.Duration) ExpiryCandidate {
	return ExpiryCandidate{StreamID: "s", Sequence: sequence, StoredAt: expiryProgressNow.Add(-age).UnixMilli()}
}

func startedProgress(at bus.SessionPosition) *ExpiryProgress {
	at.StreamID, at.Created, at.Start = "s", expiryProgressNow.Add(-time.Hour), 1
	return StartExpiryProgress(at, time.Time{}, nil)
}

func judgeProgress(p *ExpiryProgress, at bus.SessionPosition, later time.Duration) ExpiryProof {
	at.StreamID, at.Created, at.At = p.streamID, p.created, expiryProgressNow.Add(later)
	return ExpiryAnswer{Position: at, Relay: p}.Prove(p, expiryProgressYoung, expiryProgressNow.Add(later-47*time.Hour))
}

func TestARelayKeepsAMessageThatItTookYoung(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	p.Take(takenMail(1, 47*time.Hour+30*time.Minute), 1)
	p.Take(takenMail(2, 46*time.Hour+30*time.Minute), 2)
	p.Answer(1)
	got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: 2, Floor: 1, FloorConsumer: 1}, 2*time.Hour)
	if got.CaughtUp || got.Through != 1 {
		t.Fatalf("message 2 is old by now and not answered, and the proof is %+v, want it to end at 1 and not caught up", got)
	}
	old := p.Unanswered(expiryProgressNow.Add(-45*time.Hour), 0)
	if len(old) != 1 || old[0].Sequence != 2 {
		t.Fatalf("the relay names the old messages %+v as unanswered, want message 2", old)
	}
}

func TestMailThatCanHaveBeenHandedOutBefore(t *testing.T) {
	t.Parallel()
	made := expiryProgressNow.Add(-time.Hour)
	for _, row := range []struct {
		name     string
		storedAt time.Time
		mark     ExpiryMark
		want     bool
	}{
		{"stored after its consumer was made", made.Add(time.Millisecond), ExpiryMarkNone, false},
		{"stored as its consumer was made", made, ExpiryMarkNone, true},
		{"stored before its consumer was made", made.Add(-time.Millisecond), ExpiryMarkNone, true},
		{"stored after its consumer was made, and due a mark", made.Add(time.Millisecond), ExpiryMarkDue, true},
		{"stored after its consumer was made, and marked", made.Add(time.Millisecond), ExpiryMarkWritten, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startedProgress(bus.SessionPosition{})
			p.Take(ExpiryCandidate{StreamID: "s", Sequence: 1, StoredAt: row.storedAt.UnixMilli()}, 1)
			p.SetMark(1, row.mark)
			if got := p.HandedOutBefore(1, row.storedAt); got != row.want {
				t.Fatalf("handed out before %t, want %t", got, row.want)
			}
		})
	}
}

func TestAPositionProvesThatASessionHasCaughtUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		at   bus.SessionPosition
		want bool
	}{
		{"a message is on its way", bus.SessionPosition{Stream: 300, Consumer: 2, Floor: 1, FloorConsumer: 1}, false},
		{"the stored position is still at the last delivery", bus.SessionPosition{Stream: 1, Consumer: 1, Floor: 1, FloorConsumer: 1}, false},
		{"the position has passed all old mail", bus.SessionPosition{Stream: 300, Consumer: 1, Floor: 300, FloorConsumer: 1}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startedProgress(bus.SessionPosition{})
			p.Take(takenMail(1, 49*time.Hour), 1)
			p.Answer(1)
			if got := judgeProgress(p, row.at, 0); got.CaughtUp != row.want {
				t.Fatalf("caught up %t, want %t (%+v)", got.CaughtUp, row.want, got)
			}
		})
	}
}

func TestAYoungMessageProvesThatNoOldOneWaits(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	p.Take(takenMail(1, 60*time.Hour), 1)
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(1)
	got := judgeProgress(p, bus.SessionPosition{Stream: 9, Consumer: 2, Floor: 1, FloorConsumer: 1}, 0)
	if !got.CaughtUp || got.Through != 8 {
		t.Fatalf("a young message came after all old ones, and the proof is %+v, want it to end at 8 and caught up", got)
	}
}

func TestADeliveryAfterThePositionIsNotProvenByIt(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{Stream: 4, Consumer: 1, Floor: 4, FloorConsumer: 1})
	early := bus.SessionPosition{Stream: 4, Consumer: 1, Floor: 4, FloorConsumer: 1}
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(9)
	if got := judgeProgress(p, early, 0); got.CaughtUp || got.Through != 4 {
		t.Fatalf("message 9 came after the position was answered, and the proof is %+v, want it to end at 4: another message can have expired while the server searched", got)
	}
}

func TestAPlaceStopsBeforeTheFirstUnansweredMessage(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	for i := uint64(1); i <= 100; i++ {
		p.Take(takenMail(i, 60*time.Hour), i)
	}
	for i := uint64(100); i > 1; i-- {
		p.Answer(i)
	}
	past := bus.SessionPosition{Stream: 300, Consumer: 100, Floor: 300, FloorConsumer: 100}
	if got := judgeProgress(p, past, 0); got.Through != 0 || got.CaughtUp {
		t.Fatalf("message 1 is not answered, and the proof is %+v, want it to end before 1 whatever the server's floor says", got)
	}
	p.Answer(1)
	if got := judgeProgress(p, past, 0); got.Through != 300 || !got.CaughtUp {
		t.Fatalf("all is answered, and the proof is %+v, want it to end at 300 and caught up", got)
	}
}

func TestAMessageThatHasLeftTheStreamHoldsNoPlaceBack(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	p.Take(takenMail(1, 71*time.Hour), 1)
	p.Take(takenMail(2, 60*time.Hour), 2)
	p.Answer(2)
	at := bus.SessionPosition{StreamID: p.streamID, Created: p.created, Stream: 300, Consumer: 2, Floor: 300, FloorConsumer: 2, At: expiryProgressNow}
	for _, row := range []struct {
		name           string
		first, through uint64
		caughtUp       bool
	}{
		{"message 1 waits on the stream", 1, 0, false},
		{"message 1 has left the stream", 2, 300, true},
	} {
		got := ExpiryAnswer{Position: at, Relay: p, First: row.first}.Prove(p, expiryProgressYoung, expiryProgressNow.Add(-47*time.Hour))
		if got.Through != row.through || got.CaughtUp != row.caughtUp {
			t.Errorf("%s, and the proof is %+v, want it to end at %d and caught up %t", row.name, got, row.through, row.caughtUp)
		}
	}
}

func TestAProofThatHasCaughtUpSaysHowYoungLaterMailIs(t *testing.T) {
	t.Parallel()
	old := expiryProgressNow.Add(-47 * time.Hour)
	for _, row := range []struct {
		name     string
		taken    time.Duration
		stream   uint64
		storedAt int64
	}{
		{"past the mark, with no message taken", 0, 300, old.UnixMilli()},
		{"past the mark, after an old message", 60 * time.Hour, 300, old.UnixMilli()},
		{"before the mark, after a young message", 46 * time.Hour, 150, expiryProgressNow.Add(-46 * time.Hour).UnixMilli()},
		{"before the mark, after an old message", 60 * time.Hour, 150, expiryProgressNow.Add(-60 * time.Hour).UnixMilli()},
		{"before the mark, with no message taken", 0, 150, 0},
	} {
		p, look := startedProgress(bus.SessionPosition{}), bus.SessionLook{Stream: row.stream}
		if row.taken > 0 {
			p.Take(takenMail(1, row.taken), 1)
			p.Answer(1)
			look.Consumer = 1
		}
		if got := p.Looked(look).Prove(p, expiryProgressYoung, old); got.Through != row.stream || got.StoredAt != row.storedAt {
			t.Errorf("%s the proof is %+v, want it to end at %d with no later message stored before %d", row.name, got, row.stream, row.storedAt)
		}
	}
}

func TestADeliveryOfAnEarlierRelayIsNotPassed(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{Stream: 5, Consumer: 1})
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(9)
	if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: 2}, 0); got.CaughtUp || got.Through != 0 {
		t.Fatalf("message 5 was handed to an earlier relay and waits for its answer, and the proof is %+v, want none", got)
	}
	p.Take(takenMail(5, 60*time.Hour), 3)
	p.Answer(5)
	if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: 3, Floor: 300, FloorConsumer: 3}, 0); !got.CaughtUp || got.Through != 300 {
		t.Fatalf("message 5 came again and is answered, and the proof is %+v, want it to end at 300 and caught up", got)
	}
}

func TestAHoleInTheDeliveryNumbersEndsAtTheStoredFloor(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	p.Take(takenMail(5, 60*time.Hour), 2)
	p.Answer(5)
	if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: 2}, 0); got.CaughtUp || got.Through != 0 {
		t.Fatalf("delivery 1 never came, and the proof is %+v, want none", got)
	}
	if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: 2, Floor: 300, FloorConsumer: 2}, 0); !got.CaughtUp || got.Through != 300 {
		t.Fatalf("the stored floor has passed the hole, and the proof is %+v, want it to end at 300 and caught up", got)
	}
}

func TestAKeptConsumersMissingDeliveriesKeepNoMarkForEveryLaterMessage(t *testing.T) {
	t.Parallel()
	before := startedProgress(bus.SessionPosition{})
	before.Take(takenMail(1, 60*time.Hour), 1)
	position := bus.SessionPosition{StreamID: before.streamID, Created: before.created, Start: 1, Stream: 1, Consumer: 1}
	p := StartExpiryProgress(position, position.Created, before)
	const last = uint64(16 * bus.SessionConsumerMaxAckPending)
	for delivery := uint64(2); delivery <= last; delivery++ {
		p.Take(takenMail(delivery, time.Hour), delivery)
		p.Answer(delivery)
	}
	if marks := len(p.ahead); marks > 2 {
		t.Errorf("one missing delivery followed by %d answered ones keeps %d marks, want at most two", last-1, marks)
	}
	at := bus.SessionPosition{Stream: last, Consumer: last}
	if got := judgeProgress(p, at, 0); got.Through != 0 || got.CaughtUp {
		t.Fatalf("an earlier relay's delivery is missing, and the proof is %+v, want no mail passed", got)
	}
	p.Take(takenMail(1, 60*time.Hour), last+1)
	at.Consumer++
	at.Floor, at.FloorConsumer = 1, 1
	if got := judgeProgress(p, at, 0); got.Through != 0 || got.CaughtUp {
		t.Fatalf("the missing message came again but is unanswered, and the proof is %+v, want no mail passed", got)
	}
	p.Answer(1)
	if got := judgeProgress(p, at, 0); got.Through != last || !got.CaughtUp {
		t.Fatalf("the missing message is answered and the floor passed its old delivery, and the proof is %+v, want all mail passed", got)
	}
}

func TestARelayKeepsNoMoreRunsOfDeliveriesThanMessagesCanWait(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	const messages = 3 * bus.SessionConsumerMaxAckPending
	for i := uint64(1); i <= messages; i++ {
		p.Take(takenMail(i, 60*time.Hour), 2*i)
		p.Answer(i)
	}
	if runs := len(p.ahead); runs > bus.SessionConsumerMaxAckPending {
		t.Errorf("every other one of %d deliveries is missing, and the relay keeps %d runs of the others, want at most %d", 2*messages, runs, bus.SessionConsumerMaxAckPending)
	}
	for _, row := range []struct {
		name     string
		at       bus.SessionPosition
		through  uint64
		caughtUp bool
	}{
		{"the floor has passed no missing delivery", bus.SessionPosition{Stream: 5, Consumer: 10}, 0, false},
		{"the floor has passed the first five", bus.SessionPosition{Stream: messages, Consumer: 2 * messages, Floor: 5, FloorConsumer: 10}, 5, false},
		{"the floor has passed each of them", bus.SessionPosition{Stream: messages, Consumer: 2 * messages, Floor: messages - 1, FloorConsumer: 2*messages - 1}, messages, true},
	} {
		if got := judgeProgress(p, row.at, 0); got.Through != row.through || got.CaughtUp != row.caughtUp {
			t.Errorf("%s, and the proof is %+v, want it to end at %d and caught up %t", row.name, got, row.through, row.caughtUp)
		}
	}
}

func TestDeliveriesOutOfOrderAreNoHole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		taken []uint64
		mail  []uint64
	}{
		{"messages put back in the stream's order", []uint64{3, 1, 2}, []uint64{1, 2, 3}},
		{"a refused message that comes twice more", []uint64{1, 2, 3}, []uint64{1, 1, 1}},
		{"two runs joined in the middle", []uint64{5, 3, 4, 2, 1}, []uint64{1, 2, 3, 4, 5}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startedProgress(bus.SessionPosition{})
			for i, delivery := range row.taken {
				if i == len(row.taken)-1 {
					if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: uint64(len(row.taken))}, 0); got.CaughtUp || got.Through != 0 {
						t.Fatalf("delivery %d is still to come, and the proof is %+v, want none", delivery, got)
					}
				}
				p.Take(takenMail(row.mail[i], 60*time.Hour), delivery)
			}
			for _, sequence := range row.mail {
				p.Answer(sequence)
			}
			if got := judgeProgress(p, bus.SessionPosition{Stream: 300, Consumer: uint64(len(row.taken))}, 0); !got.CaughtUp || got.Through != 300 {
				t.Fatalf("each delivery came and is answered, and the proof is %+v, want it to end at 300 and caught up", got)
			}
		})
	}
}

func TestAnAnswerProvesNothingOfAnotherRelayOrConsumer(t *testing.T) {
	t.Parallel()
	at := bus.SessionPosition{StreamID: "s", Created: expiryProgressNow.Add(-time.Hour), Start: 1, Stream: 300, Consumer: 2, Floor: 300, FloorConsumer: 2, At: expiryProgressNow}
	other, moved := at, at
	other.Created, moved.StreamID = at.Created.Add(time.Minute), "another"
	relay, later := StartExpiryProgress(at, time.Time{}, nil), StartExpiryProgress(at, time.Time{}, nil)
	for _, row := range []struct {
		name     string
		position bus.SessionPosition
		asked    *ExpiryProgress
		now      *ExpiryProgress
		proves   bool
	}{
		{"the relay that ran when the question went out", at, relay, relay, true},
		{"a relay that has started since", at, relay, later, false},
		{"a relay that has started where none ran", at, nil, later, false},
		{"no relay, where one has ended since", at, relay, nil, false},
		{"no relay, before and after", at, nil, nil, true},
		{"a consumer that was made again", other, relay, relay, false},
		{"a consumer on another stream", moved, relay, relay, false},
	} {
		proof := ExpiryAnswer{Position: row.position, Relay: row.asked}.Prove(row.now, expiryProgressYoung, expiryProgressNow.Add(-47*time.Hour))
		if proves := proof != (ExpiryProof{}); proves != row.proves {
			t.Errorf("%s: the proof is %+v, want one: %t", row.name, proof, row.proves)
		}
	}
}

func TestAMadeAgainConsumersProofBeginsWhereTheOneBeforeItBegan(t *testing.T) {
	t.Parallel()
	first := bus.SessionPosition{StreamID: "s", Created: expiryProgressNow.Add(-time.Hour), Start: 3}
	second := bus.SessionPosition{StreamID: "s", Created: expiryProgressNow, Start: 8}
	held := StartExpiryProgress(first, time.Time{}, nil)
	for _, row := range []struct {
		name  string
		prior time.Time
		held  *ExpiryProgress
		want  uint64
	}{
		{"after the one that this relay had", first.Created, held, 3},
		{"after another one", first.Created.Add(time.Minute), held, 8},
		{"after none that this relay had", first.Created, nil, 8},
	} {
		if got := StartExpiryProgress(second, row.prior, row.held).from; got != row.want {
			t.Errorf("%s: the proof begins at %d, want %d", row.name, got, row.want)
		}
	}
}

func TestAMessagesMarkLastsUntilItIsSettled(t *testing.T) {
	t.Parallel()
	p := startedProgress(bus.SessionPosition{})
	mail := takenMail(1, time.Hour)
	p.Take(mail, 1)
	if p.Mark(1) != ExpiryMarkNone {
		t.Fatal("ordinary mail starts with a mark")
	}
	p.SetMark(1, ExpiryMarkDue)
	p.Take(mail, 2)
	if p.Mark(1) != ExpiryMarkDue {
		t.Fatal("taking a message again after giving it back lost its due mark")
	}
	p.SetMark(1, ExpiryMarkWritten)
	p.Take(mail, 3)
	if p.Mark(1) != ExpiryMarkWritten {
		t.Fatal("taking a message again lost its written mark")
	}
	p.Answer(1)
	p.SetMark(1, ExpiryMarkWritten)
	p.Take(mail, 4)
	if p.Mark(1) != ExpiryMarkNone {
		t.Fatal("settling a message kept its mark for a later delivery")
	}
	p.SetMark(1, ExpiryMarkDue)
	p.Lose(2)
	if p.Mark(1) != ExpiryMarkNone {
		t.Fatal("a message that left the stream kept its mark")
	}
}
