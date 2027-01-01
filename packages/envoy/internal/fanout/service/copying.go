package service

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	fanoutmetrics "github.com/sjawhar/envoy/internal/fanout/metrics"
	"github.com/sjawhar/envoy/internal/fanout/notice"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/owner"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const againAfter = time.Second

var (
	errPrivateUnknown = errors.New("the list of private projects is not read whole, or is too old to count")
	errJudgedBefore   = errors.New("the copy was judged on connections that its slice no longer has")
)

// Copying is the Take of the slices that copy the log's messages into the mailboxes (internal/fanout/slice). One
// process makes it once: its slices share one line of copies for each identity of the mailboxes.
func Copying(settings Values) Take { return newCopying(settings, clock.Real()).take }

func newCopying(settings Values, wakes clock.Clock) *copying {
	c := &copying{places: stores.NewPlaces(), handovers: records.NewHandovers(), writers: map[string]*copywrite.Writer{}}
	c.log = handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Log.Read }}
	c.mailboxes = handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Read }}
	c.records = handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Records }}
	c.copies = copyHandle{writeHandle: writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Write }}}, owned: c.owned}
	c.wakes = slice.Wakes{
		Publisher:       writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Log.Write }}},
		Presences:       notice.NewReader(handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Presences }}),
		Project:         notice.NewProjects(handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Agents }}).Project,
		PrivateProjects: c.privateProjects, Border: settings.InstructionsFrom, Clock: wakes,
	}
	c.visible = route.NewVisibility(c.private, records.ReaderOf)
	if !settings.InstructionsFrom.IsZero() {
		c.routing = append(c.routing, route.InstructionsFrom(settings.InstructionsFrom))
	}
	return c
}

type copying struct {
	places                  *stores.Places
	handovers               *records.Handovers
	log, mailboxes, records handle
	copies                  copyHandle
	visible                 route.Visibility
	routing                 []route.Option
	wakes                   slice.Wakes

	on     atomic.Pointer[Stores]
	slices [native.FanoutSlices]atomic.Pointer[copier]
	sent   sentCopies

	mu      sync.Mutex
	writers map[string]*copywrite.Writer
}

func (c *copying) take(ctx context.Context, taken Taken) Slice {
	c.goOnWith(taken.Stores)
	s := &copier{of: c, taken: taken, next: taken.Stores, ended: make(chan struct{})}
	s.values = taken.Values.Slice(taken.Slice, look.NewStreamLeader(c.log, bus.Stream))
	s.kept.claim = taken.Claim
	s.ctx, s.end = context.WithCancel(ctx)
	c.slices[taken.Slice].Store(s)
	go s.values.Watch(s.ctx)
	go s.run()
	return s
}

func (c *copying) goOnWith(on *Stores) {
	c.on.Store(on)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, writer := range c.writers {
		writer.SetQuietOpen(on.QuietCopies)
	}
}

func (c *copying) writer(mailboxID string) *copywrite.Writer {
	c.mu.Lock()
	defer c.mu.Unlock()
	writer := c.writers[mailboxID]
	if writer == nil {
		writer = copywrite.New(boundCopies{c.copies, c}, copywrite.Config{MailboxID: mailboxID, QuietOpen: c.on.Load().QuietCopies, Owned: c.owned})
		c.writers[mailboxID] = writer
	}
	return writer
}

func (c *copying) owned(session string) error {
	if s := c.slices[topology.FanoutSliceOf(session)].Load(); s != nil {
		if _, held := s.taken.Claim(); held {
			return nil
		}
	}
	return owner.ErrNotHeld
}

// sentCopies holds the connections on which each copy without a result was judged, by session and in the order
// in which the writer takes them.
type sentCopies struct {
	mu sync.Mutex
	on map[string][]*judgedOn
}

type judgedOn struct{ stores *Stores }

func (c *sentCopies) add(session string, on *Stores) (end func()) {
	copied := &judgedOn{on}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.on == nil {
		c.on = make(map[string][]*judgedOn)
	}
	c.on[session] = append(c.on[session], copied)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.on[session] = slices.DeleteFunc(c.on[session], func(other *judgedOn) bool { return other == copied })
		if len(c.on[session]) == 0 {
			delete(c.on, session)
		}
	}
}

// first gives the connections of the copy that the writer is writing, and nil for one that nothing binds.
func (c *sentCopies) first(session string) *Stores {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent := c.on[session]; len(sent) > 0 {
		return sent[0].stores
	}
	return nil
}

// boundCopies writes a copy over the connections on which it was judged, also once the process has the next ones,
// and no more once its slice has others. The writer still looks for it then, and ends it where it does not stand.
type boundCopies struct {
	copyHandle
	of *copying
}

func (b boundCopies) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	session, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject, native.SessionMailboxPrefix), ".")
	if on := b.of.sent.first(session); on != nil {
		if on != b.of.slices[topology.FanoutSliceOf(session)].Load().kept.on.Load() {
			return nil, errJudgedBefore
		}
		b.on = new(atomic.Pointer[Stores])
		b.on.Store(on)
	}
	return b.copyHandle.PublishMsg(ctx, msg, opts...)
}

// sliceWriter binds each copy of a slice to the connections that the slice has as it sends the copy.
type sliceWriter struct {
	*copywrite.Writer
	of *copier
}

func (w sliceWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	end := w.of.of.sent.add(c.Session, w.of.kept.on.Load())
	w.Writer.Send(c, m, func(r copywrite.Result) {
		end()
		done(r)
	})
}

// passMail is a slice and its judge for the slice's old-log pass. The pass judges beside the slice, so it can
// judge a message on connections that the slice has left by the time that it gets the copy.
type passMail struct {
	passSlice
	route.Visibility
	of     *copier
	judged map[string]*Stores
}

type passSlice interface {
	oldlog.Slice
	OwedAnew(session string, turn uint64)
}

func (p passMail) Judge(asked route.Judgement) visible.Verdict {
	p.judged[asked.Session] = p.of.of.on.Load()
	return p.Visibility.Judge(asked)
}

// Owed holds the lock under which Move tells the slice of its next connections, so the slice gets a copy that was
// judged on the present ones before that.
func (p passMail) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	p.of.mu.Lock()
	defer p.of.mu.Unlock()
	isMessage := slices.ContainsFunc(copies, func(c route.Copy) bool { return c.Kind == route.KindMessage || c.Kind == route.KindTooLarge })
	on := p.judged[session]
	delete(p.judged, session)
	if isMessage && on != p.of.next && on != p.of.of.on.Load() {
		done(slice.ErrOwedAgain)
		p.OwedAnew(session, turn)
		return
	}
	p.passSlice.Owed(session, turn, m, copies, done)
}

func (c *copying) private() visible.PrivateList { return c.on.Load().private.Now() }

func (c *copying) privateProjects() ([]string, error) {
	list := c.private()
	if list.State != visible.ListWhole {
		return nil, errPrivateUnknown
	}
	return list.Projects, nil
}

func (c *copying) wakesFor(mailboxes look.Ancestry) *slice.Wakes {
	wakes := c.wakes
	wakes.Records = records.NewSessions(c.store, mailboxes)
	return &wakes
}

// store takes the places of a sign-in, the largest share of the reads of lists.
func (c *copying) store() (*stores.Store, error) {
	on := c.on.Load()
	return stores.New(stores.Conns{Log: on.Log.Read.Conn(), Native: on.Mailboxes.Read.Conn()}, c.places, stores.SignIn, new(bus.LeaderAsks))
}

func lookAt(store *look.StreamLeader, loss string) *look.Log {
	return look.NewLog(store, store, look.Config{Loss: loss})
}

// copier is one slice while the process owns it. It takes the slice over again after each end of its run.
type copier struct {
	of     *copying
	taken  Taken
	values *fanoutmetrics.Slice
	kept   kept
	ctx    context.Context
	end    context.CancelFunc
	ended  chan struct{}

	mu     sync.Mutex
	next   *Stores
	stop   *native.FanoutStop
	runner *slice.Runner
	passes *passes
}

func (s *copier) writer(mailboxID string) slice.Writer {
	return sliceWriter{Writer: s.of.writer(mailboxID), of: s}
}

func (s *copier) run() {
	defer close(s.ended)
	defer s.end()
	claim := func(context.Context) (state.Owner, error) {
		if by, held := s.taken.Claim(); held {
			return by, nil
		}
		return state.Owner{}, owner.ErrNotHeld
	}
	for {
		err := s.copy(claim)
		switch {
		case s.ctx.Err() != nil, errors.Is(err, slice.ErrGiven):
			return
		case errors.Is(err, state.ErrOwnerNumberLowered):
			s.taken.Drop(owner.NumberLowered)
			return
		}
		slog.Warn("fanout: a slice is taken over again", "slice", s.taken.Slice, "error", err)
		claim = s.taken.Renew
		select {
		case <-time.After(againAfter):
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *copier) copy(claim func(context.Context) (state.Owner, error)) error {
	c := s.of
	s.over()
	recorded, err := logread.ReadInfo(s.ctx, c.records, "KV_"+topology.SessionRecordsBucket)
	if err != nil {
		return err
	}
	cfg := slice.Config{Slice: s.taken.Slice, RecordsID: recorded.LogID}
	log, mail := look.NewStreamLeader(c.log, bus.Stream), look.NewStreamLeader(c.mailboxes, native.MailboxStream)
	lists := records.New(records.Config{Records: c.store, LogLists: c.store, Log: log, State: &s.kept, Handovers: c.handovers})
	history := oldlog.NewWalker(lists)
	start, err := slice.Take(s.ctx, cfg, slice.Takeover{
		Claim: func(ctx context.Context, _ int) (state.Owner, error) { return claim(ctx) },
		Kept:  &s.kept,
		Look:  func(on slice.Stores) slice.Look { return lookAt(log, on.Log.Now.Loss) },
		Log:   c.log, Mailboxes: c.mailboxes,
		History: history, AnyEntry: log, Entries: lists, Lists: records.Decoder{},
		Waits: s.values.Waits, Finds: s.values.Finds,
	})
	if err != nil {
		return err
	}
	ctx, end := context.WithCancelCause(s.ctx)
	p := &passes{ctx: ctx, slice: s.taken.Slice, owner: start.Owner, state: &s.kept, lost: end}
	runner := slice.New(cfg, slice.Dependencies{
		Log: c.log, Mailboxes: c.mailboxes, State: &s.kept, Writer: s.writer(start.Stores.Mailboxes.ID()),
		OwnCopies: look.NewMailboxes(mail, mail, look.Config{Loss: start.Stores.Mailboxes.Now.Loss}),
		Look:      lookAt(log, start.Stores.Log.Now.Loss), Lists: records.Decoder{}, Visible: c.visible, Routing: c.routing,
		Renew:  func(ctx context.Context, _ int) (state.Owner, error) { return s.taken.Renew(ctx) },
		Marked: p.join, Wakes: c.wakesFor(start.Stores.Mailboxes.Ancestry), History: history,
	})
	owed := passMail{passSlice: runner, Visibility: c.visible, of: s, judged: map[string]*Stores{}}
	p.pass = oldlog.New(oldlog.Config{Slice: cfg.Slice, LogID: start.Stores.Log.ID()}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.OpenDurable(ctx, c.log, bus.Stream, topology.FanoutOldLogReaderName(cfg.Slice), from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, c.log, bus.Stream, seq)
		},
		Lists: records.Decoder{}, Visible: owed, Routing: c.routing, History: history, Slice: owed,
		RightsReadable: func() bool { return c.private().State == visible.ListWhole }, Lost: runner.Lost,
	})
	s.begin(runner, p)
	err = runner.Run(ctx, start)
	s.over()
	end(nil)
	p.running.Wait()
	return err
}

func (s *copier) begin(runner *slice.Runner, p *passes) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runner, s.passes = runner, p
	s.values.Runs(runner, func() int64 { return p.pass.Values().Late })
	p.begin()
	if s.stop != nil {
		runner.Stand(*s.stop)
	}
}

func (s *copier) over() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runner, s.passes = nil, nil
	s.values.Runs(nil, nil)
	s.kept.on.Store(s.next)
}

func (s *copier) present() (*slice.Runner, *passes) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runner, s.passes
}

func (s *copier) Move(on *Stores) {
	s.of.goOnWith(on)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next, s.stop = on, nil
	s.values.Stand("")
	if s.runner == nil {
		s.kept.on.Store(on)
		return
	}
	s.runner.Move(func() { s.kept.on.Store(on) })
}

func (s *copier) Stand(stop native.FanoutStop) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop = &stop
	s.values.Stand(stop.Cause)
	if s.runner != nil {
		s.runner.Stand(stop)
	}
}

func (s *copier) Settle(ctx context.Context) {
	if runner, passes := s.present(); runner != nil {
		passes.stop()
		runner.Settle(ctx)
	}
}

func (s *copier) StorePlace(ctx context.Context) error {
	if runner, passes := s.present(); runner != nil {
		err := runner.StorePlace(ctx)
		if err != nil && !errors.Is(err, slice.ErrEnded) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.passes == passes {
				passes.begin()
			}
			return err
		}
	}
	s.end()
	<-s.ended
	return nil
}

func (s *copier) Listed() bool {
	runner, _ := s.present()
	return runner != nil && runner.Listed()
}

func (s *copier) Followers(topic string) followers.Reading {
	runner, _ := s.present()
	if runner == nil {
		return followers.Reading{}
	}
	return runner.Followers(topic)
}
