package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/fanout/quietlimit"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/privatelist"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const (
	redialWait = time.Second
	answerWait = 5 * time.Second
	standLead  = 5 * time.Second

	// bucketAsk is how often a bucket is asked for. The servers elect a stream's next leader 4 to 9 seconds after the last
	// word of one that died, and a question from before that never gets an answer.
	bucketAsk = time.Second
	// bucketLimit is above that election, so that a connection which is fine is not opened again for it.
	bucketLimit = 10 * time.Second
)

var errOpening = errors.New("still opening")

// Life is how long the connections that were opened together may be used. What was judged on them does
// not hold on the next ones.
type Life struct {
	ctx      context.Context
	lose     context.CancelFunc
	standing context.Context
	replace  context.CancelFunc
	clock    clock.Clock
	until    time.Time
	renew    time.Time
}

// Context ends with the connections, before they close.
func (l *Life) Context() context.Context { return l.ctx }

// Valid reads the clock itself, so it is false from the end on even in a process that was paused and has
// run no timer yet. Ask it right before each use.
func (l *Life) Valid() bool { return l.ctx.Err() == nil && l.clock.Now().Before(l.until) }

// Left is how long the connections still stand.
func (l *Life) Left() time.Duration { return l.until.Sub(l.clock.Now()) }

// Servers are the two connections to the NATS servers of a store. Write receives nothing but the
// answers to what it sent, so no delivery delays one.
type Servers struct{ Write, Read jetstream.JetStream }

// Stores are fan-out's stores on connections that have passed every check. Log and Mailboxes can stand
// on the same servers, which nothing but this package knows. State remembers its unanswered writes, which
// the State of other Stores does not know of. Records, Presences and Agents read the session records, the
// sessions' presences and Legion's registry of its agents. QuietCopies is how many copies the process may have
// open for quiet sessions on the server of Mailboxes.Write.
type Stores struct {
	*Life
	Log, Mailboxes             Servers
	Records, Presences, Agents jetstream.JetStream
	State                      *state.State
	QuietCopies                int

	liveness bus.KeyValue
	private  *privatelist.Reader
}

type answering struct {
	*Life
	server *followers.Server
}

type pair struct {
	write, read *connection
	build       natsversion.HubBuild
}

func (p *pair) servers() (Servers, error) {
	write, err := jetstream.New(p.write.Conn)
	if err != nil {
		return Servers{}, err
	}
	read, err := jetstream.New(p.read.Conn)
	return Servers{Write: write, Read: read}, err
}

func (s *Service) share() float64 { return leastLife + (1-leastLife)*s.draw() }

func (s *Service) newLife(parent context.Context) *Life {
	life := &Life{clock: s.clock}
	life.ctx, life.lose = context.WithCancel(parent)
	life.standing, life.replace = context.WithCancel(life.ctx)
	forget := context.AfterFunc(s.opening, life.replace)
	context.AfterFunc(life.standing, func() { forget() })
	return life
}

func (s *Service) begin(life *Life, own span, until time.Time) error {
	life.until, life.renew = until, own.renew
	left := until.Sub(s.clock.Now())
	if left <= 0 {
		return fmt.Errorf("%w: it was over before its checks were", ErrNoEnd)
	}
	timer := s.clock.AfterFunc(left, life.lose)
	context.AfterFunc(life.ctx, func() { timer.Stop() })
	return nil
}

func (s *Service) keepStoring() {
	for {
		on, ok := keepOpening(s, s.opening, natscred.FanoutUser, s.openStoring)
		if !ok {
			return
		}
		s.running.Go(func() { s.keepAnswering(on) })
		if !s.awaitRenewal(on.Life, s.opening) {
			return
		}
	}
}

func (s *Service) keepAnswering(on *Stores) {
	for {
		next, ok := keepOpening(s, on.standing, natscred.FanoutAnswerUser, func() (*answering, error) { return s.openAnswering(on) })
		if !ok {
			return
		}
		s.mu.Lock()
		last := s.answering
		s.answering = next
		s.mu.Unlock()
		if last != nil {
			last.server.Close()
			last.lose()
		}
		if !s.awaitRenewal(next.Life, on.standing) {
			return
		}
	}
}

func (s *Service) awaitRenewal(life *Life, needed context.Context) bool {
	timer := s.clock.NewTimerAt(life.renew)
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-life.ctx.Done():
	case <-needed.Done():
	}
	return needed.Err() == nil
}

func keepOpening[G any](s *Service, ctx context.Context, user string, open func() (G, error)) (G, bool) {
	for {
		opened, err := open()
		if err != nil && ctx.Err() != nil {
			return opened, false
		}
		s.note(user, err)
		if err == nil {
			return opened, true
		}
		if s.clock.Sleep(ctx, redialWait) != nil {
			return opened, false
		}
	}
}

func (s *Service) note(user string, refusal error) {
	s.mu.Lock()
	last := s.refusals[user]
	s.refusals[user] = refusal
	s.mu.Unlock()
	s.series.opened(user, refusal)
	if refusal != nil && (last == nil || last.Error() != refusal.Error()) {
		s.logger.Warn("fan-out opened no connection and tries again", "user", user, "error", refusal)
	}
}

func (s *Service) refusal(user string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refusals[user]
}

func (s *Service) openStoring() (_ *Stores, err error) {
	life := s.newLife(s.work)
	defer context.AfterFunc(s.opening, life.lose)()
	defer func() {
		if err != nil {
			life.lose()
		}
	}()
	pairs := map[*servers]*pair{}
	var connections []*connection
	for _, at := range s.sets {
		p, err := s.openPair(life, at)
		if err != nil {
			return nil, err
		}
		pairs[at] = p
		connections = append(connections, p.write, p.read)
	}
	share := s.share()
	var first span
	for _, conn := range connections {
		end, err := s.loginEnd(life.ctx, conn, share)
		if err != nil {
			return nil, err
		}
		if first.until.IsZero() || end.until.Before(first.until) {
			first = end
		}
	}
	on, err := s.openStores(life, pairs)
	if err != nil {
		return nil, err
	}
	if err := s.begin(life, first, first.until); err != nil {
		return nil, err
	}
	return on, s.admit(on)
}

func (s *Service) openPair(life *Life, at *servers) (_ *pair, err error) {
	p := &pair{}
	if p.write, p.build, err = s.open(life, at, useWrite); err != nil {
		return nil, err
	}
	var read natsversion.HubBuild
	if p.read, read, err = s.open(life, at, useRead); err != nil {
		return nil, err
	}
	s.noteListed(at, p.build, read)
	return p, nil
}

func (s *Service) open(life *Life, at *servers, use string) (*connection, natsversion.HubBuild, error) {
	conn, err := s.connect(life, at, use)
	if err != nil {
		return nil, natsversion.HubBuild{}, err
	}
	build, err := s.checkBuild(life.ctx, conn.Conn)
	if err != nil {
		return nil, natsversion.HubBuild{}, fmt.Errorf("the %s connection to the servers of the %s: %w", use, at.name, err)
	}
	return conn, build, nil
}

func (s *Service) openStores(life *Life, pairs map[*servers]*pair) (_ *Stores, err error) {
	on := &Stores{Life: life}
	pairOf := func(stream string) (*pair, error) {
		at, err := s.serversOf(stream)
		return pairs[at], err
	}
	bucket := func(name string) (bus.KeyValue, error) {
		p, err := pairOf("KV_" + name)
		if err != nil {
			return bus.KeyValue{}, err
		}
		js, err := bus.JetStreamOn(p.write.Conn)
		if err != nil {
			return bus.KeyValue{}, err
		}
		return answeredAt(life.ctx, func(ctx context.Context) (bus.KeyValue, error) { return bus.OpenKeyValue(ctx, p.write.Conn, js, name) })
	}
	log, err := pairOf(bus.Stream)
	if err != nil {
		return nil, err
	}
	if on.Log, err = log.servers(); err != nil {
		return nil, err
	}
	mailboxes, err := pairOf(native.MailboxStream)
	if err != nil {
		return nil, err
	}
	if on.Mailboxes, err = mailboxes.servers(); err != nil {
		return nil, err
	}
	var held bool
	if on.QuietCopies, held = quietlimit.InForce(s.quiet, s.rule, mailboxes.build); held {
		s.logger.Warn("the server of the mailboxes does not keep each subject's newest number in memory, so fewer copies for quiet sessions are open at once than the setting allows",
			"setting", quietlimit.Setting, "allowed", s.quiet, "in_force", on.QuietCopies, "version", mailboxes.build.Version)
	}
	for name, reads := range map[string]*jetstream.JetStream{
		topology.SessionRecordsBucket: &on.Records, native.PresenceBucket: &on.Presences, bus.LegionAgentBucket: &on.Agents,
	} {
		p, err := pairOf("KV_" + name)
		if err != nil {
			return nil, err
		}
		if *reads, err = jetstream.New(p.read.Conn); err != nil {
			return nil, err
		}
	}
	keys, err := bucket(native.FanoutBucket)
	if err != nil {
		return nil, fmt.Errorf("open the bucket %s: %w", native.FanoutBucket, err)
	}
	on.State = state.New(keys)
	if on.liveness, err = bucket(topology.FanoutLivenessBucket); err != nil {
		return nil, fmt.Errorf("open the bucket %s: %w", topology.FanoutLivenessBucket, err)
	}
	projects, err := pairOf("KV_" + topology.PrivateProjectsBucket)
	if err != nil {
		return nil, err
	}
	on.private = s.privateList(life, projects.read.Conn)
	return on, nil
}

// answeredAt asks once every bucketAsk until an answer comes, and gives the last error after bucketLimit. An earlier
// question still counts when its answer comes late, as from a server under load.
func answeredAt[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	type result struct {
		answer T
		err    error
	}
	limited, end := context.WithTimeout(ctx, bucketLimit)
	defer end()
	again := time.NewTicker(bucketAsk)
	defer again.Stop()
	results := make(chan result, bucketLimit/bucketAsk+1)
	last := result{err: unanswered.ErrLimit}
	for {
		go func() {
			answer, err := unanswered.Ask(limited, answerWait, ask)
			results <- result{answer, err}
		}()
		for waits := true; waits; {
			select {
			case got := <-results:
				if got.err != nil && limited.Err() != nil {
					return last.answer, last.err
				}
				if last = got; !unanswered.Is(got.err) {
					return got.answer, got.err
				}
			case <-again.C:
				waits = false
			case <-limited.Done():
				return last.answer, last.err
			}
		}
	}
}

func (s *Service) serversOf(stream string) (*servers, error) {
	set, err := topology.ServersOf(stream)
	if err != nil {
		return nil, err
	}
	if set == topology.NativeServers {
		return s.sets[len(s.sets)-1], nil
	}
	return s.sets[0], nil
}

func (s *Service) openAnswering(on *Stores) (_ *answering, err error) {
	life := s.newLife(on.ctx)
	defer func() {
		if err != nil {
			life.lose()
		}
	}()
	began := s.clock.Now()
	conn, _, err := s.open(life, s.sets[0], useAnswer)
	if err != nil {
		return nil, err
	}
	own, err := spanOf(began, natsgrant.MailLoginLife, conn.token, s.share())
	if err != nil {
		return nil, err
	}
	until := own.until
	if on.until.Before(until) {
		until = on.until
	}
	if err := s.begin(life, own, until); err != nil {
		return nil, err
	}
	server, err := followers.Serve(conn.Conn, memory{service: s, life: life, on: on})
	if err != nil {
		return nil, err
	}
	return &answering{Life: life, server: server}, nil
}

// Ready is nil while fan-out may store and answer, and otherwise names each login without an open
// connection, with its last refusal.
func (s *Service) Ready() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []error
	lacks := func(user string) {
		missing = append(missing, fmt.Errorf("no open connection as %s: %w", user, cmp.Or(s.refusals[user], errOpening)))
	}
	if s.storing == nil || !s.storing.Valid() {
		lacks(natscred.FanoutUser)
	}
	if s.answering == nil || !s.answering.Valid() {
		lacks(natscred.FanoutAnswerUser)
	}
	return errors.Join(missing...)
}
