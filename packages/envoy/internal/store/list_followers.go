package store

import (
	"cmp"
	"context"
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
	everySessionList = native.SessionListPrefix + ">"
	listsInOnePull   = 1000
	listReaderIdle   = time.Minute
	listReaderBeat   = 5 * time.Second
	listReadPause    = time.Second
	listCatchUpBound = time.Second
	listComparePause = time.Minute
)

// ErrListsBehind says that the index cannot show within its second that it holds the newest list of the log. So
// it says nothing, where "nobody" could be wrong.
var ErrListsBehind = errors.New("the session lists in the log are not all read yet")

var (
	errListReaderBehind = fmt.Errorf("%w: the reader has not brought the newest one", ErrListsBehind)
	errNewestListUnread = fmt.Errorf("%w: the log's leader does not give the newest one", ErrListsBehind)
)

// ListFollowers knows who follows CI events (contracts.IsGithubCIKindSubject) and single pull requests
// (mergestate.NamesPullRequest) by the newest list that a session has in the log, and keeps no other topic.
// The topics that a handover repeats do not count: its successor's own list states them. Those of a list that a
// move ended still count for Follows, since the session's row can lack them until the move is done. It can name
// a follower too many. While it cannot read a session's newest list, each topic counts as followed.
type ListFollowers struct {
	client *bus.Client
	clock  clock.Clock
	logger *slog.Logger

	mu           sync.Mutex
	index        *subjectIndex
	lists        map[string]keptList
	unread       map[string]struct{}
	newestUnread bool
	reading      *listReading
	changed      chan struct{}
}

type keptList struct {
	place   uint64
	topics  []string
	moved   bool
	reading *listReading
}

type listReading struct {
	log     logIdentity
	end     context.CancelCauseFunc
	whole   bool
	reached uint64
	seen    uint64
}

type logIdentity struct {
	id      string
	created int64
}

// OpenListFollowers reads the newest list of each session and then each new one, until ctx ends. It returns
// at once, so the first answers can wait for that reading. After a break, and where the log was replaced or went
// back, it reads them all anew, and then forgets each session whose list the log no longer gave it.
func OpenListFollowers(ctx context.Context, client *bus.Client, clk clock.Clock, logger *slog.Logger) *ListFollowers {
	f := &ListFollowers{
		client: client, clock: clk, logger: logger,
		index: newPerMachineSubjectIndex(), lists: map[string]keptList{}, unread: map[string]struct{}{},
	}
	go f.follow(ctx)
	return f
}

// Follows answers whether a session follows one of subjects. A yes can rest on a list that has changed since.
// Before a no, the index holds the newest list that the log held when the question came, and where that takes
// longer than a second the answer is ErrListsBehind. While the newest list of any session cannot be read, each
// answer is yes.
func (f *ListFollowers) Follows(ctx context.Context, subjects ...string) (bool, error) {
	if f.anyFollows(subjects) {
		return true, nil
	}
	err := f.catchUp(ctx)
	if f.anyFollows(subjects) {
		return true, nil
	}
	return false, err
}

// Following returns each session that follows one of subjects, with the topics that are kept of its list, in the
// order of the sessions. It first reads each list that the log held when the question came, and where that takes
// longer than a second it returns ErrListsBehind and no session. It leaves out a session that a move took off the
// new path, and one whose newest list cannot be read.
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

func (f *ListFollowers) sessions(ctx context.Context, walk func(visit func(session string))) ([]Interest, error) {
	if err := f.catchUp(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var following []Interest
	walk(oncePerKey(func(session string) {
		if list := f.lists[session]; len(list.topics) > 0 && !list.moved {
			following = append(following, Interest{SessionID: session, Topics: slices.Clone(list.topics)})
		}
	}))
	slices.SortFunc(following, func(a, b Interest) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return following, nil
}

func (f *ListFollowers) anyFollows(subjects []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := f.newestUnread || len(f.unread) > 0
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
		begun, err := f.read(ctx)
		if ctx.Err() != nil {
			return
		}
		if begun || !said {
			f.logger.Warn("listener reads the session lists of the log anew", slog.String("error", err.Error()))
		}
		said = !begun
		if f.clock.Sleep(ctx, listReadPause) != nil {
			return
		}
	}
}

func (f *ListFollowers) read(ctx context.Context) (begun bool, err error) {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	log, _, err := f.readLog(ctx)
	if err != nil {
		return false, err
	}
	js, err := jetstream.New(f.client.Connection())
	if err != nil {
		return false, err
	}
	consumer, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		FilterSubject: everySessionList, DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: listReaderIdle,
	})
	if err != nil {
		return false, fmt.Errorf("make a reader of the session lists: %w", err)
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(listsInOnePull), jetstream.PullHeartbeat(listReaderBeat))
	if err != nil {
		return false, fmt.Errorf("pull the session lists: %w", err)
	}
	defer messages.Stop()
	reading := &listReading{log: log, end: end}
	f.change(func() { f.reading = reading })
	go f.watch(ctx, reading)
	for due := uint64(1); ; due++ {
		msg, err := messages.Next(jetstream.NextContext(ctx))
		if err != nil {
			return true, fmt.Errorf("pull the session lists: %w", cmp.Or(context.Cause(ctx), err))
		}
		meta, err := msg.Metadata()
		if err != nil {
			return true, fmt.Errorf("read the place of a session list: %w", err)
		}
		if meta.Sequence.Consumer != due {
			return true, fmt.Errorf("delivery %d of the session lists came in place of %d", meta.Sequence.Consumer, due)
		}
		f.apply(reading, strings.TrimPrefix(msg.Subject(), native.SessionListPrefix), meta.Sequence.Stream, msg.Data())
	}
}

func (f *ListFollowers) reads() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: f.client.APIRequester()}
}

func (f *ListFollowers) readLog(ctx context.Context) (logIdentity, jetstream.StreamState, error) {
	info, err := bus.AskLeader(ctx, func(ctx context.Context) (bus.StreamInfo, error) {
		return bus.ReadStreamInfo(ctx, f.reads(), bus.Stream)
	})
	if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
		return logIdentity{}, jetstream.StreamState{}, err
	}
	return logIdentity{info.ID, bus.StreamEpoch(info.Created)}, info.State, nil
}

func (f *ListFollowers) apply(reading *listReading, session string, place uint64, body []byte) {
	list, err := listentry.DecodeList(body)
	if err != nil {
		f.logger.Warn("listener cannot decode the newest list of a session, so it takes each CI event as followed",
			slog.String("session_id", session), slog.Uint64("log_seq", place), slog.String("error", err.Error()))
	}
	kind := (listentry.Entry{List: list}).Kind()
	kept := keptList{place: place, moved: kind == listentry.MoveEnd, reading: reading}
	if kind != listentry.Handover {
		for _, topic := range list.Topics {
			if _, pull := mergestate.NamesPullRequest(topic); pull || contracts.IsGithubCIKindSubject(topic) {
				kept.topics = append(kept.topics, topic)
			}
		}
	}
	f.change(func() {
		f.forget(session)
		if err != nil {
			f.unread[session] = struct{}{}
		}
		if len(kept.topics) > 0 {
			f.index.set(session, Interest{Topics: kept.topics})
		}
		f.lists[session] = kept
		f.newestUnread = false
		reading.reached = place
	})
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

func (f *ListFollowers) catchUp(ctx context.Context) error {
	ctx, cancel := f.clock.WithTimeout(ctx, listCatchUpBound)
	defer cancel()
	var reading *listReading
	if !f.await(ctx, func() bool {
		reading = f.reading
		return reading != nil && reading.whole
	}) {
		return fmt.Errorf("%w: the first reading goes on", ErrListsBehind)
	}
	_, err := f.reach(ctx, reading)
	return err
}

func (f *ListFollowers) reach(ctx context.Context, reading *listReading) (first uint64, err error) {
	ctx = bus.ShareLeaderAsks(ctx)
	var before uint64
	f.change(func() { before = max(reading.seen, reading.reached) })
	newest, err := bus.AskLeader(ctx, func(ctx context.Context) (bus.StreamValue, error) {
		return bus.LastValue(ctx, f.reads(), bus.Stream, everySessionList, "")
	})
	unread := errors.Is(err, bus.ErrUnreadableSubject)
	if err != nil && newest.Seq == 0 && !unread {
		return 0, fmt.Errorf("%w: ask for the newest one: %w", ErrListsBehind, err)
	}
	log, state, err := f.readLog(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: read the identity of the log: %w", ErrListsBehind, err)
	}
	if log != reading.log || state.LastSeq < before {
		err := errors.New("the log was replaced or went back")
		f.abandon(reading, err)
		return 0, fmt.Errorf("%w: %w", ErrListsBehind, err)
	}
	f.change(func() {
		reading.seen = max(reading.seen, state.LastSeq)
		f.newestUnread = unread
	})
	if unread {
		return state.FirstSeq, errNewestListUnread
	}
	if !f.await(ctx, func() bool { return reading.reached >= newest.Seq }) {
		return state.FirstSeq, fmt.Errorf("%w, at %d", errListReaderBehind, newest.Seq)
	}
	session := strings.TrimPrefix(newest.Subject, native.SessionListPrefix)
	var passed bool
	f.change(func() {
		if passed = f.reading == reading && f.lists[session].place < newest.Seq; passed {
			f.forget(session)
			f.unread[session] = struct{}{}
			f.lists[session] = keptList{place: newest.Seq, reading: reading}
		}
	})
	if passed {
		f.logger.Warn("listener did not get the newest list of a session, so it takes each CI event as followed",
			slog.String("session_id", session), slog.Uint64("log_seq", newest.Seq))
	}
	return state.FirstSeq, nil
}

func (f *ListFollowers) abandon(reading *listReading, cause error) {
	f.change(func() {
		if f.reading == reading {
			f.reading = nil
		}
	})
	reading.end(cause)
}

func (f *ListFollowers) watch(ctx context.Context, reading *listReading) {
	f.within(ctx, func(ctx context.Context) { _, _ = f.reach(ctx, reading) })
	said, behind, stood := false, false, uint64(0)
	for {
		var missing []string
		var err error
		f.within(ctx, func(ctx context.Context) { missing, err = f.compare(ctx, reading) })
		var whole bool
		var place uint64
		f.change(func() { whole, place = reading.whole, reading.reached })
		switch {
		case errors.Is(err, errListReaderBehind):
			if behind && place == stood {
				f.abandon(reading, err)
				return
			}
			behind, stood = true, place
		case err == nil || errors.Is(err, errNewestListUnread):
			behind = false
			unread := len(missing) > 0 || err != nil
			if unread && !said {
				f.logger.Warn("listener does not get each session list that the log's leader names, so it takes each CI event as followed",
					slog.Int("lists", len(missing)), slog.Any("session_ids", missing[:min(len(missing), 10)]))
			}
			said = unread
		}
		pause := listComparePause
		if !whole {
			pause = listReadPause
		}
		if f.clock.Sleep(ctx, pause) != nil {
			return
		}
	}
}

func (f *ListFollowers) within(ctx context.Context, ask func(ctx context.Context)) {
	ctx, cancel := f.clock.WithTimeout(ctx, listCatchUpBound)
	defer cancel()
	ask(ctx)
}

func (f *ListFollowers) compare(ctx context.Context, reading *listReading) (missing []string, err error) {
	ctx = bus.ShareLeaderAsks(ctx)
	named, err := bus.AskLeader(ctx, func(ctx context.Context) ([]string, error) {
		return bus.ListSubjects(ctx, f.reads(), bus.Stream, everySessionList)
	})
	if err != nil {
		return nil, err
	}
	first, err := f.reach(ctx, reading)
	if err != nil && !errors.Is(err, errListReaderBehind) && !errors.Is(err, errNewestListUnread) {
		return nil, err
	}
	f.change(func() {
		if f.reading != reading {
			return
		}
		for session, list := range f.lists {
			if list.reading != reading || list.place < first {
				f.forget(session)
			}
		}
		for session := range f.unread {
			if _, brought := f.lists[session]; !brought {
				delete(f.unread, session)
			}
		}
		for _, subject := range named {
			session := strings.TrimPrefix(subject, native.SessionListPrefix)
			if _, brought := f.lists[session]; !brought {
				f.unread[session] = struct{}{}
				missing = append(missing, session)
			}
		}
		reading.whole = true
	})
	return missing, err
}
