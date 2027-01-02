// Package envoytest stands in for Envoy in Dispatch's tests. An Envoy answers what an envoy.Direct asks
// from rows that the test sets. A row holds what Envoy's own stores hold of a session, so for one that is
// away it holds an old presence record, and the code under test has to tell the state from its age.
package envoytest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topicmatch"
)

// Session is what Envoy holds of one session. Live, Away, Stopped and Unregistered make the usual ones.
type Session struct {
	ID, Title, Dir        string
	MachineID, Host       string
	MachineLabel          string
	Plugin, PluginVersion string
	TmuxPlace             *native.TmuxPlace
	Capabilities          []string
	Roles                 []string

	// StoredAt is when its presence record was stored. A zero one is the record of a session that runs, which
	// writes it again and again, so each read finds one of that moment.
	StoredAt time.Time
	// Unrecorded is a session with no presence record, and LastSeen is then when Envoy heard of it last, in
	// milliseconds.
	Unrecorded bool
	LastSeen   int64
	// Probe is the word with which the resolve endpoint answers for the session (listenerwire.ResolvedLive and
	// the others).
	Probe string
	// HandsOff says that the session's own daemon takes a message for it.
	HandsOff bool
	// Projects are the private projects that its token names, nil for a token that names none.
	Projects []string

	LiveMove            *listenerwire.LiveMoveRegistration
	StoppedOwner        *listenerwire.StoppedMoveOwner
	StoppedRegistration *listenerwire.StoppedMoveRegistration
}

// Live is a session at work.
func Live(id, title string, capabilities ...string) Session {
	return Session{ID: id, Title: title, Capabilities: capabilities, Probe: listenerwire.ResolvedLive}
}

// Away is a session whose presence record is from storedAt, and which answers no probe.
func Away(id, title string, storedAt time.Time, capabilities ...string) Session {
	return Session{ID: id, Title: title, Capabilities: capabilities, StoredAt: storedAt, Probe: listenerwire.ResolvedUnresponsive}
}

// Stopped is a session that ended, and of which Envoy still has a record.
func Stopped(id, title string, lastSeen time.Time, capabilities ...string) Session {
	return Session{ID: id, Title: title, Capabilities: capabilities, Unrecorded: true, LastSeen: lastSeen.UnixMilli(), Probe: listenerwire.ResolvedStopped}
}

// Unregistered is a session that answers a probe and has neither a registration nor a presence record.
func Unregistered(id, title string, lastSeen time.Time, capabilities ...string) Session {
	return Session{ID: id, Title: title, Capabilities: capabilities, Unrecorded: true, LastSeen: lastSeen.UnixMilli(), Probe: listenerwire.ResolvedUnresponsive}
}

// SeenAt is s with a presence record from at.
func (s Session) SeenAt(at time.Time) Session {
	s.StoredAt = at
	return s
}

func (s Session) lastSeen(now time.Time) int64 {
	switch {
	case s.Unrecorded:
		return s.LastSeen
	case s.StoredAt.IsZero():
		return now.UnixMilli()
	}
	return s.StoredAt.UnixMilli()
}

// Record is the presence record of s, where it has one.
func (s Session) Record() (native.Presence, bool) {
	return native.Presence{
		SessionID: s.ID, ClientInstanceID: "the-process-of-" + s.ID, Title: s.Title, Dir: s.Dir,
		MachineID: s.MachineID, Host: s.Host, MachineLabel: s.MachineLabel,
		Plugin: s.Plugin, PluginVersion: s.PluginVersion, Capabilities: s.Capabilities, TmuxPlace: s.TmuxPlace,
	}, !s.Unrecorded
}

func (s Session) presence(now time.Time) presence.SessionPresence {
	record, recorded := s.Record()
	if !recorded {
		return presence.SessionPresence{SessionID: s.ID}
	}
	return presence.SessionPresence{SessionID: s.ID, Present: true, Entries: []presence.PresenceEntry{{
		ClientInstanceID: record.ClientInstanceID, StoredAt: time.UnixMilli(s.lastSeen(now)), Record: &record,
	}}}
}

// resolved is the resolve endpoint's word for s at now. Envoy forgets the registration of a session past the
// gone horizon, so no probe of it counts then.
func (s Session) resolved(now time.Time) string {
	if !s.Unrecorded && string(s.presence(now).StateAt(now)) == envoy.StateGone {
		return listenerwire.ResolvedGone
	}
	return s.Probe
}

func (s Session) refuses(project *string) bool {
	return project != nil && s.Projects != nil && !slices.Contains(s.Projects, *project)
}

// What a Call asks, or does, in its Ask.
const (
	AskPresent      = "present"
	AskEverySession = "every session"
	AskRoles        = "roles"
	AskRead         = "read"
	AskFollows      = "follows"
	AskUnfollow     = "unfollow"
	AskSuccessors   = "successors"
	// AskResolve is the question what the session of a send is, and AskStore the storing of that send.
	AskResolve = "resolve"
	AskStore   = "store"
	// AskRole is the question who holds a role, and AskRoleSend a send for one. Both go to the listener.
	AskRole     = "role"
	AskRoleSend = "send for a role"
)

// Call is one question of Dispatch's, or one message that it stores. Send is set for AskResolve, AskStore and
// AskRoleSend, Read is the word of an AskRead, and Role the role of an AskRole.
type Call struct {
	Ask      string
	Read     string
	Role     string
	Sessions []string
	Subject  string
	Topics   []string
	Send     *Send
}

// About says whether the call names session.
func (c Call) About(session string) bool { return slices.Contains(c.Sessions, session) }

// LooksUp says whether the call asks what session is, or what any session is for "".
func (c Call) LooksUp(session string) bool {
	return (c.Ask == AskPresent || c.Ask == AskRead) && (session == "" || c.About(session))
}

// Sends says whether the call is the first step of a send.
func (c Call) Sends() bool { return c.Ask == AskResolve || c.Ask == AskRoleSend }

func (c Call) String() string {
	named := c.Sessions
	if c.Read != "" {
		named = append([]string{c.Read}, named...)
	}
	for _, name := range []string{c.Role, c.Subject} {
		if name != "" {
			named = append(slices.Clip(named), name)
		}
	}
	return strings.TrimSpace(c.Ask + " " + strings.Join(append(slices.Clip(named), c.Topics...), ","))
}

// Follow is one row of what a session follows.
type Follow struct {
	Topics              []string
	UpdatedAt, LastSeen int64
	Stopped             bool
}

// Envoy is the stand-in. Its URL answers what Dispatch still asks the listener: who holds a role, and the
// sends and publishes for one. A server whose EnvoyURL it is reaches sessions through the Envoy itself
// (Directory), and a session route of the listener's that is asked at the URL fails the test.
type Envoy struct {
	URL string

	t          testing.TB
	mu         sync.Mutex
	sessions   map[string]Session
	anyone     func(id string) Session
	follows    map[string]Follow
	successors map[string]listenerwire.SessionSuccessors
	pending    bool
	roles      map[string]string
	answers    map[string]http.HandlerFunc
	publish    http.HandlerFunc
	roleSend   http.HandlerFunc
	lists      func(ctx context.Context, list int) ([]Session, error)
	listed     map[context.Context]func() ([]Session, error)
	around     func() func()
	before     []func(context.Context, Call) error
	landed     func(context.Context, Send) error
	calls      []Call
	sends      []Send
	stored     map[string]bool
	held       map[string]bool
	resolved   map[string]Send
}

var standIns sync.Map

// New is an Envoy that knows sessions, until t ends.
func New(t testing.TB, sessions ...Session) *Envoy {
	t.Helper()
	e := &Envoy{
		t: t, sessions: map[string]Session{}, follows: map[string]Follow{}, successors: map[string]listenerwire.SessionSuccessors{},
		roles: map[string]string{}, answers: map[string]http.HandlerFunc{}, stored: map[string]bool{}, held: map[string]bool{}, resolved: map[string]Send{},
	}
	e.Set(sessions...)
	server := httptest.NewServer(http.HandlerFunc(e.serveListener))
	e.URL = server.URL
	standIns.Store(e.URL, e)
	testcleanup.Add(t, func() {
		server.Close()
		standIns.Delete(e.URL)
	})
	return e
}

// Down is an Envoy that gives no answer.
func Down(t testing.TB) *Envoy {
	t.Helper()
	e := New(t)
	e.Before(func(context.Context, Call) error { return Unavailable("no Envoy answers") })
	return e
}

// At is the Envoy whose URL is url.
func At(url string) (*Envoy, bool) {
	held, found := standIns.Load(url)
	if !found {
		return nil, false
	}
	return held.(*Envoy), true
}

// Directory makes the directory of a server at DISPATCH_SESSION_DELIVERY=envoy, on the server's clock. A nil
// clk is the real one.
func (e *Envoy) Directory(clk clock.Clock) func(*envoy.Client) envoy.Directory {
	return e.DirectoryWithin(clk, envoy.CallWindow)
}

// DirectoryWithin is Directory for a server whose calls end after window.
func (e *Envoy) DirectoryWithin(clk clock.Clock, window time.Duration) func(*envoy.Client) envoy.Directory {
	calls := endpoints{envoy: e, clock: cmp.Or(clk, clock.Real()), window: window}
	return func(client *envoy.Client) envoy.Directory { return envoy.NewDirect(client, calls, calls) }
}

// Direct is the directory for a test that builds its own dependencies.
func (e *Envoy) Direct(options ...envoy.Option) *envoy.Direct {
	return envoy.NewDirect(envoy.New(e.URL, options...), e.Sessions(nil), e.Stream(nil))
}

// Sessions is the stand-in's side of the endpoints and the presence records. A session at work has a record
// of clk's present moment.
func (e *Envoy) Sessions(clk clock.Clock) envoy.SessionsClient {
	return endpoints{envoy: e, clock: cmp.Or(clk, clock.Real()), window: envoy.CallWindow}
}

// Stream is the stand-in's side of the stream that Dispatch stores its messages in.
func (e *Envoy) Stream(clk clock.Clock) envoy.PublisherClient {
	return endpoints{envoy: e, clock: cmp.Or(clk, clock.Real()), window: envoy.CallWindow}
}

// Set adds each session, or takes the place of the one with its id.
func (e *Envoy) Set(sessions ...Session) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, session := range sessions {
		e.sessions[session.ID] = session
	}
}

// Forget removes what Envoy holds of each session.
func (e *Envoy) Forget(ids ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		delete(e.sessions, id)
	}
}

// SetLiveMove has the Envoy answer registration for a move of session, which it may know nothing else of.
func (e *Envoy) SetLiveMove(session string, registration listenerwire.LiveMoveRegistration) {
	held, known := e.session(session)
	if !known {
		held = Session{ID: session, Unrecorded: true, Probe: listenerwire.ResolvedUnknown}
	}
	held.LiveMove = &registration
	e.Set(held)
}

// Anyone has the Envoy know each session that it is asked about by id and that session makes. An empty one
// stays unknown. The list of sessions leaves those out.
func (e *Envoy) Anyone(session func(id string) Session) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.anyone = session
}

// EachList has answer make the rows of each list of every session, numbered from 1, in place of those that Set
// gave. Dispatch reads the presence records and the roles of one list at once, and both calls get the rows of
// that list.
func (e *Envoy) EachList(answer func(ctx context.Context, list int) ([]Session, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lists, e.listed = answer, map[context.Context]func() ([]Session, error){}
}

// FollowedAt is when what Follow and FollowEach set was written last, in milliseconds.
const FollowedAt int64 = 1700000000000

// Follow sets what session follows. With no topics its row stays, as Envoy keeps it.
func (e *Envoy) Follow(session string, topics ...string) {
	e.SetFollow(session, Follow{Topics: topics, UpdatedAt: FollowedAt})
}

// FollowEach is Follow for each session of topics.
func (e *Envoy) FollowEach(topics map[string][]string) {
	for session, followed := range topics {
		e.Follow(session, followed...)
	}
}

// DropFollows removes the row of what each session follows.
func (e *Envoy) DropFollows(sessions ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, session := range sessions {
		delete(e.follows, session)
	}
}

func (e *Envoy) SetFollow(session string, follow Follow) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.follows[session] = follow
}

// AlreadyHolds has the stream hold each message to session before it comes, so that each is a repeat.
func (e *Envoy) AlreadyHolds(session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.held[session] = true
}

// Following is the topics that session follows.
func (e *Envoy) Following(session string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.follows[session].Topics)
}

// Replace names successors as the sessions that replaced previous, whose last registration was principal's.
func (e *Envoy) Replace(previous, principal string, successors ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.successors[previous] = listenerwire.SessionSuccessors{SessionID: previous, Principal: principal, Successors: listed(successors)}
}

// Undecided has the Envoy say, or say no more, that it has not read yet who replaced a session.
func (e *Envoy) Undecided(pending bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending = pending
}

// Before has hook see each call before the Envoy answers it. The first error of the hooks is what Dispatch
// gets, and the call then does nothing. A hook may wait until its ctx ends, which is the directory's window after
// the call came at the latest.
func (e *Envoy) Before(hook func(ctx context.Context, call Call) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before = append(e.before, hook)
}

// Around has begin run as each call comes in, and what it returns as Dispatch gets the answer.
func (e *Envoy) Around(begin func() (done func())) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.around = begin
}

func (e *Envoy) serving() func() {
	e.mu.Lock()
	begin := e.around
	e.mu.Unlock()
	if begin == nil {
		return func() {}
	}
	return begin()
}

// Landed has hook run once the stream holds a send, before Dispatch learns of it. Its error is what Dispatch
// gets in place of the receipt.
func (e *Envoy) Landed(hook func(ctx context.Context, send Send) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.landed = hook
}

// Asked is each question so far in its words, in order, without the storing of messages.
func (e *Envoy) Asked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	asked := make([]string, 0, len(e.calls))
	for _, call := range e.calls {
		if call.Ask != AskStore && call.Ask != AskRoleSend {
			asked = append(asked, call.String())
		}
	}
	return asked
}

// Each is each call so far that asked ask, or that asked anything for "", in order, also one that failed.
func (e *Envoy) Each(ask string) []Call {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(e.calls), func(call Call) bool { return ask != "" && call.Ask != ask })
}

// Calls is how many calls so far asked ask, of session where it is not empty.
func (e *Envoy) Calls(ask, session string) int {
	return len(slices.DeleteFunc(e.Each(ask), func(call Call) bool { return session != "" && !call.About(session) }))
}

func (e *Envoy) begin(ctx context.Context, call Call) error {
	if err := ctx.Err(); err != nil {
		return ended(ctx, call, err)
	}
	e.mu.Lock()
	e.calls = append(e.calls, call)
	hooks := slices.Clone(e.before)
	e.mu.Unlock()
	for _, hook := range hooks {
		if err := hook(ctx, call); err != nil {
			return ended(ctx, call, err)
		}
	}
	return ended(ctx, call, ctx.Err())
}

// ended is err as the real client gives it where the caller's own end is its cause.
func ended(ctx context.Context, call Call, err error) error {
	switch {
	case ctx.Err() == nil || !errors.Is(err, ctx.Err()):
		return err
	case call.Ask == AskResolve:
		return &envoybus.ErrMayHaveActed{Err: err}
	case call.Ask == AskStore:
		return fmt.Errorf("%w: %w", envoybus.ErrUnacknowledged, err)
	}
	return &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
}

func (e *Envoy) session(id string) (Session, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if held, known := e.sessions[id]; known {
		return held, true
	}
	if e.anyone != nil {
		made := e.anyone(id)
		return made, made.ID != ""
	}
	return Session{}, false
}

// everySession is the rows of one list. The two calls of a list come with the same caller, and each has a
// window, ctx, of its own.
func (e *Envoy) everySession(ctx, caller context.Context) ([]Session, error) {
	e.mu.Lock()
	if answer := e.lists; answer != nil {
		rows, begun := e.listed[caller]
		if !begun {
			list := len(e.listed) + 1
			rows = sync.OnceValues(func() ([]Session, error) { return answer(ctx, list) })
			e.listed[caller] = rows
		}
		e.mu.Unlock()
		return rows()
	}
	defer e.mu.Unlock()
	return slices.SortedFunc(maps.Values(e.sessions), func(a, b Session) int { return cmp.Compare(a.ID, b.ID) }), nil
}

// listed is words as an answer of the real endpoints holds them, which has an empty list for none.
func listed(words []string) []string { return append([]string{}, words...) }

type endpoints struct {
	envoy  *Envoy
	clock  clock.Clock
	window time.Duration
}

// serve is the time of one call, which the real clients end after the same window.
func (s endpoints) serve(ctx context.Context) (window context.Context, done func()) {
	served := s.envoy.serving()
	window, cancel := s.clock.WithTimeout(ctx, s.window)
	return window, func() {
		cancel()
		served()
	}
}

func (s endpoints) Present(ctx context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	ctx, done := s.serve(ctx)
	defer done()
	held := make(map[string]presence.SessionPresence, len(ids))
	if len(ids) == 0 {
		return held, nil
	}
	if err := s.envoy.begin(ctx, Call{Ask: AskPresent, Sessions: slices.Clone(ids)}); err != nil {
		return nil, err
	}
	for _, id := range ids {
		held[id] = presence.SessionPresence{SessionID: id}
		if session, known := s.envoy.session(id); known {
			held[id] = session.presence(s.clock.Now())
		}
	}
	return held, nil
}

func (s endpoints) EverySession(ctx context.Context) ([]presence.SessionPresence, error) {
	window, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(window, Call{Ask: AskEverySession}); err != nil {
		return nil, err
	}
	sessions, err := s.envoy.everySession(window, ctx)
	if err != nil {
		return nil, ended(window, Call{Ask: AskEverySession}, err)
	}
	var all []presence.SessionPresence
	for _, session := range sessions {
		if held := session.presence(s.clock.Now()); held.Present {
			all = append(all, held)
		}
	}
	return all, nil
}

func (s endpoints) Roles(ctx context.Context) (listenerwire.SessionsRolesAnswer, error) {
	window, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(window, Call{Ask: AskRoles}); err != nil {
		return listenerwire.SessionsRolesAnswer{}, err
	}
	sessions, err := s.envoy.everySession(window, ctx)
	if err != nil {
		return listenerwire.SessionsRolesAnswer{}, ended(window, Call{Ask: AskRoles}, err)
	}
	answer := listenerwire.SessionsRolesAnswer{
		Outcome: listenerwire.DispatchOutcomeRoles, Registered: []listenerwire.SessionRoles{}, Unregistered: []listenerwire.UnregisteredSession{},
	}
	for _, session := range sessions {
		switch state := session.resolved(s.clock.Now()); {
		case state == listenerwire.ResolvedGone:
		case !session.Unrecorded:
			answer.Registered = append(answer.Registered, listenerwire.SessionRoles{SessionID: session.ID, Roles: listed(session.Roles)})
		case state == listenerwire.ResolvedUnresponsive:
			answer.Unregistered = append(answer.Unregistered, listenerwire.UnregisteredSession{
				SessionID: session.ID, Title: session.Title, Capabilities: listed(session.Capabilities),
				LastSeen: session.LastSeen, Roles: listed(session.Roles),
			})
		}
	}
	return answer, nil
}

func (s endpoints) Read(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	ctx, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(ctx, Call{Ask: AskRead, Read: request.ReadOnly, Sessions: []string{request.SessionID}}); err != nil {
		return listenerwire.SendsResolveAnswer{}, err
	}
	session, known := s.envoy.session(request.SessionID)
	if request.ReadOnly != listenerwire.ResolveReadSend {
		return session.move(request.ReadOnly), nil
	}
	if session.refuses(request.Project) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, nil
	}
	found := listenerwire.ResolvedSession{SessionID: request.SessionID, State: listenerwire.ResolvedUnknown, Capabilities: []string{}}
	if known {
		found = listenerwire.ResolvedSession{
			SessionID: session.ID, State: session.resolved(s.clock.Now()), Title: session.Title, Capabilities: listed(session.Capabilities),
			LastSeen: session.lastSeen(s.clock.Now()), Handoff: session.HandsOff, FromRecord: session.Unrecorded,
		}
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &found}, nil
}

func (s Session) move(word string) listenerwire.SendsResolveAnswer {
	switch {
	case word == listenerwire.ResolveReadLiveMove && s.LiveMove != nil:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeRegistration, Registration: s.LiveMove}
	case word == listenerwire.ResolveReadStoppedMove && s.StoppedOwner != nil:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOwner, Owner: s.StoppedOwner}
	case word == listenerwire.ResolveReadStoppedMoveRegistration && s.StoppedRegistration != nil:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeStoppedRegistration, StoppedRegistration: s.StoppedRegistration}
	case word != listenerwire.ResolveReadLiveMove && s.LiveMove != nil:
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeStillRegistered, Error: "the session still has a registration"}
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeNotFound, Error: contracts.NoLiveSession + " " + s.ID}
}

func (s endpoints) Follows(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	ctx, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(ctx, Call{Ask: AskFollows, Subject: subject}); err != nil {
		return nil, err
	}
	s.envoy.mu.Lock()
	defer s.envoy.mu.Unlock()
	rows := []listenerwire.InterestRow{}
	for _, id := range slices.Sorted(maps.Keys(s.envoy.follows)) {
		follow := s.envoy.follows[id]
		if topics := TopicsThatDeliver(follow.Topics, subject); len(topics) > 0 {
			rows = append(rows, listenerwire.InterestRow{
				Interest: listenerwire.Interest{SessionID: id, Topics: topics, UpdatedAt: follow.UpdatedAt, Stopped: follow.Stopped}, LastSeen: follow.LastSeen,
			})
		}
	}
	return rows, nil
}

// TopicsThatDeliver is the topics that deliver a message published on subject.
func TopicsThatDeliver(topics []string, subject string) []string {
	delivering := []string{}
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return topicmatch.Match(form, subject) }) {
			delivering = append(delivering, topic)
		}
	}
	return delivering
}

func (s endpoints) Unfollow(ctx context.Context, session string, topics []string, _ listenerwire.UnfollowAsker) ([]string, error) {
	ctx, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(ctx, Call{Ask: AskUnfollow, Sessions: []string{session}, Topics: slices.Clone(topics)}); err != nil {
		return nil, err
	}
	s.envoy.mu.Lock()
	defer s.envoy.mu.Unlock()
	follow, known := s.envoy.follows[session]
	if !known {
		return []string{}, nil
	}
	follow.Topics = slices.DeleteFunc(slices.Clone(follow.Topics), func(topic string) bool { return slices.Contains(topics, topic) })
	s.envoy.follows[session] = follow
	return slices.Clone(topics), nil
}

func (s endpoints) Successors(ctx context.Context, session string) (listenerwire.SessionSuccessors, error) {
	ctx, done := s.serve(ctx)
	defer done()
	if err := s.envoy.begin(ctx, Call{Ask: AskSuccessors, Sessions: []string{session}}); err != nil {
		return listenerwire.SessionSuccessors{}, err
	}
	s.envoy.mu.Lock()
	defer s.envoy.mu.Unlock()
	if s.envoy.pending {
		return listenerwire.SessionSuccessors{SessionID: session, Successors: []string{}, ReadPending: true}, nil
	}
	if held, replaced := s.envoy.successors[session]; replaced {
		return held, nil
	}
	return listenerwire.SessionSuccessors{SessionID: session, Successors: []string{}}, nil
}
