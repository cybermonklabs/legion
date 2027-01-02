package slice

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OwnMail finds and reads, at the log's leader, the mail that waited on a new session's own names. The comparison
// before the session's first copy searches for it first, and the old-log pass then reads what that one found, since a
// search holds up every write to the log while it lasts.
type OwnMail struct {
	js jetstream.JetStream

	mu    sync.Mutex
	found map[string][]uint64
}

// OwnMail is what the slice's old-log pass reads new sessions' own mail by.
func (r *Runner) OwnMail() *OwnMail { return r.own }

// First is the identity of the log's stream, and its first number.
func (o *OwnMail) First(ctx context.Context) (stream string, first uint64, err error) {
	log, err := logread.ReadInfo(ctx, o.js, bus.Stream)
	return log.LogID, log.First, err
}

// Message reads a message as the log's readers give it, and gives nats.ErrMsgNotFound only where none stands there.
func (o *OwnMail) Message(ctx context.Context, seq uint64) (route.Message, error) {
	return logread.MessageAt(ctx, o.js, bus.Stream, seq)
}

// Search finds the session's own messages below a number. Each call of what it returns gives the number of the first
// one at or above from, and 0 for none, and how many numbers of the log the leader went through for it.
func (o *OwnMail) Search(session string, below uint64) func(ctx context.Context, from uint64) (seq, passed uint64, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	found, known := o.found[session]
	delete(o.found, session)
	if !known {
		names := directNames(session)
		return o.search(below, slices.Concat(names[:]...)).next
	}
	return func(_ context.Context, from uint64) (uint64, uint64, error) {
		if at, _ := slices.BinarySearch(found, from); at < len(found) && found[at] < below {
			return found[at], 0, nil
		}
		return 0, 0, nil
	}
}

func (o *OwnMail) compare(ctx context.Context, session string, mark native.FanoutBehind) (lost bool, first uint64, err error) {
	var total uint64
	for _, name := range mark.NewSession.Counts {
		total += name.Count
	}
	if total <= countedMail {
		var found []uint64
		for i, filters := range directNames(session) {
			name, stand, from := mark.NewSession.Counts[i], uint64(0), mark.LogSeq
			for search := o.search(name.LastSeq+1, filters); stand < name.Count; stand++ {
				seq, _, err := search.next(ctx, from)
				if err != nil {
					return false, 0, err
				}
				if seq == 0 {
					break
				}
				found, from = append(found, seq), seq+1
			}
			lost = lost || stand < name.Count
		}
		slices.Sort(found)
		o.mu.Lock()
		o.found[session] = found
		o.mu.Unlock()
	}
	log, err := storeOf(ctx, o.js, bus.Stream)
	return lost || total > countedMail && log.first > mark.NewSession.LogFirst, log.first, err
}

// noMessage stands above every number of the log.
const noMessage = math.MaxUint64

// search goes through the messages below a number under each full name that the log's index gives for filters. The
// index gives a name's first and newest message, and the leader reads every block between two others, so each name has
// its count.
type search struct {
	js      jetstream.JetStream
	log     *look.StreamLeader
	filters []string
	below   uint64
	listed  bool
	names   []ownName
}

type ownName struct {
	subject            string
	count, first, next uint64
}

func (o *OwnMail) search(below uint64, filters []string) *search {
	return &search{js: o.js, log: look.NewStreamLeader(o.js, bus.Stream), filters: filters, below: below}
}

func (s *search) next(ctx context.Context, from uint64) (seq, passed uint64, err error) {
	if err := s.list(ctx); err != nil {
		return 0, 0, err
	}
	first := uint64(noMessage)
	for i := range s.names {
		went, err := s.find(ctx, &s.names[i], from)
		if err != nil {
			return 0, 0, err
		}
		first, passed = min(first, s.names[i].next), passed+went
	}
	if first >= s.below {
		return 0, passed, nil
	}
	return first, passed, nil
}

func (s *search) list(ctx context.Context) error {
	if s.listed {
		return nil
	}
	stream, err := s.js.Stream(ctx, bus.Stream)
	if err != nil {
		return err
	}
	var names []ownName
	for _, filter := range s.filters {
		answer, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
		if err != nil {
			return err
		}
		if _, err := logread.InfoOf(answer, bus.Stream); err != nil {
			return err
		}
		for subject, count := range answer.State.Subjects {
			names = append(names, ownName{subject: subject, count: count})
		}
	}
	s.names, s.listed = names, true
	return nil
}

func (s *search) find(ctx context.Context, n *ownName, from uint64) (passed uint64, err error) {
	if n.first == 0 {
		first, err := s.at(ctx, n.subject, 1)
		if err != nil {
			return 0, err
		}
		n.first, n.next = first, first
	}
	switch {
	case n.next >= from:
		return 0, nil
	case n.count == 1:
		n.next = noMessage
		return 0, nil
	case n.count == 2:
		newest, err := s.log.Newest(ctx, n.subject)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return 0, err
		}
		if newest.Seq < from {
			n.next = noMessage
			return 0, nil
		}
		if newest.Seq < s.below {
			n.next = newest.Seq
			return 0, nil
		}
	}
	next, err := s.at(ctx, n.subject, from)
	if err != nil {
		return 0, err
	}
	if n.next = next; next != noMessage {
		passed = next - from
	}
	return passed, nil
}

func (s *search) at(ctx context.Context, subject string, from uint64) (uint64, error) {
	next, err := nextOn(ctx, s.log, subject, from)
	if next == 0 {
		next = noMessage
	}
	return next, err
}
