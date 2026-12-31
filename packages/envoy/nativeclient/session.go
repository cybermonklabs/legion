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
// Dial bounds one whole dial. A connection that stood for less than Lasting counts as a dial that failed.
// Redial is the longest pause before the first new dial, and before a heartbeat that was not taken goes again
// for the first time. It doubles up to HeartbeatMost. PutOff is the pause after the host's last
// answer for a role, before the first item that it has put off comes again.
//
// End is how long a release, or an end whose ctx has no deadline, waits for the host's answers and their receipts.
// Farewell is the longest wait of an end for the answer to the session's last heartbeat. Where ctx has a deadline, a
// session with mail of its own waits for that answer, and for the one to the end of its list, as long as time is left.
type Times struct {
	Repeat, RepeatMost                        time.Duration
	PauseLeast                                time.Duration
	ClaimMost, ClaimQuiet                     time.Duration
	ClaimLate                                 time.Duration
	ReadAnew                                  time.Duration
	LossWithin                                time.Duration
	Still                                     time.Duration
	Heartbeat, HeartbeatAnswer, HeartbeatMost time.Duration
	Dial, Redial, Lasting                     time.Duration
	PutOff                                    time.Duration
	End, Farewell                             time.Duration
}

// DefaultTimes are the times that the shared rules of role mail name.
func DefaultTimes() Times {
	return Times{
		Repeat: 5 * time.Second, RepeatMost: 5 * time.Minute, PauseLeast: time.Second,
		ClaimMost: time.Minute, ClaimQuiet: time.Minute, ClaimLate: 12 * time.Minute, ReadAnew: time.Minute,
		LossWithin: 5 * time.Second, Still: 2 * time.Minute,
		Heartbeat: 90 * time.Second, HeartbeatAnswer: 10 * time.Second, HeartbeatMost: 30 * time.Second,
		Dial: 20 * time.Second, Redial: 4 * time.Second, Lasting: 10 * time.Second, PutOff: 5 * time.Second,
		End: 10 * time.Second, Farewell: 5 * time.Second,
	}
}

func (t Times) withDefaults() Times {
	d := DefaultTimes()
	for _, f := range []struct{ own, standard *time.Duration }{
		{&t.Repeat, &d.Repeat}, {&t.RepeatMost, &d.RepeatMost}, {&t.PauseLeast, &d.PauseLeast}, {&t.ClaimMost, &d.ClaimMost},
		{&t.ClaimQuiet, &d.ClaimQuiet}, {&t.ClaimLate, &d.ClaimLate}, {&t.ReadAnew, &d.ReadAnew}, {&t.LossWithin, &d.LossWithin},
		{&t.Still, &d.Still}, {&t.Heartbeat, &d.Heartbeat}, {&t.HeartbeatAnswer, &d.HeartbeatAnswer},
		{&t.HeartbeatMost, &d.HeartbeatMost}, {&t.Dial, &d.Dial}, {&t.Redial, &d.Redial}, {&t.Lasting, &d.Lasting},
		{&t.PutOff, &d.PutOff}, {&t.End, &d.End}, {&t.Farewell, &d.Farewell},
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
// out. Clock and Log are clock.Real and slog.Default where they are nil. Mail is what the host has stored of the
// session's own mail, and Host is a SessionMailHost then. Where it is nil, the session takes no mail of its own.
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
	Mail             *SessionMail
}

// ErrNoEnd says that End did not end the list of the session's topics, since a Stop or a Close came before it.
var ErrNoEnd = errors.New("nativeclient: the session was stopped before, so its topics stay")

// Session is a session of an agent on the native path: it stays present, holds the roles that its host
// wants, takes in its own mail where Config.Mail says so, and gives the host their mail and its own. It ends by
// Stop, End or Close alone.
type Session struct {
	cfg    Config
	clock  clock.Clock
	times  Times
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup
	turn   chan struct{}
	beaten chan struct{}
	linked chan struct{}
	said   chan struct{}
	words  []Word
	mail   *ownMail

	sending sync.Mutex

	mu          sync.Mutex
	roles       map[Role]*holder
	rights      Rights
	changes     int
	link        *link
	ending      bool
	finished    map[*holder]bool
	rolesUntil  time.Time
	endsBy      time.Time
	shortened   chan struct{}
	allDone     chan struct{}
	shown       bool
	leaving     bool
	saidEnd     bool
	forGood     bool
	openBeat    chan struct{}
	openAtEnd   chan struct{}
	beatRefused string
	silentSince time.Time
	repairs     map[string]bool
	lastShown   *native.Presence
}

// Start starts a session. It refuses an id that the contracts do not allow before it sends anything.
func Start(cfg Config) (*Session, error) {
	switch {
	case cfg.PreviousSession != "" && !native.ValidNativeSessionID(cfg.PreviousSession):
		return nil, fmt.Errorf("nativeclient: %q is not a session id of the native path", cfg.PreviousSession)
	case cfg.ClientInstanceID == "":
		return nil, errors.New("nativeclient: a session needs an id of its process")
	case cfg.Host == nil || cfg.Dial == nil || cfg.Presence == nil:
		return nil, errors.New("nativeclient: a session needs a host, a dial and a presence")
	}
	mailHost, takesMail := cfg.Host.(SessionMailHost)
	switch {
	case cfg.Mail != nil && !takesMail:
		return nil, errors.New("nativeclient: a session with mail of its own needs a SessionMailHost")
	case cfg.Mail != nil && cfg.Mail.ListConfirmedAt.IsZero():
		return nil, errors.New("nativeclient: a session with mail of its own needs the time since when mail can be missing")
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
		cfg: cfg, clock: cfg.Clock, times: cfg.Times.withDefaults(), log: cfg.Log, turn: make(chan struct{}, 1), beaten: make(chan struct{}, 1), linked: make(chan struct{}, 1), said: make(chan struct{}, 1),
		roles: map[Role]*holder{}, rights: cfg.Rights, finished: map[*holder]bool{}, allDone: make(chan struct{}), shortened: make(chan struct{}, 1),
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
	if cfg.Mail != nil {
		s.mail = newOwnMail(s, *cfg.Mail, mailHost)
		s.work.Go(s.mail.run)
		s.work.Go(s.mail.serve)
	}
	for _, role := range cfg.Roles {
		_ = s.Claim(role, false)
	}
	s.work.Go(s.stayConnected)
	s.work.Go(s.watchHeartbeat)
	s.work.Go(s.tellWords)
	return s, nil
}

func checkRole(r Role) error {
	if _, err := native.RoleMailboxSubject(r.Project, r.Name); err != nil {
		return fmt.Errorf("nativeclient: %w", err)
	}
	return nil
}

func (s *Session) spread(d time.Duration) time.Duration {
	return d + time.Duration(rand.Int64N(int64(d)/4+1))
}

func (s *Session) holder(role Role) *holder {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ending || s.ctx.Err() != nil {
		return nil
	}
	if h := s.roles[role]; h != nil {
		return h
	}
	h := newHolder(s, role)
	s.roles[role] = h
	if l := s.link; l != nil {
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
// After a Release or HandBack that has gone out and has no answer yet, the claim waits for that answer.
// byForce takes the role from whoever holds it at that moment. Claim fails once End or Close was called.
func (s *Session) Claim(role Role, byForce bool) error {
	if err := checkRole(role); err != nil {
		return err
	}
	h := s.holder(role)
	if h == nil {
		return errEnded
	}
	h.post(func() { h.claimed(byForce) })
	return nil
}

var (
	errEnded = errors.New("nativeclient: the session is ending or has ended")
	errOver  = errors.New("nativeclient: no more requests go out over this connection")
)

// Release gives a role up, so that another session can take it. It returns at once. The role goes once the
// host has answered the items of it that it has and the service has taken the receipts, and after Times.End
// at the latest. The receipts that go out at once over a new connection have Times.Repeat there, also beyond that
// end. The host gets no further item and hears nothing more of the hold that it gives up, except what is on its way
// to Give or Tell at that moment: it answers such an item, and ignores a WordHeld, WordPending or WordLost of a role
// that it has given up.
func (s *Session) Release(role Role) { s.giveUp(role, native.RoleReleaseModeRelease) }

// HandBack gives a role back in the same way: it becomes free after a while, in which this session can
// claim it again.
func (s *Session) HandBack(role Role) { s.giveUp(role, native.RoleReleaseModeHandBack) }

func (s *Session) giveUp(role Role, mode string) {
	s.mu.Lock()
	h := s.roles[role]
	s.mu.Unlock()
	if h != nil {
		h.row.hush()
		h.post(func() {
			h.released(mode)
			h.row.listen()
		})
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
// connection stays, and the next one signs in with the new options. It answers a WordRightsWanted in both cases.
func (s *Session) SetRights(rights Rights) {
	s.mu.Lock()
	same := rights.Context == s.rights.Context && rights.Authority == s.rights.Authority
	s.rights = rights
	if !same {
		s.changes++
		for _, h := range s.roles {
			h.row.stop()
		}
		if s.mail != nil {
			s.mail.cut(s.changes)
		}
	}
	s.mu.Unlock()
	switch {
	case !same:
		s.nudge()
	case s.mail != nil:
		s.mail.renewed(rights)
	}
}

// Change hands on changes of topics that the host has stored, in the order in which it has stored them. A change
// whose id the session has already is passed over, and a session without Config.Mail takes none.
func (s *Session) Change(changes ...TopicChange) {
	if s.mail != nil {
		changes = slices.Clone(changes)
		s.mail.post(func() { s.mail.changes(changes) })
	}
}

// MailStatus is how the session's own mail stands, the zero value for a session without Config.Mail.
func (s *Session) MailStatus() SessionMailStatus {
	if s.mail == nil {
		return SessionMailStatus{}
	}
	return s.mail.status()
}

func (s *Session) tell(w Word) {
	s.mu.Lock()
	s.words = append(s.words, w)
	s.mu.Unlock()
	select {
	case s.said <- struct{}{}:
	default:
	}
}

func (s *Session) tellWords() {
	for s.ctx.Err() == nil {
		s.mu.Lock()
		words := s.words
		s.words = nil
		s.mu.Unlock()
		for _, w := range words {
			s.callsHost("Tell "+string(w.Kind), func() { s.cfg.Host.Tell(w) })
		}
		select {
		case <-s.said:
		case <-s.ctx.Done():
		}
	}
}

func (s *Session) callsHost(method string, call func()) {
	since, returned := s.clock.Now(), make(chan struct{})
	s.work.Go(func() {
		timer := s.clock.NewTimer(s.times.Still)
		defer timer.Stop()
		select {
		case <-returned:
		case <-timer.C():
			s.log.Error("the host does not return", "method", method, "since", since)
		}
	})
	call()
	close(returned)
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

func (s *Session) stayConnected() {
	last, tries, given := -1, 0, true
	for s.ctx.Err() == nil {
		rights, change := s.present()
		if has := rights.Context != ""; has != given {
			given = has
			for _, h := range s.holders() {
				h.post(func() { h.given(has) })
			}
			if s.mail != nil {
				s.mail.post(func() { s.mail.given(has) })
			}
			if !has {
				s.log.Error("the session has no rights, so none of its roles gets mail")
				s.tell(Word{Kind: WordNoRights})
			}
		}
		if !given {
			s.await(nil, 0)
			continue
		}
		lost := make(chan error, 1)
		l := &link{s: s, rights: rights, change: change, failures: map[string]bool{}}
		events := Events{
			Push: s.pushed,
			Lost: func(err error) {
				select {
				case lost <- err:
				default:
				}
			},
			Failed: func(err error) { l.warnOnce("NATS reports an error", err) },
		}
		if s.mail != nil {
			events.Live = func(header nats.Header, body []byte) {
				s.mail.post(func() { s.mail.arrives(liveText{l, header, body}) })
			}
		}
		ctx, cancel := s.clock.WithTimeout(s.ctx, s.times.Dial)
		conn, err := s.cfg.Dial(ctx, rights, events)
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

func (s *Session) quickWait(tries int) time.Duration {
	most := doubled(s.times.Redial, tries, s.times.HeartbeatMost)
	return min(most, time.Second+time.Duration(rand.Int64N(int64(most))))
}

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
	select {
	case s.linked <- struct{}{}:
	default:
	}
	for _, h := range holders {
		h.post(func() { h.connected(l, changed) })
	}
	if s.mail != nil {
		s.mail.post(func() { s.mail.connected(l) })
	}
	l.work.Go(func() { s.tick(ctx) })
}

func (s *Session) down(l *link, lasted bool) {
	s.mu.Lock()
	s.link = nil
	s.mu.Unlock()
	l.stop()
	for _, h := range s.holders() {
		h.row.stop()
		h.post(func() { h.disconnected(lasted) })
	}
	if s.mail != nil {
		s.mail.post(s.mail.disconnected)
	}
	l.conn.Close()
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

// Stop stops the program in order. It starts no item any more, waits for the host's answers to those that it has
// and for their receipts, says goodbye, and releases no role: a later session of the agent takes them over at
// once. The topics of the session's own mail stay, so that mail waits for its next program. It ends by the
// deadline of ctx, or within Times.End and Times.Farewell together where ctx has none. The goodbye keeps a share
// of that time and goes again until it is answered or the time is over, since without it the agent's next session
// waits until this one no longer counts as live. It ends in Close, so no method of the host may call it, and one
// that does not return holds it up beyond every bound.
//
// A second Stop or End waits for the first one, or cuts it off when its own ctx is cancelled. A sooner deadline of
// its ctx shortens the first one, and the goodbye keeps its share of what is left. A later one changes nothing.
func (s *Session) Stop(ctx context.Context) { s.ends(ctx, false) }

// End ends the session for good: it does what Stop does, and ends the list of the session's topics too, so the
// service keeps no mail for it any more. For a session without Config.Mail the two are the same. During and
// after a Stop, and after a Close, it ends no list and says ErrNoEnd: the host then starts the session again and
// calls End.
func (s *Session) End(ctx context.Context) error {
	s.ends(ctx, true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mail != nil && !s.forGood {
		return ErrNoEnd
	}
	return nil
}

func (s *Session) ends(ctx context.Context, forGood bool) {
	now, wait, farewell := s.clock.Now(), s.times.End, s.times.Farewell
	by, named := ctx.Deadline()
	if named {
		left := by.Sub(now)
		farewell = min(farewell, left/2)
		wait = left - farewell
	} else {
		by = now.Add(wait + farewell)
	}
	until := now.Add(wait)
	s.mu.Lock()
	first := !s.ending
	shorter := !first && named && by.Before(s.endsBy)
	if first {
		s.ending, s.forGood = true, forGood && s.ctx.Err() == nil
	}
	if first || shorter && until.Before(s.rolesUntil) {
		s.rolesUntil = until
	}
	if first || shorter {
		s.endsBy = by
	}
	none := len(s.roles) == 0
	s.mu.Unlock()
	defer s.Close()
	if shorter {
		if s.mail != nil {
			s.mail.endsSooner()
		}
		select {
		case s.shortened <- struct{}{}:
		default:
		}
	}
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
	if s.mail != nil {
		s.mail.finish(forGood, !none)
	}
	if !none {
		s.within(ctx, &s.rolesUntil, s.allDone)
	}
	if s.mail == nil {
		s.leaves()
		_, share := s.endBounds()
		s.farewell(ctx, share, endPause(2*share))
		return
	}
	s.mail.rolesAreThrough()
	s.within(ctx, &s.rolesUntil, s.mail.ready)
	s.leaves()
	_, share := s.endBounds()
	pause := endPause(share)
	if named {
		share = by.Sub(s.clock.Now())
	}
	s.farewell(ctx, share, pause)
	if forGood {
		s.within(ctx, &s.endsBy, s.mail.over)
	}
}

func (s *Session) endBounds() (until time.Time, share time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rolesUntil, s.endsBy.Sub(s.rolesUntil)
}

func (s *Session) leaves() {
	s.sending.Lock()
	defer s.sending.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaving, s.saidEnd = true, s.saidEnd || !s.shown || len(s.finished) == len(s.roles)
}

func (s *Session) within(ctx context.Context, bound *time.Time, done <-chan struct{}) {
	for {
		s.mu.Lock()
		timer := s.clock.NewTimerAt(*bound)
		s.mu.Unlock()
		select {
		case <-s.shortened:
			timer.Stop()
			continue
		case <-done:
		case <-timer.C():
		case <-ctx.Done():
		case <-s.ctx.Done():
		}
		timer.Stop()
		return
	}
}

// Close ends the session at once, as a crash would. Whatever the host still has comes again to the next
// holder of its role. It waits for the calls of the host that run, however long they take, so no method of the
// host may call it.
func (s *Session) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.work.Wait()
}

type link struct {
	s      *Session
	conn   Connection
	rights Rights
	change int
	stop   context.CancelFunc
	work   sync.WaitGroup

	mu       sync.Mutex
	failures map[string]bool
}

func (l *link) warnOnce(what string, err error) {
	why := err.Error()
	l.mu.Lock()
	known := l.failures[why]
	l.failures[why] = true
	l.mu.Unlock()
	if !known {
		l.s.log.Warn(what, "error", why)
	}
}

func (l *link) replaced() bool {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	return l.change != l.s.changes
}

func (l *link) call(verb string, body []byte) (Pending, error) {
	subject, err := native.RoleCallSubject(verb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, err
	}
	return l.send(subject, newRequestID(), body, false)
}

func (l *link) sessionCall(verb, id string, body []byte, isEnd bool) (Pending, error) {
	subject, err := native.SessionServiceSubject(verb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, err
	}
	return l.send(subject, id, body, isEnd)
}

func (l *link) send(subject, id string, body []byte, isEnd bool) (Pending, error) {
	l.s.sending.Lock()
	defer l.s.sending.Unlock()
	l.s.mu.Lock()
	over := l.s.saidEnd && !isEnd || l.change != l.s.changes
	l.s.mu.Unlock()
	if over {
		return nil, errOver
	}
	return l.conn.Send(subject, nats.Header{native.RoleAuthorityHeader: {l.rights.Authority}}, body, id)
}
