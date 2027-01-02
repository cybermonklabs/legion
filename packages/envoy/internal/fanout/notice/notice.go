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

// Copy is a copy in the mailbox of Session, of the log message LogSeq of the log LogID.
type Copy struct {
	Session string
	LogID   string
	LogSeq  uint64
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

// Slice is the owner of the mailboxes. End names the session at the end of the chain of a mailbox's session,
// as the slice has read it, and "" once the mail has ended by its age. Unread reads at the leaders whom the
// unread mail of a mailbox waits for: "" where it can wake nobody now, and isUnread is false where none is
// left that could. Project reads the token of the project whose daemon runs session, "" where it has none, as
// Projects does. PrivateProjects gives the names of the private projects from memory, since a wake that holds
// the slice's place asks it at each try, and fails while they are not known. From WakeOwed to WakeDone the
// cause of a wake holds the slice's place: each WakeOwed gets one WakeDone, once each lane of the wake has
// accepted it, its lanes are not known any more or nothing waits for it, unless Run ends first. ReadyAccepted
// says that the row of session no longer owes list. Failed is told of each read or send that failed. Run calls
// these from several goroutines at once, with no lock of Notices held.
type Slice interface {
	End(ctx context.Context, mailbox string) (session string, err error)
	Unread(ctx context.Context, mailbox string) (session string, isUnread bool, err error)
	Project(ctx context.Context, session string) (project string, err error)
	PrivateProjects() (names []string, err error)
	WakeOwed(cause Copy)
	WakeDone(cause Copy)
	ReadyAccepted(session string, list native.FanoutListID)
	Failed(err error)
}

// Config is what Notices works with. Border is the setting ENVOY_FANOUT_INSTRUCTIONS_FROM, and zero
// where it is not set.
type Config struct {
	Presences Presences
	Slice     Slice
	Border    time.Time
	Clock     clock.Clock
}

// Notices holds the wakes and the delivery_ready notices that one owner of a slice owes. Its methods are
// safe for concurrent use, and each but Run returns at once.
type Notices struct {
	js        Publisher
	presences Presences
	slice     Slice
	clock     clock.Clock

	mu       sync.Mutex
	schedule *schedule
	alarm    time.Time
	sooner   chan struct{}
}

// New returns the notices of an owner that has taken a slice over and owes nothing yet.
func New(js Publisher, cfg Config) *Notices {
	return &Notices{js: js, presences: cfg.Presences, slice: cfg.Slice, clock: cfg.Clock,
		schedule: newSchedule(cfg.Border), sooner: make(chan struct{}, 1)}
}

// Copied says that the slice has stored c.
func (n *Notices) Copied(c Copy) {
	n.change(func(now time.Time) { n.schedule.waits(now, c) })
}

// TakeUp says that c stood in its mailbox at the takeover, whoever stored it. It can wake a session a second
// time for one absence.
func (n *Notices) TakeUp(c Copy) {
	n.change(func(now time.Time) { n.schedule.waits(now, c) })
}

// NothingWaits says that the mailbox of session has no unread copy.
func (n *Notices) NothingWaits(session string) {
	n.change(func(now time.Time) { n.schedule.nothingWaits(now, session) })
}

// WakeWithoutList says that the log message of c, which the server stored at storedAt, names a session that has no
// list in force and so gets no copy of it. A project's session is woken at once and whatever its presence, since
// nothing says whether it runs on the old path. WakeDone says that the wake is accepted, that no project names the
// session, or that the wake was tried for ten minutes in vain.
func (n *Notices) WakeWithoutList(c Copy, storedAt int64) {
	n.change(func(now time.Time) { n.schedule.wakeWithoutList(now, c, storedAt) })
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

// Forget ends the looks at the mailbox of session and its delivery_ready, since it has gone back to the old path.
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
		seen := n.lookAt(ctx, service, t.session)
		var owed *task
		n.change(func(now time.Time) { owed = n.schedule.looked(now, t, seen) })
		if owed == nil {
			return
		}
		n.slice.WakeOwed(owed.cause)
		t = owed
	}
	n.send(ctx, t)
}

type seen struct {
	session    string
	project    string
	hasProject bool
	isAbsent   bool
	isRead     bool
}

func (n *Notices) lookAt(ctx context.Context, service func() ReadService, mailbox string) seen {
	bounded, cancel := n.clock.WithTimeout(ctx, requestTimeout)
	defer cancel()
	end, err := n.slice.End(bounded, mailbox)
	if err != nil || end == "" {
		return seen{isRead: err == nil}
	}
	isAbsent := n.isAbsent(ctx, service, end)
	if isAbsent && n.isWoken(mailbox, end) {
		return seen{session: end, isAbsent: true}
	}
	session, isUnread, err := n.slice.Unread(ctx, mailbox)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			n.slice.Failed(fmt.Errorf("notice: look for unread mail of %s: %w", mailbox, err))
		}
		return seen{}
	case !isUnread:
		return seen{isRead: true}
	case session != "" && session != end:
		isAbsent = n.isAbsent(ctx, service, session)
	}
	if session == "" || !isAbsent {
		return seen{session: session}
	}
	if n.isWoken(mailbox, session) {
		return seen{session: session, isAbsent: true}
	}
	project, err := n.projectOf(ctx, session)
	if err == nil {
		_, err = n.lanes(wake, project)
	}
	if err != nil {
		if ctx.Err() == nil {
			n.slice.Failed(fmt.Errorf("notice: look for the lanes of %s: %w", session, err))
		}
		return seen{}
	}
	return seen{session: session, project: project, hasProject: true, isAbsent: true}
}

func (n *Notices) isWoken(mailbox, session string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	of := n.schedule.unread[mailbox]
	return of != nil && of.isWoken(session)
}

func (n *Notices) isAbsent(ctx context.Context, service func() ReadService, session string) bool {
	if !service().isContinuous(n.clock.Now()) {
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
		var lanes []string
		lanes, err = n.lanesOf(ctx, t)
		isDropped := t.kind == wake && err != nil
		if err == nil {
			err = n.publish(ctx, t, lanes)
		}
		n.change(func(now time.Time) {
			if isDropped {
				n.schedule.dropWake(t)
			}
			if t.kind == direct && err != nil && now.Sub(t.since) >= giveUpAfter {
				t.hasEnded = true
				err = fmt.Errorf("given up after %s: %w", giveUpAfter, err)
			}
			isOwed = n.schedule.isOwed(t)
			n.schedule.sent(now, t, err == nil)
		})
	}
	switch {
	case t.kind != ready && (err == nil || !isOwed):
		n.slice.WakeDone(t.cause)
	case t.kind == ready && err == nil && isOwed:
		n.slice.ReadyAccepted(t.session, t.list)
	}
	if err != nil && ctx.Err() == nil {
		n.slice.Failed(fmt.Errorf("notice: send %s of %s: %w", t.kind, t.session, err))
	}
}
