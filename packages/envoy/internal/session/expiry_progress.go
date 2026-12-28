package session

import (
	"math"
	"time"
)

// ExpiryFrontMargin is how long a message must still have to live, on the clock of the server that leads the
// consumer, before a position of that consumer speaks for it. Each server removes a message on its own clock, and a
// consumer whose leader changed can have passed a message that the stream's leader still holds.
const ExpiryFrontMargin = 5 * time.Second

// ExpiryPosition is what the leader of a session's consumer answered at At, on its own clock: its last delivery, by
// the stream's sequence and by its own number, and its floor by both. The stream sequence of the last delivery also
// moves past mail that is not the session's, on a consumer with several copies.
type ExpiryPosition struct {
	Stream        uint64
	Consumer      uint64
	Floor         uint64
	FloorConsumer uint64
	At            time.Time
}

// ExpiryProof says that the session has answered each message from From through Through that was handed to it.
// Whether one left the stream before it was handed out is for the reader of the proof to judge, by At and by the time
// that the first message in doubt was stored. No message after Through was stored before StoredAt, where that is not
// zero. CaughtUp says that no old mail waits at the server or in the relay.
type ExpiryProof struct {
	From     uint64
	Through  uint64
	StoredAt int64
	At       time.Time
	CaughtUp bool
}

// ExpiryProgress is what one relay has taken from a session's consumer and not seen answered. It keeps young messages
// too, since they grow old while they wait. Each delivery with a number through through was taken by this relay or is
// behind the consumer's floor; ahead are those taken after one that is still missing.
type ExpiryProgress struct {
	from       uint64
	through    uint64
	ahead      map[uint64]struct{}
	last       uint64
	lastAt     int64
	unanswered map[uint64]ExpiryCandidate
}

// Start begins at the consumer's position. The deliveries between its floor and its last one are an earlier relay's:
// one that does not come again was answered, or it expired, and only the floor tells that it is over. The floor speaks
// for the messages from from on, since a consumer says nothing of mail before its own start.
func (p *ExpiryProgress) Start(from uint64, position ExpiryPosition) {
	*p = ExpiryProgress{from: from, through: position.FloorConsumer}
}

// Take keeps a message from its delivery on. A relay that puts messages back in the stream's order takes their
// deliveries out of the order of their numbers.
func (p *ExpiryProgress) Take(message ExpiryCandidate, delivery uint64) {
	if delivery > p.through {
		if p.ahead == nil {
			p.ahead = map[uint64]struct{}{}
		}
		p.ahead[delivery] = struct{}{}
		p.join()
	}
	if message.Sequence > p.last {
		p.last, p.lastAt = message.Sequence, message.StoredAt
	}
	if p.unanswered == nil {
		p.unanswered = map[uint64]ExpiryCandidate{}
	}
	p.unanswered[message.Sequence] = message
}

func (p *ExpiryProgress) join() {
	for {
		if _, taken := p.ahead[p.through+1]; !taken {
			return
		}
		p.through++
		delete(p.ahead, p.through)
	}
}

// Answer lets go of a message that the session has answered, or that the listener has settled for it, and returns it
// where it waited.
func (p *ExpiryProgress) Answer(sequence uint64) (message ExpiryCandidate, waited bool) {
	message, waited = p.unanswered[sequence]
	delete(p.unanswered, sequence)
	return message, waited
}

// Lose lets go of the messages before first, which have left the stream.
func (p *ExpiryProgress) Lose(first uint64) {
	for sequence := range p.unanswered {
		if sequence < first {
			delete(p.unanswered, sequence)
		}
	}
}

// Unanswered is each message that waits for its answer and was stored at old or before.
func (p *ExpiryProgress) Unanswered(old time.Time) []ExpiryCandidate {
	var waiting []ExpiryCandidate
	for _, message := range p.unanswered {
		if message.StoredAt <= old.UnixMilli() {
			waiting = append(waiting, message)
		}
	}
	return waiting
}

// Judge is what position proves together with the deliveries that the relay has taken. Each message after young was
// stored after old. The proof ends at the position's last delivery, since a message can leave the stream between the
// position and a later one, and at the server's floor while a delivery through that position is missing.
func (p *ExpiryProgress) Judge(position ExpiryPosition, young uint64, old time.Time) ExpiryProof {
	if position.FloorConsumer > p.through {
		p.through = position.FloorConsumer
		for delivery := range p.ahead {
			if delivery <= p.through {
				delete(p.ahead, delivery)
			}
		}
		p.join()
	}
	first := ExpiryCandidate{Sequence: math.MaxUint64}
	waits := false
	for sequence, message := range p.unanswered {
		if sequence < first.Sequence {
			first = message
		}
		waits = waits || message.StoredAt <= old.UnixMilli()
	}
	proof := ExpiryProof{From: p.from, Through: position.Floor, At: position.At}
	if p.through >= position.Consumer {
		proof.Through = max(proof.Through, position.Stream)
		proof.CaughtUp = !waits && young > 0 && position.Stream >= young
		if p.last <= position.Stream {
			proof.StoredAt = p.lastAt
			proof.CaughtUp = proof.CaughtUp || !waits && p.lastAt > old.UnixMilli()
		}
	}
	if first.Sequence <= proof.Through+1 {
		proof.Through, proof.StoredAt = first.Sequence-1, first.StoredAt
	}
	return proof
}
