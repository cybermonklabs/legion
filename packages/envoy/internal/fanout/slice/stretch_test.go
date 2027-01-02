package slice

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/notice"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type countedFrom []route.ListEntry

func (c countedFrom) At(context.Context, string, native.FanoutBehind) ([]route.ListEntry, error) {
	return c, nil
}

// The first list of a session that left its old path at message 50 stands at 52, and message 51 is somebody else's.
func TestAListIsNotLookedForAtTheNumberFromWhichItCounts(t *testing.T) {
	log, write := look.Identity{Stream: "log"}, strings.Repeat("e", 32)
	takeover := Takeover{History: countedFrom{{Session: "moved", Kind: route.EntryList, Seq: 51, FirstSeq: 52, OwnSeq: 52, StoredAt: 52, WriteID: write}}}
	for name, read := range map[string]func(*Start) error{
		"the list that a row names": func(s *Start) error { return s.readEarlierLists(t.Context(), Config{}, takeover) },
		"the list to which a handover leads": func(s *Start) error {
			return s.followNamed(t.Context(), Config{}, takeover, route.ListEntry{Kind: route.EntryHandover, Session: "earlier", Seq: 50})
		},
	} {
		start := Start{
			Place: native.FanoutPlace{LogID: log.String(), LogSeq: 50}, Stores: Stores{Log: Store{Ancestry: look.Ancestry{Now: log}}},
			Rows: map[string]Row{"moved": {Row: native.FanoutRow{List: &native.FanoutListEntry{LogID: log.String(), LogSeq: 52, StoredAt: 52, WriteID: write}}}},
		}
		if err := read(&start); err != nil || len(start.Lists) != 1 {
			t.Fatalf("%s: the start reads %v (%v), want one list", name, start.Lists, err)
		}
		for _, m := range start.named() {
			if m.Seq != 52 {
				t.Errorf("%s: the start looks for a list at message %d, want it looked for at 52 alone, where it stands", name, m.Seq)
			}
		}
		c, moved, read := new(core), &session{name: "moved"}, readEntries{of: &start}
		if named := c.accepted(start.Lists[0]); named.LogSeq != 52 || !read.holds("moved", named) {
			t.Errorf("%s: the session's row names a list at message %d, and the start takes that one as read: %t; want 52, or the next start looks for it there, and true", name, named.LogSeq, read.holds("moved", named))
		}
		w := &wakes{c: c, notices: notice.New(nil, notice.Config{Clock: clock.Real()})}
		if w.oweReady(moved, start.Lists[0]); moved.row.ReadyOwed == nil || moved.row.ReadyOwed.LogSeq != 52 {
			t.Errorf("%s: the session is owed the word that it is ready for %+v, want it for the list at message 52", name, moved.row.ReadyOwed)
		}
	}
}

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
