package oldlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusingSlice gives each copy of one session back and joins its mark again at once, as the slice does where the
// session's mailbox refuses.
type refusingSlice struct {
	*memorySlice
	refused string
	mark    native.FanoutBehind
	pass    *Pass
}

func (s *refusingSlice) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	if session != s.refused {
		s.memorySlice.Owed(session, turn, m, copies, done)
		return
	}
	done(errors.New("given back"))
	s.mu.Lock()
	s.turns[session] = turn + 1
	s.mu.Unlock()
	_ = s.pass.Join(session, s.mark, turn+1)
}

func TestASessionWhoseMailboxRefusesLeavesATurnToTheOthers(t *testing.T) {
	r := newPassRig(t, Config{JoinDistance: 6})
	refused, other, far := sessionOf(0, 0), sessionOf(0, 1), sessionOf(0, 2)
	listed, listedOther := r.log.list(refused), r.log.list(other)
	owed := r.log.mail(refused)
	for range 20 {
		r.log.mail(far)
	}
	owedOther := r.log.mail(other)
	r.slice.applied = owedOther
	slice := &refusingSlice{memorySlice: r.slice, refused: refused, mark: r.log.markAt(owed, listed, native.FanoutBehindMailboxRefuses), pass: r.Pass}
	r.d.Slice = slice
	r.join(refused, slice.mark, 1)
	r.join(other, r.log.markAt(owedOther, listedOther, native.FanoutBehindCopiesInLine), 1)
	r.run()
	r.until("the session that nothing refuses to be live", r.isLive(other))
}

func TestEndedMailIsToldAlsoWhereAPredecessorsListIsUnreadable(t *testing.T) {
	r := newPassRig(t, Config{})
	session, other := sessionOf(0, 0), sessionOf(0, 1)
	listed, mail := r.exchange(session, other, 3)
	first := mail[session][0]
	r.log.hole = &logread.Hole{First: 1, Last: first}
	r.d.History = unreadHistory{fixtureHistory: r.history, names: []string{session}}
	r.d.StoredAt = func(_ context.Context, seq uint64) (time.Time, error) {
		if seq <= first {
			return time.Time{}, nats.ErrMsgNotFound
		}
		return r.log.storedAt(seq), nil
	}
	r.join(session, r.log.markAt(first, listed[0], native.FanoutBehindMailWaited), 1)
	r.run()
	var lost lostRange
	r.until("the ended mail to be told", func() bool {
		select {
		case lost = <-r.lost:
			return true
		default:
			return false
		}
	})
	if want := (lostRange{session: session, turn: 1, first: first, last: first}); lost != want {
		t.Fatalf("lost %+v, want %+v", lost, want)
	}
}
