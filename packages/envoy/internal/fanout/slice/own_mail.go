package slice

import (
	"context"
	"errors"
	"fmt"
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

// searchLimit is how long a search by name can take, which goes through every block of the log up to the message.
const searchLimit = 5 * time.Minute

// searching holds the one search by name that runs in the process: each keeps one of the few workers busy that the
// server has for all requests of JetStream.
var searching = make(chan struct{}, 1)

var (
	errSearchUnanswered = errors.New("slice: a search of the log ended without an answer")
	errShortConnection  = errors.New("slice: the connection to the log ends before a search could have its answer")
)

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

// ownSearch finds the messages on a session's own names. It keeps what it has, so that it goes on from there after a
// request without an answer.
type ownSearch struct {
	js      jetstream.JetStream
	session string
	log     *look.StreamLeader
	names   []ownName
	limit   time.Duration
	reach   uint64
	stands  func() time.Duration
	again   bool
}

// topLimit is how many messages of a name are read from the list on before the search begins at the log's start, and
// topReach how far above the list the newest can lie for that. Behind a longer stretch each of these requests could go
// through many blocks.
const (
	topLimit = 100
	topReach = 10_000
)

// ownName is one full name. last is the log's last number when its messages were counted. top are the highest of them, as
// far as they are known without a search, and found those that the search gave, which goes on at next.
type ownName struct {
	of           int
	subject      string
	count, last  uint64
	newest, next uint64
	top, found   []uint64
	done         bool
}

func newOwnSearch(js jetstream.JetStream, session string) *ownSearch {
	return &ownSearch{js: js, session: session, log: look.NewStreamLeader(js, bus.Stream), limit: searchLimit, reach: topReach}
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
				w.names = append(w.names, ownName{of: i, subject: subject, count: count, last: log.Last, next: 1})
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

// reaches says whether a counted message can stand at seq or above it and below the list. Where one has ended since the
// count, the comparison has to say.
func (w *ownSearch) reaches(ctx context.Context, seq, list uint64) (bool, error) {
	for i := range w.names {
		n := &w.names[i]
		if err := w.readTop(ctx, n, list); err != nil {
			return false, err
		}
		if served := n.newest != 0 && n.newest < seq; !served && (n.newest < list || uint64(len(n.top)) < n.count) {
			return true, nil
		}
	}
	return false, nil
}

// run finds the messages that the counts cover and that still stand.
func (w *ownSearch) run(ctx context.Context, counts native.FanoutNewSession, list uint64) (found [native.FanoutNewSessionNames][]uint64, err error) {
	if w.names == nil {
		if _, err := w.count(ctx); err != nil {
			return found, err
		}
	}
	for i := range w.names {
		n := &w.names[i]
		last := counts.Counts[n.of].LastSeq
		if err := w.find(ctx, n, last, list); err != nil {
			return found, err
		}
		found[n.of] = append(found[n.of], slices.DeleteFunc(slices.Concat(n.found, n.top), func(seq uint64) bool { return seq > last })...)
	}
	for _, numbers := range found {
		slices.Sort(numbers)
	}
	return found, nil
}

// readTop reads the newest message from the log's index, and those from the list on one by one. That stretch is short, so
// it waits for no search of another session, and a new session whose mail all came after its list needs none.
func (w *ownSearch) readTop(ctx context.Context, n *ownName, list uint64) error {
	if n.newest != 0 || n.done {
		return nil
	}
	m, err := w.log.Newest(ctx, n.subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		n.done = true
		return nil
	}
	if err != nil {
		return err
	}
	newest := []uint64{m.Seq}
	if m.Seq > n.last {
		newest = nil
	}
	top := newest
	if m.Seq >= list && m.Seq-list <= w.reach && n.count > uint64(len(newest)) {
		top = nil
		for next := list; next <= n.last; {
			if len(top) == topLimit {
				top = newest
				break
			}
			seq, err := w.log.Next(ctx, n.subject, next)
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				return err
			}
			if err != nil || seq > n.last {
				break
			}
			top, next = append(top, seq), seq+1
		}
	}
	n.newest, n.top = m.Seq, top
	return nil
}

func (w *ownSearch) find(ctx context.Context, n *ownName, last, list uint64) error {
	if err := w.readTop(ctx, n, list); err != nil {
		return err
	}
	for !n.done && uint64(len(n.found)+len(n.top)) < n.count {
		seq, err := w.next(ctx, n.subject, n.next)
		if err != nil {
			return err
		}
		if seq == 0 {
			n.top = nil
		}
		if seq == 0 || seq > last || slices.Contains(n.top, seq) {
			n.done = true
			break
		}
		n.found, n.next = append(n.found, seq), seq+1
	}
	return nil
}

// next is the number of the first message on a full name at or above from, and 0 for none. The server goes on with a
// request that fan-out has given up or whose connection has ended, so the process sends no other one until the time of
// that one is over. From then on the session asks only on a connection that outlives the next request.
func (w *ownSearch) next(ctx context.Context, subject string, from uint64) (uint64, error) {
	select {
	case searching <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	over, least := func() { <-searching }, time.Nanosecond
	if w.again {
		least = w.limit
	}
	if w.stands != nil && w.stands() < least {
		over()
		return 0, errShortConnection
	}
	sent := time.Now()
	next, err := w.log.Within(w.limit).Next(ctx, subject, from)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		over()
		return 0, nil
	case isAnswer(err), ctx.Err() != nil:
		over()
		return next, err
	}
	w.again = true
	time.AfterFunc(time.Until(sent.Add(w.limit)), over)
	return 0, fmt.Errorf("%w: %w", errSearchUnanswered, err)
}

// isAnswer says whether a request has ended in the server too.
func isAnswer(err error) bool {
	var answer *jetstream.APIError
	var legacy *nats.APIError
	return err == nil || errors.Is(err, nats.ErrNoResponders) || errors.As(err, &answer) || errors.As(err, &legacy)
}
