package session

import (
	"testing"
	"time"
)

var expiryProgressNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

const expiryProgressYoung = 200

func takenMail(sequence uint64, age time.Duration) ExpiryCandidate {
	return ExpiryCandidate{StreamID: "s", Sequence: sequence, StoredAt: expiryProgressNow.Add(-age).UnixMilli()}
}

func judgeProgress(p *ExpiryProgress, at ExpiryPosition, later time.Duration) ExpiryProof {
	at.At = expiryProgressNow.Add(later)
	return p.Judge(at, expiryProgressYoung, expiryProgressNow.Add(later-47*time.Hour))
}

func TestARelayKeepsAMessageThatItTookYoung(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{})
	p.Take(takenMail(1, 47*time.Hour+30*time.Minute), 1)
	p.Take(takenMail(2, 46*time.Hour+30*time.Minute), 2)
	p.Answer(1)
	got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 2, Floor: 1, FloorConsumer: 1}, 2*time.Hour)
	if got.CaughtUp || got.Through != 1 {
		t.Fatalf("message 2 is old by now and not answered, and the proof is %+v, want it to end at 1 and not caught up", got)
	}
	old := p.Unanswered(expiryProgressNow.Add(-45 * time.Hour))
	if len(old) != 1 || old[0].Sequence != 2 {
		t.Fatalf("the relay names the old messages %+v as unanswered, want message 2", old)
	}
}

func TestAPositionProvesThatASessionHasCaughtUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		at   ExpiryPosition
		want bool
	}{
		{"a message is on its way", ExpiryPosition{Stream: 300, Consumer: 2, Floor: 1, FloorConsumer: 1}, false},
		{"the stored position is still at the last delivery", ExpiryPosition{Stream: 1, Consumer: 1, Floor: 1, FloorConsumer: 1}, false},
		{"the position has passed all old mail", ExpiryPosition{Stream: 300, Consumer: 1, Floor: 300, FloorConsumer: 1}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var p ExpiryProgress
			p.Start(1, ExpiryPosition{})
			p.Take(takenMail(1, 49*time.Hour), 1)
			p.Answer(1)
			if got := judgeProgress(&p, row.at, 0); got.CaughtUp != row.want {
				t.Fatalf("caught up %t, want %t (%+v)", got.CaughtUp, row.want, got)
			}
		})
	}
}

func TestAYoungMessageProvesThatNoOldOneWaits(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{})
	p.Take(takenMail(1, 60*time.Hour), 1)
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(1)
	got := judgeProgress(&p, ExpiryPosition{Stream: 9, Consumer: 2, Floor: 1, FloorConsumer: 1}, 0)
	if !got.CaughtUp || got.Through != 8 {
		t.Fatalf("a young message came after all old ones, and the proof is %+v, want it to end at 8 and caught up", got)
	}
}

func TestADeliveryAfterThePositionIsNotProvenByIt(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{Stream: 4, Consumer: 1, Floor: 4, FloorConsumer: 1})
	early := ExpiryPosition{Stream: 4, Consumer: 1, Floor: 4, FloorConsumer: 1}
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(9)
	if got := judgeProgress(&p, early, 0); got.CaughtUp || got.Through != 4 {
		t.Fatalf("message 9 came after the position was answered, and the proof is %+v, want it to end at 4: another message can have expired while the server searched", got)
	}
}

func TestAPlaceStopsBeforeTheFirstUnansweredMessage(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{})
	for i := uint64(1); i <= 100; i++ {
		p.Take(takenMail(i, 60*time.Hour), i)
	}
	for i := uint64(100); i > 1; i-- {
		p.Answer(i)
	}
	past := ExpiryPosition{Stream: 300, Consumer: 100, Floor: 300, FloorConsumer: 100}
	if got := judgeProgress(&p, past, 0); got.Through != 0 || got.CaughtUp {
		t.Fatalf("message 1 is not answered, and the proof is %+v, want it to end before 1 whatever the server's floor says", got)
	}
	p.Answer(1)
	if got := judgeProgress(&p, past, 0); got.Through != 300 || !got.CaughtUp {
		t.Fatalf("all is answered, and the proof is %+v, want it to end at 300 and caught up", got)
	}
}

func TestADeliveryOfAnEarlierRelayIsNotPassed(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{Stream: 5, Consumer: 1})
	p.Take(takenMail(9, time.Hour), 2)
	p.Answer(9)
	if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 2}, 0); got.CaughtUp || got.Through != 0 {
		t.Fatalf("message 5 was handed to an earlier relay and waits for its answer, and the proof is %+v, want none", got)
	}
	p.Take(takenMail(5, 60*time.Hour), 3)
	p.Answer(5)
	if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 3, Floor: 300, FloorConsumer: 3}, 0); !got.CaughtUp || got.Through != 300 {
		t.Fatalf("message 5 came again and is answered, and the proof is %+v, want it to end at 300 and caught up", got)
	}
}

func TestAHoleInTheDeliveryNumbersEndsAtTheStoredFloor(t *testing.T) {
	t.Parallel()
	var p ExpiryProgress
	p.Start(1, ExpiryPosition{})
	p.Take(takenMail(5, 60*time.Hour), 2)
	p.Answer(5)
	if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 2}, 0); got.CaughtUp || got.Through != 0 {
		t.Fatalf("delivery 1 never came, and the proof is %+v, want none", got)
	}
	if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 2, Floor: 300, FloorConsumer: 2}, 0); !got.CaughtUp || got.Through != 300 {
		t.Fatalf("the stored floor has passed the hole, and the proof is %+v, want it to end at 300 and caught up", got)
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var p ExpiryProgress
			p.Start(1, ExpiryPosition{})
			for i, delivery := range row.taken {
				if i == len(row.taken)-1 {
					if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 3}, 0); got.CaughtUp || got.Through != 0 {
						t.Fatalf("delivery %d is still to come, and the proof is %+v, want none", delivery, got)
					}
				}
				p.Take(takenMail(row.mail[i], 60*time.Hour), delivery)
			}
			for _, sequence := range row.mail {
				p.Answer(sequence)
			}
			if got := judgeProgress(&p, ExpiryPosition{Stream: 300, Consumer: 3}, 0); !got.CaughtUp || got.Through != 300 {
				t.Fatalf("each delivery came and is answered, and the proof is %+v, want it to end at 300 and caught up", got)
			}
		})
	}
}
