package slice

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// searchLimit is how long a search by name can take, which goes through every block of the log up to the message. The
// server goes on with one that fan-out has given up, so a second one is not sent while the first can still run.
const searchLimit = 5 * time.Minute

// searching holds the one search by name that runs in the process: each keeps one of the few workers busy that the
// server has for all requests of JetStream.
var searching = make(chan struct{}, 1)

// OwnMail reads, for the slice's old-log pass, the mail that waited on a new session's own names.
type OwnMail struct {
	js jetstream.JetStream

	mu      sync.Mutex
	waiting map[string][]uint64
}

// OwnMail is what the slice's old-log pass reads new sessions' own mail by.
func (r *Runner) OwnMail() *OwnMail { return r.own }

// Waiting gives the numbers of the messages that waited for the session, the lowest first.
func (o *OwnMail) Waiting(session string) []uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.waiting[session]
}

func (o *OwnMail) waits(session string, numbers []uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if numbers == nil {
		delete(o.waiting, session)
		return
	}
	o.waiting[session] = numbers
}

// Message reads a message as the log's readers give it, and gives nats.ErrMsgNotFound only where none stands there.
func (o *OwnMail) Message(ctx context.Context, seq uint64) (route.Message, error) {
	return logread.MessageAt(ctx, o.js, bus.Stream, seq)
}

// Stream is the identity of the log's stream.
func (o *OwnMail) Stream(ctx context.Context) (string, error) {
	log, err := logread.ReadInfo(ctx, o.js, bus.Stream)
	return log.LogID, err
}

func directNames(session string) [native.FanoutNewSessionNames][]string {
	return [...][]string{
		{contracts.LegacyAgentSubject(session), contracts.AgentSubject("*", session)},
		{native.DispatchAgentPrefix + "*." + session},
		{native.NoticePrefix + "*." + session},
		{native.GithubMergeStatePrefix + session + ".>"},
		{native.BrokerWakePrefix + session},
	}
}

// ownWaiting are the messages from before the first list, whose number is list, on each of a session's five names, the
// lowest first.
type ownWaiting struct {
	of   [native.FanoutNewSessionNames][]uint64
	list uint64
}

// left is what of stands is still to come from number from on.
func (w *ownWaiting) left(stands native.FanoutNewSession, from uint64) *native.FanoutNewSession {
	for i, numbers := range w.of {
		at, _ := slices.BinarySearch(numbers, from)
		stands.Counts[i].Count = uint64(len(numbers) - at)
		stands.Counts[i].LastSeq = min(stands.Counts[i].LastSeq, w.list-1)
	}
	return &stands
}

// ownSearch finds the messages on a session's own names. It keeps what it has, so that it goes on from there after a
// request without an answer.
type ownSearch struct {
	js      jetstream.JetStream
	session string
	log     *look.StreamLeader
	names   []ownName
}

// ownName is one full name. last is the log's last number when its messages were counted, and next the number from
// which the search goes on.
type ownName struct {
	of            int
	subject       string
	count, last   uint64
	newest, next  uint64
	none, started bool
	found         []uint64
}

func newOwnSearch(js jetstream.JetStream, session string) *ownSearch {
	return &ownSearch{js: js, session: session, log: look.NewStreamLeader(js, bus.Stream)}
}

// count asks the log's index for the messages on each of the five names.
func (w *ownSearch) count(ctx context.Context) (counts native.FanoutNewSession, err error) {
	stream, err := w.js.Stream(ctx, bus.Stream)
	if err != nil {
		return counts, err
	}
	w.names = nil
	for i, filters := range directNames(w.session) {
		name := &counts.Counts[i]
		for _, filter := range filters {
			answer, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
			if err != nil {
				return counts, err
			}
			log, err := logread.InfoOf(answer, bus.Stream)
			if err != nil {
				return counts, err
			}
			for subject, count := range answer.State.Subjects {
				name.Count += count
				w.names = append(w.names, ownName{of: i, subject: subject, count: count, last: log.Last})
			}
			if name.LastSeq == 0 {
				name.LastSeq = log.Last
			}
			name.LastSeq = min(name.LastSeq, log.Last)
			if counts.LogFirst == 0 {
				counts.LogFirst = log.First
			}
		}
	}
	return counts, nil
}

// anyAbove says whether a message on one of the counted names can stand above a number. Where a counted one has ended
// in the meantime, the comparison has to say.
func (w *ownSearch) anyAbove(ctx context.Context, seq uint64) (bool, error) {
	for i := range w.names {
		if err := w.names[i].readNewest(ctx, w.log); err != nil {
			return false, err
		}
		if n := w.names[i]; n.none || n.newest > seq {
			return true, nil
		}
	}
	return false, nil
}

// run finds the messages from a number on that the counts cover.
func (w *ownSearch) run(ctx context.Context, from uint64, counts native.FanoutNewSession) (found [native.FanoutNewSessionNames][]uint64, err error) {
	if w.names == nil {
		if _, err := w.count(ctx); err != nil {
			return found, err
		}
	}
	for i := range w.names {
		n := &w.names[i]
		if !n.started {
			n.started, n.next = true, from
		}
		if err := n.find(ctx, w.log, counts.Counts[n.of].LastSeq); err != nil {
			return found, err
		}
		found[n.of] = append(found[n.of], n.found...)
	}
	for _, numbers := range found {
		slices.Sort(numbers)
	}
	return found, nil
}

func (n *ownName) readNewest(ctx context.Context, log *look.StreamLeader) error {
	if n.none || n.newest != 0 {
		return nil
	}
	m, err := log.Newest(ctx, n.subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		n.none = true
		return nil
	}
	n.newest = m.Seq
	return err
}

// find takes the newest message without a search where it is the only one left. That holds only where none has come
// since the count.
func (n *ownName) find(ctx context.Context, log *look.StreamLeader, last uint64) error {
	if err := n.readNewest(ctx, log); err != nil || n.none {
		return err
	}
	for n.next <= min(n.newest, last) {
		seq := n.newest
		if n.newest > n.last || uint64(len(n.found))+1 < n.count {
			var err error
			if seq, err = nextOwn(ctx, log, n.subject, n.next); err != nil {
				return err
			}
		}
		if seq == 0 {
			n.none = true
			return nil
		}
		if seq <= last {
			n.found = append(n.found, seq)
		}
		n.next = seq + 1
	}
	return nil
}

// nextOwn is the number of the first message on a full name at or above from, and 0 for none.
func nextOwn(ctx context.Context, log *look.StreamLeader, subject string, from uint64) (uint64, error) {
	select {
	case searching <- struct{}{}:
		defer func() { <-searching }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	next, err := log.Within(searchLimit).Next(ctx, subject, from)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, nil
	}
	return next, err
}
