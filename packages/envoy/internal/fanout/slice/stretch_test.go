package slice

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestThePlaceKeepsItsStartUntilItsSumIsConfirmed(t *testing.T) {
	const ms = int64(1e6)
	message := func(seq uint64) look.Known { return look.Known{LogID: "log", Seq: seq, StoredAt: int64(seq) * 10 * ms} }
	found := native.FanoutPlace{LogID: "log", LogSeq: 5, LogAt: message(5).StoredAt, LookSum: sumOf([]look.Known{message(3), message(4), message(5)}, 5), LookSeq: 2, LookAt: message(2).StoredAt}
	placed := func(s *stretch, seq uint64) native.FanoutPlace {
		return s.place(native.FanoutPlace{LogID: "log", LogSeq: seq, LogAt: message(seq).StoredAt})
	}
	t.Run("before-the-reading-reaches-it", func(t *testing.T) {
		s := newStretch(found, look.Range{}, 0)
		s.take(message(3))
		s.take(message(4))
		s.raise(message(4))
		if got := placed(s, 4); got != found {
			t.Fatalf("with message 4 read, the place is %+v, want the one that was found %+v", got, found)
		}
	})
	t.Run("the-same-messages", func(t *testing.T) {
		s := newStretch(found, look.Range{}, 0)
		for seq := uint64(3); seq <= 7; seq++ {
			s.take(message(seq))
		}
		if got := placed(s, 4); got != found {
			t.Fatalf("with its work done through 4, the place is %+v, want it to stay at %+v", got, found)
		}
		s.raise(message(6))
		want := native.FanoutPlace{LogID: "log", LogSeq: 7, LogAt: message(7).StoredAt, LookSum: sumOf([]look.Known{message(7)}, 7), LookSeq: 6, LookAt: message(6).StoredAt}
		if got := placed(s, 7); got != want {
			t.Fatalf("after a look from 6, the place is %+v, want %+v", got, want)
		}
	})
	t.Run("another-message-at-a-number", func(t *testing.T) {
		s := newStretch(found, look.Range{}, 0)
		other := message(4)
		other.StoredAt += ms
		for _, m := range []look.Known{message(3), other, message(5), message(6)} {
			s.take(m)
		}
		s.raise(message(6))
		if got := placed(s, 6); !s.wrong || got != found {
			t.Fatalf("with another message 4, the sum counts as wrong: %t, and the place is %+v, want true and %+v", s.wrong, got, found)
		}
	})
	t.Run("a-number-that-has-ended", func(t *testing.T) {
		s := newStretch(found, look.Range{First: 3, Last: 3}, 0)
		for seq := uint64(4); seq <= 6; seq++ {
			s.take(message(seq))
		}
		if s.raise(message(6)); !s.reached || s.start.Seq != 6 {
			t.Fatalf("with message 3 ended, the sum is compared no more: %t, and the start is at %d, want true and 6", s.reached, s.start.Seq)
		}
	})
}
