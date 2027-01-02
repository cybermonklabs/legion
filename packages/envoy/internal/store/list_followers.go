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
	everySessionList = native.SessionListPrefix + ">"
	listsInOnePull   = 1000
	listReaderIdle   = time.Minute
	listReaderBeat   = 5 * time.Second
	listReadPause    = time.Second
	listCatchUpBound = time.Second
	listComparePause = time.Minute
)

// ErrListsBehind says that the index cannot show within its second that it holds the newest list of the log, so it
// names no follower.
var ErrListsBehind = errors.New("the session lists in the log are not all read yet")

var errNewestUnread = fmt.Errorf("%w: the log's leader does not give the newest one, or a new reading has begun", ErrListsBehind)

// ListFollowers knows who follows CI events (contracts.IsGithubCIKindSubject) and single pull requests
// (mergestate.NamesPullRequest) by the newest list that a session has in the log. It keeps no other topic, unless
// it is opened with WithAllListTopics.
// The topics that a handover repeats do not count: its successor's own list states them. Those of a list that a
// move ended still count for Follows, since the session's row can lack them until the move is done. It can name
// a follower too many. While it cannot show that it has read each session's newest list, each topic counts as
// followed. Two lists escape it, where its reader is not given a list and another session's list follows before a
// question or a comparison asks for the newest: one of a session that it holds an earlier list of, until the next
// reading of all lists, and the first list of a session, until the next comparison that succeeds, about a minute.
type ListFollowers struct {
	client *bus.Client
	clock  clock.Clock
	logger *slog.Logger

	allTopics bool

	mu      sync.Mutex
	index   *subjectIndex
	lists   map[string]keptList
	unread  map[string]struct{}
	reading *listReading
	warned  bool
	changed chan struct{}
}

type keptList struct {
	place     uint64
	updatedAt int64
	topics    []string
	projects  []string
	decoded   bool
	moved     bool
	reading   *listReading
}

// SessionList is the newest list of a session. Decoded is false where that list cannot be read.
type SessionList struct {
	Topics   []string
	Projects []string
	Decoded  bool
}

type listReading struct {
	log          logIdentity
	end          context.CancelCauseFunc
	compared     bool
	unreadNewest bool
	owed         map[uint64]string
	reached      uint64
	seen         uint64
}

type newestList struct {
	first          uint64
	behind, unread bool
}

type logIdentity struct {
	id      string
	created int64
}

// ListFollowersOption configures what the index keeps of each list.
type ListFollowersOption func(*ListFollowers)

// WithAllListTopics keeps every topic of each list, and the projects of its session.
func WithAllListTopics() ListFollowersOption {
	return func(f *ListFollowers) { f.allTopics = true }
}

// OpenListFollowers reads the newest list of each session and then each new one, until ctx ends. It returns
// at once, so Following and List can wait for that reading. It reads them all anew after a break, where its reader
// stands still, where the log was replaced or went back, and where the log's leader returns the newest list again
// after it did not. It then forgets each session whose list the log no longer gave it.
func OpenListFollowers(ctx context.Context, client *bus.Client, clk clock.Clock, logger *slog.Logger, options ...ListFollowersOption) *ListFollowers {
	f := &ListFollowers{
		client: client, clock: clk, logger: logger,
		index: newPerMachineSubjectIndex(), lists: map[string]keptList{}, unread: map[string]struct{}{},
	}
	for _, option := range options {
		option(f)
	}
	go f.follow(ctx)
	return f
}

// Follows answers whether a session follows one of subjects. A yes can be wrong: it can rest on a list that has
// changed since, and it is the answer wherever a no has no proof. A no has one: the index held the newest list that
// the log held when the question came. For that proof it waits a second at most, and not at all while a reading of
// all lists goes on or cannot begin, or the newest list of a session cannot be read.
func (f *ListFollowers) Follows(ctx context.Context, subjects ...string) bool {
	if followed, _ := f.mayFollow(subjects); followed {
		return true
	}
	proven, err := f.catchUp(ctx)
	followed, by := f.mayFollow(subjects)
	return err != nil || followed || by != proven
}

// Following returns each session that follows one of subjects, with the topics that are kept of its list and when
// the log took that list, in the order of the sessions. It first reads each list that the log held when the question
// came, and where that takes longer than a second it returns ErrListsBehind and no session. It leaves out a session
// that a move took off the new path, and one whose newest list cannot be read.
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

// Lists returns the newest list of each session that has one, and waits as Following does. A session that a move
// took off the new path follows nothing in it. Only an index with WithAllListTopics answers it whole.
func (f *ListFollowers) Lists(ctx context.Context) (map[string]SessionList, error) {
	proven, err := f.catchUp(ctx)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reading != proven || proven.unreadNewest {
		return nil, errNewestUnread
	}
	lists := make(map[string]SessionList, len(f.lists)+len(f.unread))
	for session := range f.unread {
		lists[session] = SessionList{}
	}
	for session, list := range f.lists {
		kept := SessionList{Projects: slices.Clone(list.projects), Decoded: list.decoded}
		if !list.moved {
			kept.Topics = slices.Clone(list.topics)
		}
		lists[session] = kept
	}
	return lists, nil
}

// AnyUndecoded says whether the newest list of a session cannot be read, so that Following may lack it.
func (f *ListFollowers) AnyUndecoded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unread) > 0
}

func (f *ListFollowers) sessions(ctx context.Context, walk func(visit func(session string))) ([]Interest, error) {
	proven, err := f.catchUp(ctx)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reading != proven || proven.unreadNewest {
		return nil, errNewestUnread
	}
	var following []Interest
	walk(oncePerKey(func(session string) {
		if list := f.lists[session]; len(list.topics) > 0 && !list.moved {
			following = append(following, Interest{SessionID: session, Topics: slices.Clone(list.topics), UpdatedAt: list.updatedAt})
		}
	}))
	slices.SortFunc(following, func(a, b Interest) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return following, nil
}

func (f *ListFollowers) mayFollow(subjects []string) (found bool, by *listReading) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found = f.reading == nil || !f.reading.compared || f.reading.unreadNewest || len(f.unread) > 0
	if !found {
		f.match(subjects, func(string) { found = true })
	}
	return found, f.reading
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
		if !begun {
			f.change(func() { f.reading = nil })
		}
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
	reading := &listReading{log: log, end: end, owed: map[uint64]string{}}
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
		f.apply(reading, strings.TrimPrefix(msg.Subject(), native.SessionListPrefix), meta, msg.Data())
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

func (f *ListFollowers) apply(reading *listReading, session string, meta *jetstream.MsgMetadata, body []byte) {
	place := meta.Sequence.Stream
	list, err := listentry.DecodeList(body)
	if err != nil {
		f.warnUnread(session, fmt.Errorf("decode the one at %d: %w", place, err))
	}
	kind := (listentry.Entry{List: list}).Kind()
	kept := keptList{
		place: place, updatedAt: meta.Timestamp.UnixMilli(), decoded: err == nil, moved: kind == listentry.MoveEnd, reading: reading,
	}
	if err == nil && f.allTopics {
		var scope native.CanonicalScope
		kept.decoded = json.Unmarshal(list.Scope, &scope) == nil
		kept.projects = scope.Projects
	}
	if kind != listentry.Handover {
		for _, topic := range list.Topics {
			if _, pull := mergestate.NamesPullRequest(topic); f.allTopics || pull || contracts.IsGithubCIKindSubject(topic) {
				kept.topics = append(kept.topics, topic)
			}
		}
	}
	f.learn(func() {
		f.forget(session)
		if err != nil {
			f.unread[session] = struct{}{}
		}
		if len(kept.topics) > 0 {
			f.index.set(session, Interest{Topics: kept.topics})
		}
		f.lists[session] = kept
		reading.reached = place
	})
}

func (f *ListFollowers) learn(update func()) {
	passed := map[string]uint64{}
	f.change(func() {
		update()
		if f.reading == nil {
			return
		}
		for place, session := range f.reading.owed {
			if place > f.reading.reached {
				continue
			}
			delete(f.reading.owed, place)
			if held := f.lists[session]; held.reading == f.reading && held.place >= place {
				continue
			}
			f.forget(session)
			f.unread[session] = struct{}{}
			f.lists[session] = keptList{place: place, reading: f.reading}
			passed[session] = place
		}
	})
	for session, place := range passed {
		f.warnUnread(session, fmt.Errorf("the reader passed over the one at %d", place))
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

func (f *ListFollowers) catchUp(ctx context.Context) (proven *listReading, err error) {
	ctx, cancel := f.clock.WithTimeout(ctx, listCatchUpBound)
	defer cancel()
	var reading *listReading
	if !f.await(ctx, func() bool {
		reading = f.reading
		return reading != nil && reading.compared
	}) {
		return nil, fmt.Errorf("%w: the first reading goes on", ErrListsBehind)
	}
	newest, err := f.reach(ctx, reading)
	if err != nil {
		return nil, err
	}
	if newest.behind {
		return nil, fmt.Errorf("%w: the reader has not brought the newest one", ErrListsBehind)
	}
	return reading, nil
}

func (f *ListFollowers) reach(ctx context.Context, reading *listReading) (newestList, error) {
	ctx = bus.ShareLeaderAsks(ctx)
	var seen, brought uint64
	f.change(func() { seen, brought = max(reading.seen, reading.reached), reading.reached })
	newest, err := bus.AskLeader(ctx, func(ctx context.Context) (bus.StreamValue, error) {
		return bus.LastValue(ctx, f.reads(), bus.Stream, everySessionList, "")
	})
	unread := errors.Is(err, bus.ErrUnreadableSubject)
	if err != nil && newest.Seq == 0 && !unread {
		return newestList{}, fmt.Errorf("%w: ask for the newest one: %w", ErrListsBehind, err)
	}
	var returnsAgain bool
	f.learn(func() {
		returnsAgain = reading.unreadNewest && !unread
		noted := reading
		if f.reading != nil && f.reading.log == reading.log {
			noted = f.reading
		}
		noted.unreadNewest = noted.unreadNewest || unread
		if newest.Seq > 0 {
			noted.owed[newest.Seq] = strings.TrimPrefix(newest.Subject, native.SessionListPrefix)
		}
	})
	log, state, err := f.readLog(ctx)
	if err != nil {
		return newestList{}, fmt.Errorf("%w: read the identity of the log: %w", ErrListsBehind, err)
	}
	var anew error
	switch {
	case log != reading.log || state.LastSeq < seen || !unread && newest.Seq < brought && brought >= state.FirstSeq:
		anew = errors.New("the log was replaced or went back")
	case returnsAgain:
		anew = errors.New("the log's leader did not return an earlier newest list, and the reader can have passed over it")
	}
	if anew != nil {
		f.abandon(reading, anew)
		return newestList{}, fmt.Errorf("%w: %w", ErrListsBehind, anew)
	}
	f.change(func() { reading.seen = max(reading.seen, state.LastSeq) })
	if unread {
		return newestList{first: state.FirstSeq, unread: true}, nil
	}
	caughtUp := f.await(ctx, func() bool { return reading.reached >= newest.Seq })
	return newestList{first: state.FirstSeq, behind: !caughtUp}, nil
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
	var lacked map[string]bool
	behind, stood := false, uint64(0)
	for {
		asking, cancel := f.clock.WithTimeout(ctx, listCatchUpBound)
		missing, newest, err := f.compare(asking, reading)
		cancel()
		if ctx.Err() != nil {
			return
		}
		var compared bool
		var place uint64
		f.change(func() { compared, place = reading.compared, reading.reached })
		why := err
		switch {
		case newest.unread:
			why = errors.New("the log's leader names the newest list and does not return it")
		case newest.behind && behind && place == stood:
			f.abandon(reading, fmt.Errorf("the reader brought no list after the one at %d", place))
			return
		case newest.behind && behind:
			why = errors.New("the reader was behind the newest list at two comparisons in a row")
		}
		if why != nil || !newest.behind {
			f.warnUnproven(why)
		}
		if err == nil {
			behind, stood = newest.behind, place
			still := make(map[string]bool, len(missing))
			for _, session := range missing {
				named, again := lacked[session]
				if again && !named {
					f.warnUnread(session, errors.New("the log's leader names a list of it, and the reader does not bring it"))
				}
				still[session] = again
			}
			lacked = still
		}
		pause := listComparePause
		if !compared {
			pause = listReadPause
		}
		if f.clock.Sleep(ctx, pause) != nil {
			return
		}
	}
}

func (f *ListFollowers) compare(ctx context.Context, reading *listReading) (missing []string, newest newestList, err error) {
	ctx = bus.ShareLeaderAsks(ctx)
	named, err := bus.AskLeader(ctx, func(ctx context.Context) ([]string, error) {
		return bus.ListSubjects(ctx, f.reads(), bus.Stream, everySessionList)
	})
	if err != nil {
		return nil, newestList{}, err
	}
	if newest, err = f.reach(ctx, reading); err != nil {
		return nil, newestList{}, err
	}
	f.change(func() {
		if f.reading != reading {
			return
		}
		for session, list := range f.lists {
			if list.reading != reading || list.place < newest.first {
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
		reading.compared = true
	})
	return missing, newest, nil
}

func (f *ListFollowers) warnUnread(session string, why error) {
	f.logger.Warn("listener cannot read the newest list of a session, so each topic counts as followed, and no answer about who follows names the session",
		slog.String("session_id", session), slog.String("error", why.Error()))
}

func (f *ListFollowers) warnUnproven(why error) {
	var first bool
	f.change(func() { first, f.warned = why != nil && !f.warned, why != nil })
	if first {
		f.logger.Warn("listener cannot show that it holds the newest list of each session, so until it can, each topic may count as followed",
			slog.String("error", why.Error()))
	}
}
