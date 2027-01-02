package envoy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	unrecordedReadsAtOnce = 8
	serviceRecordWait     = time.Second
)

// ErrAbsenceUnknown reports a session that nothing says is live, while nothing can say that it ended either.
// Session, SessionPlugin and Role give it, and it is ErrUnavailable and ErrUnreachable too.
var ErrAbsenceUnknown = errors.New("nothing says that the session stopped: the read service, which writes the presence of native sessions, is away or not back for long enough")

// SessionsClient is what a Direct needs of envoybus.DispatchSessions, whose comments say what each
// error means.
type SessionsClient interface {
	Follows(ctx context.Context, subject string) ([]listenerwire.InterestRow, error)
	Unfollow(ctx context.Context, sessionID string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error)
	Read(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error)
	Resolve(ctx context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error)
	Successors(ctx context.Context, sessionID string) (listenerwire.SessionSuccessors, error)
	Roles(ctx context.Context) (listenerwire.SessionsRolesAnswer, error)
	Present(ctx context.Context, ids []string) (map[string]presence.SessionPresence, error)
	EverySession(ctx context.Context) ([]presence.SessionPresence, error)
	ReadServiceRecord(ctx context.Context) (presence.ServiceRecord, error)
}

type roleRoutes interface {
	Send(ctx context.Context, input SendInput) (SendResult, error)
	Role(ctx context.Context, role string) (Session, error)
	PublishToRole(ctx context.Context, input RolePublishInput) (RolePublishResult, error)
}

// Direct is the Directory that reads sessions, ends follows and sends to sessions over Envoy's public
// interfaces: the presence records, the endpoints for Dispatch and the stream. Where roles is set, it reads
// who holds a role there too. Else who holds one is its Client's, as what goes to one always is.
//
// Its failures are the Client's for every caller. One with no answer is ErrUnreachable and
// ErrUnavailable both, so that a delivery tries again, also where a missing right or an answer past the
// largest NATS message keeps it away. An ERROR line says so, but for the two rights that the client keeps
// a state of (PresenceState and ReplyState), since the process names those. An endpoint that refuses a
// request is ErrUnavailable alone. Neither is ever an empty list or ErrNotFound.
type Direct struct {
	roleRoutes
	sessions        SessionsClient
	publisher       PublisherClient
	roles           *RoleReader
	clock           clock.Clock
	logger          *slog.Logger
	nativeFollowers bool
	recordUnread    atomic.Bool
}

type DirectOption func(*Direct)

// WithNativeFollowers says whether a session can be on Envoy's native path (DISPATCH_NATIVE_FOLLOWERS).
// No listener knows such a session, so the endpoint's stopped and unknown say nothing of it. The read
// service alone writes its presence, so while that service is away an old presence, or none, says nothing
// either. Of a presence that is not live, each read takes that service's record first and the presence after
// it, since a newer record must not judge an older presence.
func WithNativeFollowers(on bool) DirectOption {
	return func(d *Direct) { d.nativeFollowers = on }
}

func NewDirect(client *Client, sessions SessionsClient, publisher PublisherClient, roles *RoleReader, options ...DirectOption) *Direct {
	d := &Direct{roleRoutes: client, sessions: sessions, publisher: publisher, roles: roles, clock: client.clock, logger: client.logger}
	for _, option := range options {
		option(d)
	}
	return d
}

var _ Directory = (*Direct)(nil)

func (d *Direct) failure(asked string, err error) error {
	var unavailable *envoybus.ErrUnavailable
	outage := errors.As(err, &unavailable)
	_, denied := envoybus.ServerRefusal(err)
	denied = denied && !errors.Is(err, envoybus.ErrRepliesRefused)
	if !outage || denied || unavailable.Reason == listenerwire.DispatchUnavailableTooLarge {
		d.logger.Error("dispatch: Envoy gave a request of Dispatch's no answer that Dispatch can use, and its repeat would get none either", "asked", asked, "error", err)
	}
	failure := fmt.Errorf("%w: %s: %v", ErrUnavailable, asked, err)
	if outage {
		return unreachable(keepCanceled(failure, err))
	}
	return failure
}

// listFailure is failure for a read whose caller waits for a refill. Every other caller takes
// ErrUnavailable alone for an outage, and would read a RefillingError as an answer.
func (d *Direct) listFailure(asked string, err error) error {
	var unavailable *envoybus.ErrUnavailable
	if errors.As(err, &unavailable) && unavailable.Reason == listenerwire.DispatchUnavailableRefilling {
		return &RefillingError{
			RetryAfter: strconv.Itoa(max(1, int(math.Ceil(unavailable.RetryAfter.Seconds())))),
			answered:   asked, reason: unavailable.Err.Error(),
		}
	}
	return d.failure(asked, err)
}

// absenceKnown is whether a session has stopped when nothing says that it is live. It waits for the read service's
// record half the two seconds that the callers of Sessions give it, so that a record without an answer leaves
// the presence its time. Since a page lists again and again, it logs failed reads once until one succeeds.
func (d *Direct) absenceKnown(ctx context.Context) bool {
	if !d.nativeFollowers {
		return true
	}
	recordCtx, cancel := d.clock.WithTimeout(ctx, serviceRecordWait)
	defer cancel()
	service, err := d.sessions.ReadServiceRecord(recordCtx)
	if err != nil {
		if ctx.Err() == nil && !d.recordUnread.Swap(true) {
			d.logger.Warn("dispatch: cannot read the record that Envoy's read service keeps of itself, so Dispatch cannot tell that a session stopped", "error", err)
		}
		return false
	}
	d.recordUnread.Store(false)
	return service.AbsenceKnown(d.clock.Now())
}

func (d *Direct) Sessions(ctx context.Context) (found []Session, absenceUnknown bool, err error) {
	var listed []presence.SessionPresence
	var held listenerwire.SessionsRolesAnswer
	var absenceKnown bool
	var reads errgroup.Group
	reads.Go(func() (err error) {
		absenceKnown = d.absenceKnown(ctx)
		if listed, err = d.sessions.EverySession(ctx); err != nil {
			return fmt.Errorf("the presence of every session: %w", err)
		}
		return nil
	})
	reads.Go(func() (err error) {
		if held, err = d.sessions.Roles(ctx); err != nil {
			return fmt.Errorf("the roles of every session: %w", err)
		}
		return nil
	})
	if err := reads.Wait(); err != nil {
		return nil, false, d.listFailure("the list of sessions", err)
	}
	now, sessions := d.clock.Now(), make(map[string]Session, len(listed))
	for _, row := range listed {
		if found, _, present := presentSession(row, nil, now); present {
			sessions[row.SessionID] = found
		}
	}
	for _, row := range held.Unregistered {
		found, present := sessions[row.SessionID]
		if !present {
			found = Session{
				SessionID: row.SessionID, Title: row.Title, Capabilities: row.Capabilities, LastSeen: row.LastSeen,
				State: StateUnresponsive, FromRecord: true,
			}
		}
		found.Roles = row.Roles
		sessions[row.SessionID] = found
	}
	if err := d.addUnrecorded(ctx, sessions, held.Registered, absenceKnown); err != nil {
		return nil, false, d.listFailure("the list of sessions", err)
	}
	for _, row := range held.Registered {
		if found, present := sessions[row.SessionID]; present {
			found.Roles = row.Roles
			sessions[row.SessionID] = found
		}
	}
	return slices.SortedFunc(maps.Values(sessions), func(a, b Session) int { return cmp.Compare(a.SessionID, b.SessionID) }), !absenceKnown, nil
}

func (d *Direct) addUnrecorded(ctx context.Context, sessions map[string]Session, registered []listenerwire.SessionRoles, absenceKnown bool) error {
	ctx, cancel := d.clock.WithTimeout(ctx, CallWindow)
	defer cancel()
	found := make([]Session, len(registered))
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(unrecordedReadsAtOnce)
	for index, row := range registered {
		if _, present := sessions[row.SessionID]; present {
			continue
		}
		reads.Go(func() (err error) {
			found[index], _, err = d.running(readCtx, row.SessionID, nil, absenceKnown)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrAbsenceUnknown) {
				return nil
			}
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return err
	}
	for _, session := range found {
		if session.SessionID != "" {
			sessions[session.SessionID] = session
		}
	}
	return nil
}

// SessionsByID leaves out a session that runs with no presence record, which Session and Sessions
// answer.
func (d *Direct) SessionsByID(ctx context.Context, ids []string) ([]Session, error) {
	held, err := d.sessions.Present(ctx, ids)
	if err != nil {
		return nil, d.listFailure(fmt.Sprintf("the presence of %d sessions", len(ids)), err)
	}
	now, sessions := d.clock.Now(), make([]Session, 0, len(held))
	for _, id := range slices.Sorted(maps.Keys(held)) {
		if found, _, present := presentSession(held[id], nil, now); present {
			sessions = append(sessions, found)
		}
	}
	return sessions, nil
}

func (d *Direct) Session(ctx context.Context, sessionID string) (Session, error) {
	found, _, err := d.lookUp(ctx, sessionID, nil)
	return found, d.sessionFailure(sessionID, err)
}

func (d *Direct) SessionPlugin(ctx context.Context, sessionID string) (plugin, version string, err error) {
	_, record, err := d.lookUp(ctx, sessionID, nil)
	return record.Plugin, record.PluginVersion, d.sessionFailure(sessionID, err)
}

func (d *Direct) sessionFailure(sessionID string, err error) error {
	if err == nil || errors.Is(err, ErrNotFound) {
		return err
	}
	if errors.Is(err, ErrAbsenceUnknown) {
		return unreachable(fmt.Errorf("%w: the session %s: %w", ErrUnavailable, sessionID, err))
	}
	return d.failure("the session "+sessionID, err)
}

// lookUp answers a live session from its presence alone, since only an absence needs the read service's record,
// and that record can take serviceRecordWait to fail.
func (d *Direct) lookUp(ctx context.Context, sessionID string, process *string) (Session, native.Presence, error) {
	ctx, cancel := d.clock.WithTimeout(ctx, CallWindow)
	defer cancel()
	if d.nativeFollowers {
		found, record, _, err := d.presenceOf(ctx, sessionID, process)
		if err != nil || found.State == StateLive {
			return found, record, err
		}
	}
	return d.running(ctx, sessionID, process, d.absenceKnown(ctx))
}

func (d *Direct) presenceOf(ctx context.Context, sessionID string, process *string) (found Session, record native.Presence, present bool, err error) {
	held, err := d.sessions.Present(ctx, []string{sessionID})
	if err != nil {
		return Session{}, native.Presence{}, false, fmt.Errorf("the presence of session %s: %w", sessionID, err)
	}
	found, record, present = presentSession(held[sessionID], process, d.clock.Now())
	return found, record, present, nil
}

// running asks the endpoint, which probes the session, about each one whose presence does not say that
// it is live. Presence alone would say unresponsive of every session at work while no listener is there
// to write it, and the claims of a session that is unresponsive for long are taken from it. process is
// that of presentSession.
func (d *Direct) running(ctx context.Context, sessionID string, process *string, absenceKnown bool) (Session, native.Presence, error) {
	ctx, cancel := d.clock.WithTimeout(ctx, CallWindow)
	defer cancel()
	found, record, present, err := d.presenceOf(ctx, sessionID, process)
	if err != nil || found.State == StateLive {
		return found, record, err
	}
	read, err := d.readSend(ctx, sessionID)
	stopped, unknown := read.State == listenerwire.ResolvedStopped, read.State == listenerwire.ResolvedUnknown
	switch {
	case err != nil:
		return Session{}, native.Presence{}, err
	case read.State == listenerwire.ResolvedLive, read.State == listenerwire.ResolvedUnresponsive:
		if !present {
			found = resolvedSession(read)
		}
		found.State, found.LastSeen, found.FromRecord = read.State, max(found.LastSeen, read.LastSeen), read.FromRecord
		return found, record, nil
	case (stopped || unknown) && !absenceKnown:
		return Session{}, native.Presence{}, ErrAbsenceUnknown
	case present && (unknown || stopped && d.nativeFollowers):
		return found, record, nil
	}
	return Session{}, native.Presence{}, lookupNotFoundError{handoff: read.Handoff}
}

// presentSession is the session that held records, and not present where its newest record is past
// the gone horizon. The record of process describes it, or the newest one where process is nil or has
// none. One that does not decode counts by its age, with no description.
func presentSession(held presence.SessionPresence, process *string, now time.Time) (found Session, record native.Presence, present bool) {
	state := string(held.StateAt(now))
	if state == StateGone {
		return Session{}, native.Presence{}, false
	}
	newest := slices.MaxFunc(held.Entries, func(a, b presence.PresenceEntry) int { return a.StoredAt.Compare(b.StoredAt) })
	described := newest
	if process != nil {
		if index := slices.IndexFunc(held.Entries, func(e presence.PresenceEntry) bool { return e.ClientInstanceID == *process }); index >= 0 {
			described = held.Entries[index]
		}
	}
	if described.Record != nil {
		record = *described.Record
	}
	found = Session{
		SessionID: held.SessionID, Title: record.Title, Dir: record.Dir,
		MachineID: record.MachineID, Host: cmp.Or(record.Host, record.MachineID), MachineLabel: record.MachineLabel,
		Capabilities: record.Capabilities, LastSeen: newest.StoredAt.UnixMilli(), State: state,
	}
	if place := record.TmuxPlace; place != nil {
		found.TmuxPlace = &listenerwire.TmuxPlace{
			Socket: place.Socket, ServerPID: place.ServerPID, SessionName: place.SessionName,
			WindowID: place.WindowID, WindowIndex: int(place.WindowIndex), WindowName: place.WindowName,
			PaneID: place.PaneID, PaneIndex: int(place.PaneIndex),
			Layout: place.Layout, Zoomed: place.Zoomed,
		}
	}
	found.normalize(held.SessionID)
	return found, record, true
}

func (d *Direct) SessionIncludingStopped(ctx context.Context, sessionID string) (Session, error) {
	read, err := d.readSend(ctx, sessionID)
	switch {
	case err != nil:
		return Session{}, d.sessionFailure(sessionID, err)
	case read.State == listenerwire.ResolvedGone, read.State == listenerwire.ResolvedUnknown:
		return Session{}, lookupNotFoundError{handoff: read.Handoff}
	}
	return resolvedSession(read), nil
}

func (d *Direct) readSend(ctx context.Context, sessionID string) (listenerwire.ResolvedSession, error) {
	answer, err := d.sessions.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: listenerwire.ResolveReadSend, SessionID: sessionID})
	switch {
	case err != nil:
		return listenerwire.ResolvedSession{}, err
	case answer.Session == nil || answer.Session.SessionID != sessionID:
		return listenerwire.ResolvedSession{}, fmt.Errorf("the endpoint answered %q, and not of session %s", answer.Outcome, sessionID)
	}
	return *answer.Session, nil
}

// PrivateCopyRefusal is why a copy of something of the private project may not go to the session, in the
// endpoint's word, or "" where it may.
func PrivateCopyRefusal(ctx context.Context, sessions SessionsClient, sessionID, project string) (string, error) {
	answer, err := sessions.Read(ctx, listenerwire.SendsResolveReadRequest{
		ReadOnly: listenerwire.ResolveReadSend, SessionID: sessionID, Project: &project,
	})
	switch {
	case err != nil:
		return "", err
	case answer.Outcome == listenerwire.DispatchOutcomeOutsideProjects:
		return answer.Outcome, nil
	case answer.Session == nil || answer.Session.SessionID != sessionID:
		return "", fmt.Errorf("the endpoint answered %q, and not of this session", answer.Outcome)
	case answer.Session.State == listenerwire.ResolvedGone, answer.Session.State == listenerwire.ResolvedUnknown:
		return answer.Session.State, nil
	}
	return "", nil
}

func resolvedSession(read listenerwire.ResolvedSession) Session {
	found := Session{
		SessionID: read.SessionID, Title: read.Title, Capabilities: read.Capabilities, LastSeen: read.LastSeen, State: read.State,
		FromRecord: read.FromRecord,
	}
	found.normalize(read.SessionID)
	return found
}

func (d *Direct) LiveMoveRegistration(ctx context.Context, sessionID string) (listenerwire.LiveMoveRegistration, error) {
	return readMoveOf(ctx, d, listenerwire.ResolveReadLiveMove, sessionID, checkLiveMove,
		func(answer listenerwire.SendsResolveAnswer) *listenerwire.LiveMoveRegistration {
			return answer.Registration
		})
}

func (d *Direct) StoppedMoveOwner(ctx context.Context, sessionID string) (listenerwire.StoppedMoveOwner, error) {
	return readMoveOf(ctx, d, listenerwire.ResolveReadStoppedMove, sessionID, checkStoppedMoveOwner,
		func(answer listenerwire.SendsResolveAnswer) *listenerwire.StoppedMoveOwner { return answer.Owner })
}

func (d *Direct) StoppedMoveRegistration(ctx context.Context, sessionID string) (listenerwire.StoppedMoveRegistration, error) {
	return readMoveOf(ctx, d, listenerwire.ResolveReadStoppedMoveRegistration, sessionID, checkStoppedMove,
		func(answer listenerwire.SendsResolveAnswer) *listenerwire.StoppedMoveRegistration {
			return answer.StoppedRegistration
		})
}

func readMoveOf[T any](ctx context.Context, d *Direct, word, sessionID string, check func(T, string) error, held func(listenerwire.SendsResolveAnswer) *T) (T, error) {
	var none T
	asked := fmt.Sprintf("the %s of session %s", word, sessionID)
	answer, err := d.sessions.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: word, SessionID: sessionID})
	found := held(answer)
	switch {
	case err != nil:
		return none, d.failure(asked, err)
	case answer.Outcome == listenerwire.DispatchOutcomeNotFound:
		return none, ErrNotFound
	case answer.Outcome == listenerwire.DispatchOutcomeStillRegistered:
		return none, ErrStillRegistered
	case found == nil:
		return none, d.failure(asked, fmt.Errorf("the endpoint answered %q", answer.Outcome))
	}
	return *found, check(*found, sessionID)
}

func (d *Direct) Successors(ctx context.Context, sessionID string) (listenerwire.SessionSuccessors, error) {
	successors, err := d.sessions.Successors(ctx, sessionID)
	if err != nil {
		return listenerwire.SessionSuccessors{}, d.failure("the successors of session "+sessionID, err)
	}
	return successors, nil
}

func (d *Direct) ListInterests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	rows, err := d.sessions.Follows(ctx, subject)
	if err != nil {
		return nil, d.listFailure("the follows of "+subject, err)
	}
	return rows, nil
}

// Interest answers no topics, and no error, for a session with no row that delivers subject: the
// endpoint lists the subject's rows alone, so it does not say whether the session has another.
func (d *Direct) Interest(ctx context.Context, sessionID, subject string) (listenerwire.InterestRow, error) {
	rows, err := d.sessions.Follows(ctx, subject)
	if err != nil {
		return listenerwire.InterestRow{}, d.failure("the follows of "+subject, err)
	}
	for _, row := range rows {
		if row.SessionID == sessionID {
			return row, nil
		}
	}
	return listenerwire.InterestRow{SessionID: sessionID, Topics: []string{}}, nil
}

// Unsubscribe names a session as the asker only for its own follows, since the endpoint refuses a
// session that asks for another's.
func (d *Direct) Unsubscribe(ctx context.Context, sessionID string, topics []string, asker Asker) ([]string, error) {
	by := listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson}
	if asker.SessionID == sessionID {
		by = listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerSession, SessionID: sessionID}
	}
	removed := []string{}
	for group := range slices.Chunk(topics, listenerwire.UnfollowTopicsMax) {
		ended, err := d.sessions.Unfollow(ctx, sessionID, group, by)
		if err != nil {
			return nil, d.failure("the removal of follows of session "+sessionID, err)
		}
		removed = append(removed, ended...)
	}
	return removed, nil
}
