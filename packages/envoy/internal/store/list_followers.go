package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	everySessionList   = native.SessionListPrefix + ">"
	listsInOnePull     = 1000
	listReaderIdle     = time.Minute
	listReaderBeat     = 5 * time.Second
	listReadPause      = time.Second
	listCatchUpBound   = time.Second
	listFollowersCheck = time.Minute
)

// ErrListsBehind says that the index cannot show within its second that it has read each list of the log. So it
// says nothing, where "nobody" could be wrong.
var ErrListsBehind = errors.New("the session lists in the log are not all read yet")

// ListFollowers indexes the newest list of each session. By default it keeps only CI events and
// single pull requests; WithAllListTopics also keeps the other topics and the projects for HTTP callers.
// Like fan-out it takes topics only from an entry that is a list: an end and a handover name none.
type ListFollowers struct {
	client    *bus.Client
	clock     clock.Clock
	logger    *slog.Logger
	allTopics bool

	mu      sync.Mutex
	index   *subjectIndex
	lists   map[string]keptList
	unread  map[string]struct{}
	reading *listReading
	changed chan struct{}
}

type keptList struct {
	place     uint64
	updatedAt int64
	topics    []string
	projects  []string
	decoded   bool
	reading   *listReading
}

// SessionList is the newest list of a session. Decoded is false where that list cannot be decoded.
type SessionList struct {
	Topics   []string
	Projects []string
	Decoded  bool
}

type listReading struct {
	log     logIdentity
	whole   bool
	reached uint64
	again   context.CancelFunc
}

type logIdentity struct {
	id      string
	created int64
}

// ListFollowersOption configures which topics the index keeps.
type ListFollowersOption func(*ListFollowers)

// WithAllListTopics retains every topic of each list, and the projects of its session.
func WithAllListTopics() ListFollowersOption {
	return func(f *ListFollowers) { f.allTopics = true }
}

// OpenListFollowers reads the newest list of each session and then each new one, until ctx ends. It returns
// at once, so the first answers can wait for that reading. After a break, and where the log was replaced or went
// back, it reads them all anew, and then forgets each session whose list the log no longer gave it.
func OpenListFollowers(ctx context.Context, client *bus.Client, clk clock.Clock, logger *slog.Logger, options ...ListFollowersOption) *ListFollowers {
	f := &ListFollowers{
		client: client, clock: clk, logger: logger,
		index: newPerMachineSubjectIndex(), lists: map[string]keptList{}, unread: map[string]struct{}{},
	}
	for _, option := range options {
		option(f)
	}
	go f.follow(ctx)
	go f.check(ctx)
	return f
}

// Follows answers whether a session follows one of subjects. A yes asks nothing and can rest on a list that has
// changed since. Before a no, each list is read that the log held when the question came, and where that takes
// longer than a second the answer is ErrListsBehind. While the newest list of any session cannot be decoded,
// each answer is yes.
func (f *ListFollowers) Follows(ctx context.Context, subjects ...string) (bool, error) {
	if f.anyFollows(subjects) {
		return true, nil
	}
	if _, err := f.catchUp(ctx); err != nil {
		return false, err
	}
	return f.anyFollows(subjects), nil
}

// Following returns each session that follows one of subjects, with the topics that are kept of its list and when
// the log took that list, in the order of the sessions. It first reads each list that the log held when the
// question came, and where that takes longer than a second it returns ErrListsBehind and no session. It leaves out
// a session whose newest list cannot be decoded.
func (f *ListFollowers) Following(ctx context.Context, subjects ...string) ([]Interest, error) {
	return f.sessions(ctx, func(visit func(session string)) { f.match(subjects, visit) })
}

// List is Following for every session of whose list a topic is kept.
func (f *ListFollowers) List(ctx context.Context) ([]Interest, error) {
	return f.sessions(ctx, func(visit func(session string)) {
		for session := range f.lists {
			visit(session)
		}
	})
}

// Lists returns the newest list of each session that has one, and waits as Following does. Only an index
// with WithAllListTopics answers it.
func (f *ListFollowers) Lists(ctx context.Context) (map[string]SessionList, error) {
	if _, err := f.catchUp(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	lists := make(map[string]SessionList, len(f.lists))
	for session, list := range f.lists {
		lists[session] = SessionList{Topics: slices.Clone(list.topics), Projects: list.projects, Decoded: list.decoded}
	}
	return lists, nil
}

// AnyUndecoded says whether the newest list of a session cannot be decoded, so that Following may lack it.
func (f *ListFollowers) AnyUndecoded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unread) > 0
}

func (f *ListFollowers) sessions(ctx context.Context, walk func(visit func(session string))) ([]Interest, error) {
	if _, err := f.catchUp(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var following []Interest
	walk(oncePerKey(func(session string) {
		if list := f.lists[session]; len(list.topics) > 0 {
			following = append(following, Interest{SessionID: session, Topics: slices.Clone(list.topics), UpdatedAt: list.updatedAt})
		}
	}))
	slices.SortFunc(following, func(a, b Interest) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return following, nil
}

func (f *ListFollowers) anyFollows(subjects []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := len(f.unread) > 0
	if !found {
		f.match(subjects, func(string) { found = true })
	}
	return found
}

func (f *ListFollowers) match(subjects []string, visit func(session string)) {
	for _, subject := range subjects {
		if subject != "" {
			f.index.match("", subject, visit)
		}
	}
}

func (f *ListFollowers) follow(ctx context.Context) {
	said := false
	for {
		before := f.reading
		err := f.read(ctx)
		if ctx.Err() != nil {
			return
		}
		begun := f.reading != before
		if begun || !said {
			f.logger.Warn("listener reads the session lists of the log anew", slog.String("error", err.Error()))
		}
		said = !begun
		if f.clock.Sleep(ctx, listReadPause) != nil {
			return
		}
	}
}

func (f *ListFollowers) read(ctx context.Context) error {
	ctx, again := context.WithCancel(ctx)
	defer again()
	log, _, err := f.readLog(ctx)
	if err != nil {
		return err
	}
	js, err := jetstream.New(f.client.Connection())
	if err != nil {
		return err
	}
	consumer, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		FilterSubject: everySessionList, DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy,
		AckPolicy: jetstream.AckNonePolicy, Replicas: 1, MemoryStorage: true, InactiveThreshold: listReaderIdle,
	})
	if err != nil {
		return fmt.Errorf("make a reader of the session lists: %w", err)
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(listsInOnePull), jetstream.PullHeartbeat(listReaderBeat))
	if err != nil {
		return fmt.Errorf("pull the session lists: %w", err)
	}
	defer messages.Stop()
	reading := &listReading{log: log, again: again}
	f.change(func() {
		f.reading = reading
		if consumer.CachedInfo().NumPending == 0 {
			f.complete(reading)
		}
	})
	for due := uint64(1); ; due++ {
		msg, err := messages.Next(jetstream.NextContext(ctx))
		if err != nil {
			return fmt.Errorf("pull the session lists: %w", err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			return fmt.Errorf("read the place of a session list: %w", err)
		}
		if meta.Sequence.Consumer != due {
			return fmt.Errorf("delivery %d of the session lists came in place of %d", meta.Sequence.Consumer, due)
		}
		f.apply(reading, strings.TrimPrefix(msg.Subject(), native.SessionListPrefix), meta, msg.Data())
	}
}

func (f *ListFollowers) reads() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: f.client.APIRequester()}
}

func (f *ListFollowers) readLog(ctx context.Context) (logIdentity, jetstream.StreamState, error) {
	info, err := bus.ReadStreamInfo(ctx, f.reads(), bus.Stream)
	if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
		return logIdentity{}, jetstream.StreamState{}, err
	}
	return logIdentity{info.ID, bus.StreamEpoch(info.Created)}, info.State, nil
}

func (f *ListFollowers) apply(reading *listReading, session string, meta *jetstream.MsgMetadata, body []byte) {
	list, err := listentry.DecodeList(body)
	if err != nil {
		f.logger.Warn("listener cannot decode the newest list of a session, so it takes each CI event as followed",
			slog.String("session_id", session), slog.Uint64("log_seq", meta.Sequence.Stream), slog.String("error", err.Error()))
	}
	kept := keptList{place: meta.Sequence.Stream, updatedAt: meta.Timestamp.UnixMilli(), decoded: err == nil, reading: reading}
	if err == nil && f.allTopics {
		var scope native.CanonicalScope
		kept.decoded = json.Unmarshal(list.Scope, &scope) == nil
		kept.projects = scope.Projects
	}
	if (listentry.Entry{List: list}).Kind() == listentry.OwnList {
		for _, topic := range list.Topics {
			if _, pull := mergestate.NamesPullRequest(topic); f.allTopics || pull || contracts.IsGithubCIKindSubject(topic) {
				kept.topics = append(kept.topics, topic)
			}
		}
	}
	f.change(func() {
		f.forget(session)
		if err != nil {
			f.unread[session] = struct{}{}
		}
		if err != nil || f.allTopics || len(kept.topics) > 0 {
			f.index.set(session, Interest{Topics: kept.topics})
			f.lists[session] = kept
		}
		if meta.NumPending == 0 && !reading.whole {
			f.complete(reading)
		}
		reading.reached = max(reading.reached, meta.Sequence.Stream)
	})
}

func (f *ListFollowers) complete(reading *listReading) {
	reading.whole = true
	for session, list := range f.lists {
		if list.reading != reading {
			f.forget(session)
		}
	}
}

func (f *ListFollowers) forget(session string) {
	f.index.remove(session)
	delete(f.lists, session)
	delete(f.unread, session)
}

func (f *ListFollowers) change(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
}

func (f *ListFollowers) await(ctx context.Context, reached func() bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for !reached() {
		if ctx.Err() != nil {
			return false
		}
		if f.changed == nil {
			f.changed = make(chan struct{})
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		f.mu.Lock()
	}
	return true
}

func (f *ListFollowers) catchUp(ctx context.Context) (first uint64, err error) {
	ctx, cancel := f.clock.WithTimeout(ctx, listCatchUpBound)
	defer cancel()
	var reading *listReading
	var place uint64
	readTo := func(seq uint64) bool {
		return f.await(ctx, func() bool {
			if reading = f.reading; reading == nil || !reading.whole {
				return false
			}
			place = reading.reached
			return place >= seq
		})
	}
	if !readTo(0) {
		return 0, fmt.Errorf("%w: the first reading goes on", ErrListsBehind)
	}
	log, state, err := f.readLog(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: read the last number of the log: %w", ErrListsBehind, err)
	}
	if log != reading.log || state.LastSeq < place {
		reading.again()
		return 0, fmt.Errorf("%w: the log was replaced or went back", ErrListsBehind)
	}
	for place < state.LastSeq {
		next, err := bus.NextValue(ctx, f.reads(), bus.Stream, everySessionList, place+1)
		if errors.Is(err, bus.ErrNoMessage) || next.Seq > state.LastSeq {
			break
		}
		if next.Seq == 0 {
			return 0, fmt.Errorf("%w: ask for the next list: %w", ErrListsBehind, err)
		}
		if !readTo(next.Seq) {
			return 0, fmt.Errorf("%w: one is at %d, and the reader is at %d", ErrListsBehind, next.Seq, place)
		}
	}
	f.change(func() {
		if reading.log == log {
			reading.reached = max(reading.reached, state.LastSeq)
		}
	})
	return state.FirstSeq, nil
}

func (f *ListFollowers) check(ctx context.Context) {
	for f.clock.Sleep(ctx, listFollowersCheck) == nil {
		first, err := f.catchUp(ctx)
		if err != nil {
			continue
		}
		f.change(func() {
			for session, list := range f.lists {
				if list.place < first {
					f.forget(session)
				}
			}
		})
	}
}
