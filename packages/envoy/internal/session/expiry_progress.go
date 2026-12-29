package session

import (
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// ExpiryFrontMargin is how long a message must still have to live, on the clock of the server that leads the
// consumer, before a position of that consumer speaks for it. Each server removes a message on its own clock, and a
// consumer whose leader changed can have passed a message that the stream's leader still holds.
const ExpiryFrontMargin = 5 * time.Second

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
	streamID   string
	created    time.Time
	from       uint64
	through    uint64
	ahead      map[uint64]struct{}
	last       uint64
	lastAt     int64
	unanswered map[uint64]ExpiryCandidate
}

// StartExpiryProgress begins at position. The deliveries between its floor and its last one are an earlier relay's: one
// that does not come again was answered, or it expired, and only the floor tells that it is over. The floor speaks for
// the messages from the consumer's own start on, and from held's on where held is of the consumer before, made at prior.
func StartExpiryProgress(position bus.SessionPosition, prior time.Time, held *ExpiryProgress) *ExpiryProgress {
	p := &ExpiryProgress{streamID: position.StreamID, created: position.Created, from: position.Start, through: position.FloorConsumer}
	if held != nil && held.streamID == p.streamID && !prior.IsZero() && held.created.Equal(prior) {
		p.from = min(p.from, held.from)
	}
	return p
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

// ExpiryAnswer is the server's answer to one question about a session's consumer. Relay is what the session's relay here
// had taken when the question went out, and nil where none ran.
type ExpiryAnswer struct {
	Position bus.SessionPosition
	Relay    *ExpiryProgress
}

// Prove is what the answer proves where relay runs now. A relay that has started since the question knows nothing of
// what the one before it was handed, and a consumer that was made again counts its deliveries from 1 again. So in both
// cases the answer proves nothing. Without a relay the answer speaks for itself.
func (a ExpiryAnswer) Prove(relay *ExpiryProgress, young uint64, old time.Time) ExpiryProof {
	if a.Relay != relay {
		return ExpiryProof{}
	}
	if relay == nil {
		relay = StartExpiryProgress(a.Position, time.Time{}, nil)
	}
	if a.Position.StreamID != relay.streamID || !a.Position.Created.Equal(relay.created) {
		return ExpiryProof{}
	}
	return relay.judge(a.Position, young, old)
}

// ProveEach is what position proves alone and with each relay that the listener knew of. No proof passes a message that
// last, the relay that started last, still waits for: the server moves a consumer past a message that was deleted, as if
// it had been acknowledged. An older relay's wait limits its own proof alone, since the session can have answered to a
// later one.
func ProveEach(position bus.SessionPosition, relays []*ExpiryProgress, last *ExpiryProgress, young uint64, old time.Time) []ExpiryProof {
	proofs := []ExpiryProof{ExpiryAnswer{Position: position}.Prove(nil, young, old)}
	for _, relay := range relays {
		proofs = append(proofs, ExpiryAnswer{Position: position, Relay: relay}.Prove(relay, young, old))
	}
	if last != nil && last.streamID == position.StreamID {
		for i, proof := range proofs {
			proofs[i] = last.limit(proof, old)
		}
	}
	return proofs
}

// judge is what position proves together with the deliveries that the relay has taken. Each message after young was
// stored after old. The proof ends at the position's last delivery, since a message can leave the stream between the
// position and a later one, and at the server's floor while a delivery through that position is missing.
func (p *ExpiryProgress) judge(position bus.SessionPosition, young uint64, old time.Time) ExpiryProof {
	if position.FloorConsumer > p.through {
		p.through = position.FloorConsumer
		for delivery := range p.ahead {
			if delivery <= p.through {
				delete(p.ahead, delivery)
			}
		}
		p.join()
	}
	proof := ExpiryProof{From: p.from, Through: position.Floor, At: position.At}
	if p.through >= position.Consumer {
		proof.Through = max(proof.Through, position.Stream)
		proof.CaughtUp = young > 0 && position.Stream >= young
		if p.last <= position.Stream {
			proof.StoredAt = p.lastAt
			proof.CaughtUp = proof.CaughtUp || p.lastAt > old.UnixMilli()
		}
	}
	return p.limit(proof, old)
}

func (p *ExpiryProgress) limit(proof ExpiryProof, old time.Time) ExpiryProof {
	first := ExpiryCandidate{Sequence: math.MaxUint64}
	for sequence, message := range p.unanswered {
		if sequence < first.Sequence {
			first = message
		}
		proof.CaughtUp = proof.CaughtUp && message.StoredAt > old.UnixMilli()
	}
	if first.Sequence <= proof.Through+1 {
		proof.Through, proof.StoredAt = first.Sequence-1, first.StoredAt
	}
	return proof
}
