package oldlog

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const followed = "notifications.team.build"

func (l *memoryLog) First(context.Context) (string, uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return "log", max(l.first, 1), nil
}

func (l *memoryLog) Message(_ context.Context, seq uint64) (route.Message, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq == l.gone {
		return route.Message{}, nats.ErrMsgNotFound
	}
	return l.messages[seq-1], nil
}

func (l *memoryLog) Search(session string, below uint64) func(context.Context, uint64) (uint64, uint64, error) {
	return func(_ context.Context, from uint64) (uint64, uint64, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for seq := from; seq < below; seq++ {
			if l.messages[seq-1].Subject != contracts.AgentTopicPrefix+session {
				continue
			}
			if l.searches {
				return seq, seq - from, nil
			}
			return seq, 0, nil
		}
		return 0, 0, nil
	}
}

func (l *memoryLog) publish(subject string) uint64 {
	return l.add(subject, nil, mailBody(l.t, subject, fmt.Sprintf("topic-%d", len(l.messages)+1)))
}

func (l *memoryLog) fill(through uint64) {
	l.t.Helper()
	for uint64(len(l.messages)) < through {
		l.add("notifications.slack.filler", nil, nil)
	}
}

// waitedFrom is the mark of a new session whose first waiting message stands at first.
func (l *memoryLog) waitedFrom(first, listSeq uint64) native.FanoutBehind {
	mark := l.markAt(first, listSeq, native.FanoutBehindMailWaited)
	mark.ListCountFrom, mark.NewSession = first, &native.FanoutNewSession{}
	return mark
}

func (s *memorySlice) reach(seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applied = seq
}

func TestANewSessionGetsItsOwnMailAloneFromBeforeItsFirstList(t *testing.T) {
	r := newPassRig(t, Config{})
	session, other := sessionOf(0, 0), sessionOf(0, 1)
	waited := r.log.mail(session)
	r.log.mail(other)
	r.log.publish(followed)
	waitedToo := r.log.mail(session)
	listed := r.log.list(session, followed)
	follows, last := r.log.publish(followed), r.log.mail(session)
	r.slice.applied = last
	r.join(session, r.log.waitedFrom(waited, listed), 1)
	r.run()
	r.until("the new session to be live", r.isLive(session))
	if got, want := r.slice.seqs(session), []uint64{waited, waitedToo, follows, last}; !slices.Equal(got, want) {
		t.Errorf("the new session was handed the messages %v, want %v: its own from before its list at %d, and the topic's from that list on", got, want, listed)
	}
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	if want := []uint64{listed + 1}; !slices.Equal(r.log.opened, want) {
		t.Errorf("the old log was read from %v on, want %v, behind the session's first list", r.log.opened, want)
	}
}

func TestNewSessionsAreServedBesideALongPassThatGetsOn(t *testing.T) {
	const filled = 400
	r := newPassRig(t, Config{JoinDistance: 10, BlockBytes: 1 << 10})
	long := sessionOf(0, 0)
	listed := r.log.list(long)
	owed := []uint64{r.log.mail(long)}
	r.log.fill(filled)
	owed = append(owed, r.log.mail(long))
	r.slice.reach(owed[1])
	r.join(long, r.log.markAt(owed[0], listed, native.FanoutBehindCopiesInLine), 1)
	r.run()
	r.until("the long pass to begin", func() bool { return len(r.slice.seqs(long)) > 0 })
	read := uint64(0)
	for n := 1; n <= 3; n++ {
		session := sessionOf(0, n)
		waited := r.log.mail(session)
		list := r.log.list(session)
		r.slice.reach(list)
		r.join(session, r.log.waitedFrom(waited, list), 1)
		testwait.Eventually(t, "the new session to be live", func() bool {
			if !r.isLive(session)() {
				advance(r.clock)
				return false
			}
			return true
		})
		if r.slice.liveFrom(long) != 0 {
			t.Fatalf("the new session %d waited for the end of a pass over %d messages", n, filled)
		}
		before := read
		for _, seq := range r.slice.readBefore() {
			if seq <= filled {
				read = max(read, seq)
			}
		}
		if read == before {
			t.Fatalf("while new session %d was served, the long pass stood still at message %d", n, read)
		}
	}
	r.until("the long pass to end", r.isLive(long))
	if got := r.slice.seqs(long); !slices.Equal(got, owed) {
		t.Errorf("the session of the long pass was handed %v, want %v", got, owed)
	}
}

func TestOwnMailOfANewSessionThatEndsBeforeItsTurnIsLost(t *testing.T) {
	for what, c := range map[string]struct {
		ends func(l *memoryLog, second uint64)
		took int
		last int
	}{
		"the log begins above it":    {func(l *memoryLog, second uint64) { l.first = second + 1 }, 0, 1},
		"it alone is not there":      {func(l *memoryLog, second uint64) { l.gone = second }, 1, 1},
		"the log begins at the next": {func(l *memoryLog, second uint64) { l.first = second }, 0, 0},
	} {
		t.Run(what, func(t *testing.T) {
			r := newPassRig(t, Config{})
			session := sessionOf(0, 0)
			mail := []uint64{r.log.mail(session), r.log.mail(session)}
			listed := r.log.list(session)
			r.slice.applied = listed
			c.ends(r.log, mail[1])
			r.join(session, r.log.waitedFrom(mail[0], listed), 1)
			r.run()
			lost := testwait.Receive(t, "the lost mail to be told", r.lost)
			want := lostRange{session: session, turn: 1, first: mail[c.took], last: mail[c.last]}
			if lost != want {
				t.Errorf("lost %+v, want %+v", lost, want)
			}
			if got := r.slice.seqs(session); !slices.Equal(got, mail[:c.took]) {
				t.Errorf("before that the session was handed %v, want %v", got, mail[:c.took])
			}
		})
	}
}

func TestOwnMailOfANewSessionPaysForTheBlocksThatItTakes(t *testing.T) {
	for _, c := range []struct {
		name     string
		searches bool
		blocks   uint64
	}{{"found by the index", false, 2}, {"searched for", true, 4}} {
		t.Run(c.name, func(t *testing.T) {
			r := newPassRig(t, Config{})
			r.log.searches = c.searches
			session := sessionOf(0, 0)
			mail := []uint64{r.log.mail(session), r.log.mail(session)}
			r.log.fill(2*blockMessages + 10)
			mail = append(mail, r.log.mail(session))
			r.log.fill(3 * blockMessages)
			mail = append(mail, r.log.mail(session))
			listed := r.log.list(session)
			r.slice.applied = listed
			r.join(session, r.log.waitedFrom(mail[0], listed), 1)
			r.run()
			r.until("the new session to be live", r.isLive(session))
			if got := r.slice.seqs(session); !slices.Equal(got, mail) {
				t.Errorf("the session was handed %v, want %v", got, mail)
			}
			if got := r.Values().Blocks; got != c.blocks {
				t.Errorf("its mail cost %d old blocks, want %d", got, c.blocks)
			}
		})
	}
}
