// Package notice wakes the sessions of one slice of fan-out that have unread copies and run nowhere, and
// tells a project's daemon when the deliveries of a session reach it on the new path. It writes no row
// and no place: it says what the slice has to store.
package notice

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	inFlight       = 16
	requestTimeout = 5 * time.Second
)

// Copy is an unread copy in the mailbox of Session, of the log message LogSeq of the log LogID. Replaced
// says that another session has replaced Session, so that the copy is daemon input, which wakes neither.
type Copy struct {
	Session  string
	LogID    string
	LogSeq   uint64
	Replaced bool
}

// Publisher stores a message in the stream that captures its subject. A jetstream.JetStream is one.
type Publisher interface {
	PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

// Presences reads the store of presences at its leader. A Reader is one.
type Presences interface {
	ReadService(ctx context.Context) (ReadService, error)
	Newest(ctx context.Context, session string) (time.Time, error)
}

// Slice is the owner of the sessions. Project names the project whose daemon runs session and says
// whether it is private now; it fails while either is not known. From WakeOwed to WakeDone the cause of
// a wake holds the slice's place: each WakeOwed gets one WakeDone, once the wake is accepted or nothing
// waits for the session any more, unless Run ends first. ReadyAccepted says that the row of session no
// longer owes list. Failed is told of each read or send that failed. Run calls these from several
// goroutines at once, with no lock of Notices held.
type Slice interface {
	Project(session string) (project string, isPrivate bool, err error)
	WakeOwed(cause Copy)
	WakeDone(cause Copy)
	ReadyAccepted(session string, list native.FanoutListID)
	Failed(err error)
}

// Marks tells the owner of a marked session that mail waits. Copied calls NewestRose, which returns at
// once and does nothing for a session without a mark.
type Marks interface {
	IsMarked(session string) bool
	NewestRose(session string)
}

// Config is what Notices works with. Border is the setting ENVOY_FANOUT_INSTRUCTIONS_FROM, and zero
// where it is not set.
type Config struct {
	Presences Presences
	Slice     Slice
	Marks     Marks
	Border    time.Time
	Clock     clock.Clock
}

// Notices holds the wakes and the delivery_ready notices that one owner of a slice owes. Its methods are
// safe for concurrent use, and each but Run returns at once.
type Notices struct {
	js        Publisher
	presences Presences
	slice     Slice
	marks     Marks
	clock     clock.Clock

	mu       sync.Mutex
	schedule *schedule
	alarm    time.Time
	sooner   chan struct{}
}

// New returns the notices of an owner that has taken a slice over and owes nothing yet.
func New(js Publisher, cfg Config) *Notices {
	return &Notices{js: js, presences: cfg.Presences, slice: cfg.Slice, marks: cfg.Marks, clock: cfg.Clock,
		schedule: newSchedule(cfg.Border), sooner: make(chan struct{}, 1)}
}

// Copied says that the slice has stored c. The owner of a marked session hears of it at once, whatever
// is known of the session's presence.
func (n *Notices) Copied(c Copy) {
	if !c.Replaced {
		n.marks.NewestRose(c.Session)
	}
	n.change(func(now time.Time) { n.schedule.waits(now, c) })
}

// TakeUp says that c was unread at the takeover, whoever stored it. Its session can be woken a second
// time for one absence.
func (n *Notices) TakeUp(c Copy) {
	n.change(func(now time.Time) { n.schedule.waits(now, c) })
}

// NothingWaits says that session has no unread copy, or that another session has replaced it.
func (n *Notices) NothingWaits(session string) {
	n.change(func(now time.Time) { n.schedule.nothingWaits(now, session) })
}

// OweReady says that list is the first list of session's stay on the new path, or that its row owes list
// already. It returns what the row must hold before the slice passes the list, also without a border.
func (n *Notices) OweReady(session string, list native.FanoutListID) *native.FanoutListID {
	var owed *native.FanoutListID
	n.change(func(now time.Time) { owed = n.schedule.oweReady(now, session, list) })
	return owed
}

// Passed says that the slice's place has passed the log message logSeq, which the server stored at
// storedAt, in nanoseconds since 1970. An owner says it of the place that it takes over too.
func (n *Notices) Passed(logSeq uint64, storedAt int64) {
	n.change(func(now time.Time) { n.schedule.passed(now, logSeq, storedAt) })
}

// Forget ends all that is owed for session, which has left the slice.
func (n *Notices) Forget(session string) {
	n.change(func(now time.Time) { n.schedule.forget(now, session) })
}

func (n *Notices) change(do func(now time.Time)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	do(n.clock.Now())
	if at, isDue := n.schedule.next(); isDue && (n.alarm.IsZero() || at.Before(n.alarm)) {
		select {
		case n.sooner <- struct{}{}:
		default:
		}
	}
}

func (n *Notices) take() []*task {
	n.mu.Lock()
	defer n.mu.Unlock()
	due := n.schedule.due(n.clock.Now())
	n.alarm, _ = n.schedule.next()
	return due
}

// Run looks and sends until ctx ends, and returns once no call of Slice is running.
func (n *Notices) Run(ctx context.Context) error {
	var working sync.WaitGroup
	defer working.Wait()
	slots := make(chan struct{}, inFlight)
	for {
		due := n.take()
		service := n.readService(ctx)
		for _, t := range due {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			working.Go(func() {
				defer func() { <-slots }()
				n.settle(ctx, service, t)
			})
		}
		if err := n.sleep(ctx); err != nil {
			return err
		}
	}
}

func (n *Notices) sleep(ctx context.Context) error {
	n.mu.Lock()
	alarm := n.alarm
	n.mu.Unlock()
	var rings <-chan time.Time
	if !alarm.IsZero() {
		timer := n.clock.NewTimerAt(alarm)
		defer timer.Stop()
		rings = timer.C()
	}
	select {
	case <-rings:
	case <-n.sooner:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (n *Notices) readService(ctx context.Context) func() ReadService {
	return sync.OnceValue(func() ReadService {
		bounded, cancel := n.clock.WithTimeout(ctx, requestTimeout)
		defer cancel()
		service, err := n.presences.ReadService(bounded)
		if err == nil {
			return service
		}
		if ctx.Err() == nil {
			n.slice.Failed(err)
		}
		return ReadService{}
	})
}

func (n *Notices) settle(ctx context.Context, service func() ReadService, t *task) {
	if t.kind == look {
		isAbsent := n.isAbsent(ctx, service, t.session)
		var owed *task
		n.change(func(now time.Time) { owed = n.schedule.looked(now, t, isAbsent) })
		if owed == nil {
			return
		}
		n.slice.WakeOwed(owed.cause)
		t = owed
	}
	n.send(ctx, t)
}

func (n *Notices) isAbsent(ctx context.Context, service func() ReadService, session string) bool {
	if n.marks.IsMarked(session) || !service().isContinuous(n.clock.Now()) {
		return false
	}
	bounded, cancel := n.clock.WithTimeout(ctx, requestTimeout)
	defer cancel()
	newest, err := n.presences.Newest(bounded, session)
	if err != nil && ctx.Err() == nil {
		n.slice.Failed(fmt.Errorf("notice: look at %s: %w", session, err))
	}
	return err == nil && !isLive(newest, n.clock.Now())
}

func (n *Notices) send(ctx context.Context, t *task) {
	var isOwed bool
	n.change(func(time.Time) { isOwed = n.schedule.isOwed(t) })
	var err error
	if isOwed {
		err = n.publish(ctx, t)
		n.change(func(now time.Time) {
			isOwed = n.schedule.isOwed(t)
			n.schedule.sent(now, t, err == nil)
		})
	}
	switch {
	case t.kind == wake && (err == nil || !isOwed):
		n.slice.WakeDone(t.cause)
	case t.kind == ready && err == nil && isOwed:
		n.slice.ReadyAccepted(t.session, t.list)
	}
	if err != nil && ctx.Err() == nil {
		n.slice.Failed(fmt.Errorf("notice: send %s of %s: %w", t.kind, t.session, err))
	}
}
