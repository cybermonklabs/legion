package nativeclient

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Times are the periods and limits of a session. A zero field has its value of DefaultTimes.
//
// Repeat is the wait before a call without an answer goes again, and doubles up to RepeatMost. PauseLeast is
// the shortest wait after an answer that names one. ClaimMost is the longest wait between two claims of the
// session's own accord, and ClaimQuiet how long after the last one the next goes at once. ClaimLate is how long
// a claim can still be on its way, and a heartbeat's time. ReadAnew is how old the last read from the first
// message is when a push brings the next one. LossWithin is when the host hears at the latest that a role is
// lost. Still is after how long a role that does not move is told and logged.
//
// Heartbeat is the period of the session's heartbeat, HeartbeatAnswer how long one waits for its answer, and
// HeartbeatMost the longest pause before one that was not taken goes again. The last two together part two
// heartbeats at most while none is taken, and the read service counts on 40 seconds.
//
// Dial bounds one whole dial. A connection that stood for less than Lasting counts as a dial that failed. End
// is how long an end, or a release, waits for the host's answers and their receipts, and Farewell how long an
// end then waits for the answer to the session's last heartbeat.
type Times struct {
	Repeat, RepeatMost                        time.Duration
	PauseLeast                                time.Duration
	ClaimMost, ClaimQuiet                     time.Duration
	ClaimLate                                 time.Duration
	ReadAnew                                  time.Duration
	LossWithin                                time.Duration
	Still                                     time.Duration
	Heartbeat, HeartbeatAnswer, HeartbeatMost time.Duration
	Dial, Lasting                             time.Duration
	End, Farewell                             time.Duration
}

// DefaultTimes are the times that the shared rules of role mail name.
func DefaultTimes() Times {
	return Times{
		Repeat: 5 * time.Second, RepeatMost: 5 * time.Minute, PauseLeast: time.Second,
		ClaimMost: time.Minute, ClaimQuiet: time.Minute, ClaimLate: 12 * time.Minute, ReadAnew: time.Minute,
		LossWithin: 5 * time.Second, Still: 2 * time.Minute,
		Heartbeat: 90 * time.Second, HeartbeatAnswer: 10 * time.Second, HeartbeatMost: 30 * time.Second,
		Dial: 20 * time.Second, Lasting: 10 * time.Second, End: 10 * time.Second, Farewell: 5 * time.Second,
	}
}

func (t Times) withDefaults() Times {
	d := DefaultTimes()
	for _, f := range []struct{ own, standard *time.Duration }{
		{&t.Repeat, &d.Repeat}, {&t.RepeatMost, &d.RepeatMost}, {&t.PauseLeast, &d.PauseLeast}, {&t.ClaimMost, &d.ClaimMost},
		{&t.ClaimQuiet, &d.ClaimQuiet}, {&t.ClaimLate, &d.ClaimLate}, {&t.ReadAnew, &d.ReadAnew}, {&t.LossWithin, &d.LossWithin},
		{&t.Still, &d.Still}, {&t.Heartbeat, &d.Heartbeat}, {&t.HeartbeatAnswer, &d.HeartbeatAnswer},
		{&t.HeartbeatMost, &d.HeartbeatMost}, {&t.Dial, &d.Dial}, {&t.Lasting, &d.Lasting}, {&t.End, &d.End}, {&t.Farewell, &d.Farewell},
	} {
		*f.own = cmp.Or(*f.own, *f.standard)
	}
	return t
}

// Config is what a Session is started with.
//
// Session is the session's id, and ClientInstanceID names this process of it: a new one for each start of the
// program. PreviousSession is the session that this one replaces in the same process, or empty. Roles are the
// roles that the host wants from the start. Presence is what the session's heartbeat says of it. The session
// sets the two ids. It is called for each heartbeat and returns at once: while it does not, no heartbeat goes
// out. Clock and Log are clock.Real and slog.Default where they are nil.
type Config struct {
	Session          string
	ClientInstanceID string
	PreviousSession  string
	Roles            []Role
	Host             Host
	Rights           Rights
	Dial             Dial
	Presence         func() native.Presence
	Times            Times
	Clock            clock.Clock
	Log              *slog.Logger
}

// Session is a session of an agent on the native path: it stays present, holds the roles that its host
// wants and gives the host their mail. It ends by End or Close alone.
type Session struct {
	cfg    Config
	clock  clock.Clock
	times  Times
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup
	turn   chan struct{} // the rights or the end have changed

	mu          sync.Mutex
	roles       map[Role]*holder
	rights      Rights
	changes     int // counts the rights that SetRights gave
	link        *link
	ending      bool
	finished    map[*holder]bool
	allDone     chan struct{}
	shown       bool            // a heartbeat with a presence has gone
	saidEnd     bool            // the last one has
	beatRefused string          // why the last heartbeat was refused or could not be written, or empty
	repairs     map[string]bool // the parts of the presence that the log says are repaired
}

// Start starts a session. It refuses an id that the contracts do not allow before it sends anything.
func Start(cfg Config) (*Session, error) {
	switch {
	case !native.ValidNativeSessionID(cfg.Session):
		return nil, fmt.Errorf("nativeclient: %q is not a session id of the native path", cfg.Session)
	case cfg.PreviousSession != "" && !native.ValidNativeSessionID(cfg.PreviousSession):
		return nil, fmt.Errorf("nativeclient: %q is not a session id of the native path", cfg.PreviousSession)
	case cfg.ClientInstanceID == "":
		return nil, errors.New("nativeclient: a session needs an id of its process")
	case cfg.Host == nil || cfg.Dial == nil || cfg.Presence == nil:
		return nil, errors.New("nativeclient: a session needs a host, a dial and a presence")
	}
	if _, err := native.PresenceKey(cfg.Session, cfg.ClientInstanceID); err != nil {
		return nil, err
	}
	for _, role := range cfg.Roles {
		if err := checkRole(role); err != nil {
			return nil, err
		}
	}
	s := &Session{
		cfg: cfg, clock: cfg.Clock, times: cfg.Times.withDefaults(), log: cfg.Log, turn: make(chan struct{}, 1),
		roles: map[Role]*holder{}, rights: cfg.Rights, finished: map[*holder]bool{}, allDone: make(chan struct{}),
		repairs: map[string]bool{},
	}
	if s.clock == nil {
		s.clock = clock.Real()
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With("session", cfg.Session)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	for _, role := range cfg.Roles {
		_ = s.Claim(role, false)
	}
	s.work.Go(s.stayConnected)
	return s, nil
}

func checkRole(r Role) error {
	if _, err := native.RoleMailboxSubject(r.Project, r.Name); err != nil {
		return fmt.Errorf("nativeclient: %w", err)
	}
	return nil
}

// spread is d, longer by a random part of up to a quarter, so that sessions do not call in step.
func (s *Session) spread(d time.Duration) time.Duration {
	return d + time.Duration(rand.Int64N(int64(d)/4+1))
}

// holder is the loop of role, which it starts where there is none. It returns nil once the session has
// ended: Close waits for the loops, and none may start while it does.
func (s *Session) holder(role Role) *holder {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil
	}
	if h := s.roles[role]; h != nil {
		return h
	}
	h := newHolder(s, role)
	s.roles[role] = h
	if s.ending {
		h.post(h.finish)
	} else if l := s.link; l != nil {
		h.post(func() { h.connected(l, false) })
	} else if s.rights.Context == "" {
		h.post(func() { h.given(false) })
	}
	s.work.Go(h.run)
	s.work.Go(func() { h.row.serve(s.ctx) })
	return h
}

func (s *Session) holders() []*holder {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]*holder, 0, len(s.roles))
	for _, h := range s.roles {
		all = append(all, h)
	}
	slices.SortFunc(all, func(a, b *holder) int {
		return cmp.Or(cmp.Compare(a.role.Project, b.role.Project), cmp.Compare(a.role.Name, b.role.Name))
	})
	return all
}

// Claim asks for a role, which the host then holds until it releases it or hears WordLost. After that
// word only another Claim brings it back, or one that had no answer yet: WordHeld can follow WordLost.
// byForce takes the role from whoever holds it at that moment. It fails once End or Close was called.
func (s *Session) Claim(role Role, byForce bool) error {
	if err := checkRole(role); err != nil {
		return err
	}
	s.mu.Lock()
	ending := s.ending
	s.mu.Unlock()
	h := s.holder(role)
	if ending || h == nil {
		return errEnded
	}
	h.post(func() { h.claimed(byForce) })
	return nil
}

var errEnded = errors.New("nativeclient: the session is ending or has ended")

// Release gives a role up, so that another session can take it. It returns at once. The role goes once the
// host has answered the items of it that it has and the service has taken the receipts, and after Times.End
// at the latest.
func (s *Session) Release(role Role) { s.giveUp(role, native.RoleReleaseModeRelease) }

// HandBack gives a role back in the same way: it becomes free after a while, in which this session can
// claim it again.
func (s *Session) HandBack(role Role) { s.giveUp(role, native.RoleReleaseModeHandBack) }

func (s *Session) giveUp(role Role, mode string) {
	s.mu.Lock()
	h := s.roles[role]
	s.mu.Unlock()
	if h != nil {
		h.post(func() { h.released(mode) })
	}
}

// Status is what the session knows of each role that its host has named, in the order of their names.
func (s *Session) Status() []RoleStatus {
	holders := s.holders()
	all := make([]RoleStatus, 0, len(holders))
	for _, h := range holders {
		all = append(all, h.currentStatus())
	}
	return all
}

// SetRights gives the session what a new sign-in gave it. Where the rights are other ones, the session
// goes on over a new connection, and nothing of the old one goes over to it. Where they are the same, the
// connection stays, and the next one signs in with the new options.
func (s *Session) SetRights(rights Rights) {
	s.mu.Lock()
	same := rights.Context == s.rights.Context && rights.Authority == s.rights.Authority
	s.rights = rights
	if !same {
		s.changes++
	}
	s.mu.Unlock()
	if !same {
		s.nudge()
	}
}

func (s *Session) nudge() {
	select {
	case s.turn <- struct{}{}:
	default:
	}
}

func (s *Session) present() (Rights, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rights, s.changes
}

// stayConnected dials a connection under the present rights whenever there is none, until the session
// ends.
func (s *Session) stayConnected() {
	last, tries, given := -1, 0, true
	for s.ctx.Err() == nil {
		rights, change := s.present()
		if has := rights.Context != ""; has != given {
			given = has
			for _, h := range s.holders() {
				h.post(func() { h.given(has) })
			}
			if !has {
				s.log.Error("the session has no rights, so none of its roles gets mail")
				s.cfg.Host.Tell(Word{Kind: WordNoRights})
			}
		}
		if !given {
			s.await(nil, 0)
			continue
		}
		lost := make(chan error, 1)
		l := &link{s: s, rights: rights, failures: map[string]bool{}}
		ctx, cancel := s.clock.WithTimeout(s.ctx, s.times.Dial)
		conn, err := s.cfg.Dial(ctx, rights, Events{
			Push: s.pushed,
			Lost: func(err error) {
				select {
				case lost <- err:
				default:
				}
			},
			Failed: func(err error) { l.warnOnce("NATS reports an error", err) },
		})
		cancel()
		if err != nil {
			if s.ctx.Err() == nil {
				s.log.Warn("the session cannot connect", "error", err)
			}
			s.await(nil, s.quickWait(tries))
			tries++
			continue
		}
		l.conn = conn
		began, broken := s.clock.Now(), false
		s.up(l, last >= 0 && change != last)
		last = change
		for s.ctx.Err() == nil {
			if err, broken = s.await(lost, 0); broken {
				s.log.Info("the session's connection is lost", "error", err)
				break
			}
			if _, now := s.present(); now != change {
				break
			}
		}
		lasted := s.clock.Now().Sub(began) >= s.times.Lasting
		s.down(l, lasted)
		switch {
		case lasted:
			tries = 0
		case broken:
			s.await(nil, s.quickWait(tries))
			tries++
		}
	}
}

// await waits for a turn, for the loss of the connection, for d where it is not 0, or for the end.
func (s *Session) await(lost <-chan error, d time.Duration) (err error, broken bool) {
	var over <-chan time.Time
	if d > 0 {
		timer := s.clock.NewTimer(d)
		defer timer.Stop()
		over = timer.C()
	}
	select {
	case err = <-lost:
		return err, true
	case <-s.turn:
	case <-over:
	case <-s.ctx.Done():
	}
	return nil, false
}

// quickWait is the wait before the session's own calls go again: a second at least, random, growing,
// and never longer than Times.HeartbeatMost.
func (s *Session) quickWait(tries int) time.Duration {
	most := doubled(4*time.Second, tries, s.times.HeartbeatMost)
	return min(most, time.Second+time.Duration(rand.Int64N(int64(most))))
}

// up lets every role go on over l, once the session's heartbeat is on its way.
func (s *Session) up(l *link, changed bool) {
	ctx, cancel := context.WithCancel(s.ctx)
	l.stop = cancel
	sent := make(chan struct{})
	l.work.Go(func() { s.beat(ctx, l, sent) })
	<-sent
	s.mu.Lock()
	s.link = l
	holders := make([]*holder, 0, len(s.roles))
	for _, h := range s.roles {
		holders = append(holders, h)
	}
	s.mu.Unlock()
	for _, h := range holders {
		h.post(func() { h.connected(l, changed) })
	}
	l.work.Go(func() { s.tick(ctx) })
}

func (s *Session) down(l *link, lasted bool) {
	s.mu.Lock()
	s.link = nil
	s.mu.Unlock()
	l.stop()
	l.conn.Close()
	for _, h := range s.holders() {
		h.post(func() { h.disconnected(lasted) })
	}
	l.work.Wait()
}

func (s *Session) pushed(body []byte) {
	push, err := native.DecodeRolePush(body)
	if err != nil {
		s.log.Warn("a push cannot be read", "error", err)
		return
	}
	for _, h := range s.holders() {
		if h.role.Name == push.Role {
			h.post(func() { h.pushed(push.HolderEpoch) })
		}
	}
}

func (s *Session) roleEnded(h *holder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished[h] = true
	if len(s.finished) == len(s.roles) {
		select {
		case <-s.allDone:
		default:
			close(s.allDone)
		}
	}
}

// End ends the session in order. It starts no item any more, waits for the host's answers to those that
// it has and for their receipts, says goodbye, and releases no role: a later session of the agent takes
// them over at once. It ends within Times.End and Times.Farewell together, or by the deadline of ctx where
// that is sooner. The goodbye keeps a share of that time, since without it the agent's next session waits
// until this one no longer counts as live. It ends in Close, so no method of the host may call it. A
// second End waits for the first one, or cuts it off by its own ctx.
func (s *Session) End(ctx context.Context) {
	wait, farewell := s.times.End, s.times.Farewell
	if by, ok := ctx.Deadline(); ok {
		left := by.Sub(s.clock.Now())
		farewell = min(farewell, left/2)
		wait = min(wait, left-farewell)
	}
	s.mu.Lock()
	first := !s.ending
	s.ending = true
	none := len(s.roles) == 0
	s.mu.Unlock()
	defer s.Close()
	if !first {
		select {
		case <-ctx.Done():
		case <-s.ctx.Done():
		}
		return
	}
	for _, h := range s.holders() {
		h.post(h.finish)
	}
	if !none {
		s.within(ctx, wait, s.allDone)
	}
	s.farewell(ctx, farewell)
}

func (s *Session) within(ctx context.Context, d time.Duration, done <-chan struct{}) {
	timer := s.clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C():
	case <-ctx.Done():
	case <-s.ctx.Done():
	}
}

// Close ends the session at once, as a crash would. Whatever the host still has comes again to the next
// holder of its role. It waits for the calls of the host that run, so no method of the host may call it.
func (s *Session) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.work.Wait()
}

// link is one connection with the rights under which it stands.
type link struct {
	s      *Session
	conn   Connection
	rights Rights
	stop   context.CancelFunc
	work   sync.WaitGroup

	mu       sync.Mutex
	failures map[string]bool // those that the log has
}

// warnOnce logs an error of the connection once, since a call that cannot go out fails at every try.
func (l *link) warnOnce(what string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if why := err.Error(); !l.failures[why] {
		l.failures[why] = true
		l.s.log.Warn(what, "error", why)
	}
}

func (l *link) call(verb string, body []byte) (Pending, error) {
	subject, err := native.RoleCallSubject(verb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if l.s.saidEnd {
		return nil, errEnded
	}
	return l.conn.Send(subject, nats.Header{native.RoleAuthorityHeader: {l.rights.Authority}}, body, newRequestID())
}
