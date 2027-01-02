package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyform"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

// Config is what a Driver holds and where it writes. Its sessions are those of Arrangement in the staged day Replay,
// each under its name in each set, and made ones without a topic up to Sessions in all. Of these it takes each one
// whose place in that order leaves Share when divided by Shares.
//
// The sessions sign in to Servers. Send writes to LogServers, which are the same where there are none. LogToken is the
// file with the token of a service that Send shows there, or empty for no login. Clocks are the addresses of the members
// of the run, which hear Word. Without Login no session signs in anywhere, and the servers must let it in as it is.
type Config struct {
	Servers, LogServers []string
	Clocks              []string
	Word                string
	Login               *Login
	Replay              io.Reader
	Arrangement         fanouttest.Arrangement
	Sessions            int
	Share, Shares       int
	Out                 string
	LogToken            string
}

type change struct {
	after time.Duration
	list  fanouttest.ReplayList
}

type stay struct {
	ctx  context.Context
	ends context.CancelFunc
}

var errOver = errors.New("driver: it has ended")

// Driver holds the sessions of its share, here or gone, and writes their record.
type Driver struct {
	cfg      Config
	record   *record
	log      *slog.Logger
	logFile  *os.File
	sessions []*session
	machine  func() (fanouttest.MachineUse, error)
	ends     func() error

	ctx  context.Context
	stop context.CancelFunc
	work sync.WaitGroup

	turn     sync.Mutex
	isPlayed bool
	stay     atomic.Pointer[stay]
	slow     func() <-chan time.Time

	isOver, isHere                 atomic.Bool
	here, signedIn, returning, got atomic.Int64
	failed                         atomic.Pointer[error]
}

// New reads the day and makes the record's files in Config.Out, which must hold none of them yet. No session is here
// until Come.
func New(cfg Config) (*Driver, error) {
	if cfg.Shares == 0 {
		cfg.Shares = 1
	}
	for _, list := range []struct {
		of      string
		servers *[]string
	}{{"servers", &cfg.Servers}, {"log's servers", &cfg.LogServers}} {
		checked, position, reason := natsurl.Check(*list.servers)
		if reason != "" {
			return nil, fmt.Errorf("driver: entry %d of the %s: %s", position, list.of, reason)
		}
		*list.servers = natsurl.Named(checked)
	}
	if len(cfg.LogServers) == 0 {
		cfg.LogServers = cfg.Servers
	}
	if len(cfg.Servers) == 0 {
		return nil, errors.New("driver: there is no server to sign in to")
	}
	if cfg.Share < 0 || cfg.Share >= cfg.Shares {
		return nil, fmt.Errorf("driver: there is no share %d of %d", cfg.Share, cfg.Shares)
	}
	d := &Driver{cfg: cfg, slow: func() <-chan time.Time { return time.After(slowSignIn) }}
	d.ends = sync.OnceValue(d.closes)
	if err := d.casts(); err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	var err error
	if d.record, err = newRecord(cfg.Out); err != nil {
		return nil, fmt.Errorf("driver: %w", err)
	}
	if d.logFile, err = os.Create(filepath.Join(cfg.Out, LogFile)); err != nil {
		return nil, errors.Join(err, d.record.close())
	}
	d.log = slog.New(slog.NewJSONHandler(d.logFile, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d.ctx, d.stop = context.WithCancel(context.Background())
	if d.machine, err = fanouttest.WatchMachine(d.ctx, fanouttest.Cgroup); err != nil {
		d.stop()
		return nil, errors.Join(err, d.record.close(), d.logFile.Close())
	}
	d.work.Go(d.watchesItself)
	if len(cfg.Clocks) > 0 {
		d.work.Go(d.readsClocks)
	}
	return d, nil
}

func (d *Driver) casts() error {
	named, n := map[string]*session{}, 0
	cast := func(name string) (*session, error) {
		if s, isKnown := named[name]; isKnown {
			return s, nil
		}
		isMine := n%d.cfg.Shares == d.cfg.Share
		n++
		if !isMine {
			named[name] = nil
			return nil, nil
		}
		s, err := newSession(d, name)
		if err != nil {
			return nil, err
		}
		s.dials.Store(uint64(n))
		named[name] = s
		d.sessions = append(d.sessions, s)
		return s, nil
	}
	if d.cfg.Replay != nil {
		w, err := fanouttest.ReadWindow(d.cfg.Replay, d.cfg.Arrangement)
		if err != nil {
			return err
		}
		lists := w.Standing
		for _, r := range w.Records {
			if r.List != nil {
				lists = append(lists, *r.List)
			}
		}
		for i, list := range lists {
			for set := range d.cfg.Arrangement.Sets {
				of, err := w.ListIn(set, list)
				if err != nil {
					return err
				}
				s, err := cast(of.Session)
				switch {
				case err != nil:
					return err
				case s == nil:
				case i < len(w.Standing):
					_ = s.takes(of)
				default:
					s.changes = append(s.changes, change{after: of.Time.Sub(w.Start), list: of})
				}
			}
		}
	}
	if d.cfg.Sessions != 0 && n > d.cfg.Sessions {
		return fmt.Errorf("the day has %d sessions in this window, more than the %d asked for", n, d.cfg.Sessions)
	}
	for i := 0; n < d.cfg.Sessions; i++ {
		s, err := cast("driver-" + strconv.Itoa(i))
		if err != nil {
			return err
		}
		if s != nil {
			s.isListed = true
		}
	}
	if len(d.sessions) == 0 {
		return errors.New("no session is asked for: name a staged day, or how many sessions")
	}
	return nil
}

// Come has every session come that has a list now, the first at once and the others evenly over the time over. It
// returns once the last one has started, and not when it has its mail.
func (d *Driver) Come(over time.Duration) error {
	d.turn.Lock()
	defer d.turn.Unlock()
	if now := d.stay.Load(); now == nil || now.ctx.Err() != nil {
		ctx, ends := context.WithCancel(d.ctx)
		d.stay.Store(&stay{ctx, ends})
	}
	if d.isOver.Load() {
		return errOver
	}
	d.isHere.Store(true)
	coming := d.stay.Load().ctx
	began := time.Now()
	err := d.each(func(i int, s *session) error {
		select {
		case <-time.After(time.Until(began.Add(over * time.Duration(i) / time.Duration(len(d.sessions))))):
			return unlessLeft(s.comes())
		case <-coming.Done():
			return nil
		}
	})
	if coming.Err() != nil {
		err = errors.Join(errors.New("driver: the sessions were told to leave before all had come"), err)
	}
	return err
}

// Leave has every session leave and keep its topics, as an agent's does whose program ends, and returns once all have.
func (d *Driver) Leave() error {
	d.endsStay()
	d.turn.Lock()
	defer d.turn.Unlock()
	d.endsStay()
	d.isHere.Store(false)
	err := d.each(func(_ int, s *session) error { s.leaves(); return nil })
	return errors.Join(err, d.record.flush())
}

func unlessLeft(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (d *Driver) endsStay() {
	if now := d.stay.Load(); now != nil {
		now.ends()
	}
}

func (d *Driver) each(do func(i int, s *session) error) error {
	errs := make([]error, len(d.sessions))
	var all sync.WaitGroup
	for i, s := range d.sessions {
		all.Go(func() { errs[i] = do(i, s) })
	}
	all.Wait()
	return errors.Join(errs...)
}

// Forget has every session that was here before lose the record of its topics, as a host does whose disk is gone. At
// its next start it is no new session, and it does not know what it followed. None may be here then.
func (d *Driver) Forget() error {
	d.turn.Lock()
	defer d.turn.Unlock()
	if d.isHere.Load() {
		return errors.New("driver: the sessions are here, and only one that is gone can lose its topics: have them leave first")
	}
	return d.each(func(_ int, s *session) error { s.losesItsTopics(); return nil })
}

// Register registers every session of the driver at the auth service, where Config.Login names a registrar.
func (d *Driver) Register(ctx context.Context) error { return d.cfg.Login.registers(ctx, d.sessions) }

// Play has the sessions change their topics, end and first come when they did on the day, whose play began at began.
func (d *Driver) Play(began time.Time) error {
	d.turn.Lock()
	defer d.turn.Unlock()
	if d.isOver.Load() {
		return errOver
	}
	if d.isPlayed {
		return errors.New("driver: the day is played already")
	}
	d.isPlayed = true
	for _, s := range d.sessions {
		if len(s.changes) > 0 {
			d.work.Go(func() { s.plays(began) })
		}
	}
	return nil
}

// Send writes each messages to each session of the driver, also one that is gone, and returns once the log has all.
func (d *Driver) Send(ctx context.Context, each int) error {
	d.turn.Lock()
	defer d.turn.Unlock()
	if d.isOver.Load() {
		return errOver
	}
	options := []nats.Option{nats.Name("driver")}
	switch {
	case d.cfg.LogToken != "":
		login, _ := natscred.Service(natscred.ServiceFile(d.cfg.LogToken, "-log-token"))
		options = append(options, login)
	case d.cfg.Login != nil && slices.Equal(d.cfg.LogServers, d.cfg.Servers):
		return errors.New("driver: the servers of a run with -auth ask for a login, and send has none: name the token of a service that may write there with -log-token, or have another program write the mail")
	}
	conn, err := nats.Connect(strings.Join(d.cfg.LogServers, ","), options...)
	if err != nil {
		return fmt.Errorf("driver: %w", err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return fmt.Errorf("driver: %w", err)
	}
	for range each {
		for some := range slices.Chunk(d.sessions, sentAtOnce) {
			if err := d.sends(ctx, js, some); err != nil {
				return fmt.Errorf("driver: %w", err)
			}
		}
	}
	return d.record.flush()
}

const (
	sentAtOnce = 1000
	sentWithin = time.Minute
)

func (d *Driver) sends(ctx context.Context, js jetstream.JetStream, to []*session) error {
	ctx, stop := context.WithTimeoutCause(ctx, sentWithin, fmt.Errorf("the log has not answered within %s", sentWithin))
	defer stop()
	answers, ids := make([]jetstream.PubAckFuture, len(to)), make([]string, len(to))
	for i, s := range to {
		name, topic := "driver-"+id.New(), contracts.LegacyAgentSubject(s.name)
		body, err := json.Marshal(listenerwire.Envelope{
			EventID: name, Source: "agent", SourceEventID: name, Topic: topic, DedupeKey: name, IssuedAt: time.Now().UnixMilli(), PayloadSummary: name, TraceID: name,
		})
		if err != nil {
			return err
		}
		frame, _ := copyrules.ReadStoredFrame(topic, body)
		form, err := copyform.Read(copyform.Message{Seq: 1, Frame: frame}, topic)
		if err != nil {
			return err
		}
		ids[i] = form.ID()
		if answers[i], err = js.PublishAsync(topic, body); err != nil {
			return fmt.Errorf("send to %s: %w", s.name, err)
		}
	}
	errs := make([]error, len(to))
	var all sync.WaitGroup
	for i, answer := range answers {
		all.Go(func() {
			select {
			case stored := <-answer.Ok():
				d.record.sent.line(to[i].name, stored.Sequence, time.Now(), ids[i])
			case err := <-answer.Err():
				errs[i] = fmt.Errorf("send to %s: %w", to[i].name, err)
			case <-ctx.Done():
				errs[i] = fmt.Errorf("send to %s: %w", to[i].name, context.Cause(ctx))
			}
		})
	}
	all.Wait()
	return cmp.Or(errs...)
}

// State is how a driver stands. Here are the sessions that are signed in or trying to, SignedIn every time that the
// service stored the first list of one, Returning those that came back and whose last receipt is not answered yet, and
// Got every time that a host got a message. Each session that is here got a message that has the number Reached in the
// log or a later one.
type State struct {
	Sessions  int    `json:"sessions"`
	Here      int64  `json:"here"`
	SignedIn  int64  `json:"signed_in"`
	Returning int64  `json:"returning"`
	Got       int64  `json:"got"`
	Reached   uint64 `json:"reached"`
	Failed    string `json:"failed,omitempty"`
}

// State reads how d stands, and has the files hold all that was written until then.
func (d *Driver) State() State {
	d.fails(d.record.flush())
	state := State{Sessions: len(d.sessions), Here: d.here.Load(), SignedIn: d.signedIn.Load(), Returning: d.returning.Load(), Got: d.got.Load(), Reached: d.reached()}
	if err := d.failed.Load(); err != nil {
		state.Failed = (*err).Error()
	}
	return state
}

func (d *Driver) reached() uint64 {
	least, isAny := uint64(math.MaxUint64), false
	for _, s := range d.sessions {
		if at, isHere := s.reached(); isHere {
			least, isAny = min(least, at), true
		}
	}
	if !isAny {
		return 0
	}
	return least
}

func (d *Driver) fails(err error) {
	if err != nil {
		d.failed.CompareAndSwap(nil, &err)
	}
}

// End has every session leave, and closes the record. A second call returns what the first one did.
func (d *Driver) End() error { return d.ends() }

func (d *Driver) closes() error {
	d.isOver.Store(true)
	left := d.Leave()
	d.stop()
	d.work.Wait()
	machine, unmeasured := d.machine()
	err := d.record.close()
	if err == nil {
		err = d.record.whole(MachineFile, machine)
	}
	err = errors.Join(left, unmeasured, err, d.logFile.Close())
	if first := d.failed.Load(); first != nil {
		err = errors.Join(*first, err)
	}
	return err
}

const (
	lookEvery   = 10 * time.Millisecond
	clocksEvery = 10 * time.Second
)

func (d *Driver) watchesItself() {
	var most time.Duration
	for second := time.Now(); d.ctx.Err() == nil; {
		due := time.Now().Add(lookEvery)
		time.Sleep(lookEvery)
		most = max(most, time.Since(due))
		if time.Since(second) >= time.Second {
			d.record.late.line(time.Now(), most)
			d.fails(d.record.flush())
			second, most = time.Now(), 0
		}
	}
}

func (d *Driver) readsClocks() {
	for d.ctx.Err() == nil {
		reading, err := fanouttest.ReadClocks(d.ctx, d.cfg.Word, d.cfg.Clocks)
		switch {
		case err == nil:
			d.record.clocks.object(reading)
		case d.ctx.Err() == nil:
			d.fails(err)
		}
		select {
		case <-time.After(clocksEvery):
		case <-d.ctx.Done():
		}
	}
}
