// Package listenerside is the listeners' side of a move: their log of messages, and the records of who holds a role.
//
// It asks the leader of each stream and keeps no consumer. A reading goes on from where the last one ended. "No message
// found" ends it only once it has seen each cutoff of the request, since a former leader can still answer for a moment
// after an election, and then shows a store without them. After that it compares the leader's count of messages with its
// own: a message that a server holds and cannot read is passed over in silence.
package listenerside

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/rolelease"
)

type listeners interface {
	SessionReadFloorAsItStands(ctx context.Context, sessionID string) (uint64, bool, error)
	TakeoverRecords(ctx context.Context, role string) ([]bus.StoredTakeoverRecord, error)
	KeptExpiryStorageID(role string, seq uint64) string
	EnvelopeStorageID(logical string) string
}

// Side is the listeners' side for one group. Its writes may run at once, and its readings run one after the other.
type Side struct {
	group    contracts.CutoffGroup
	request  atleader.Request
	bus      listeners
	sessions registrations
	private  func(context.Context) ([]string, error)
	dispatch string
	now      func() time.Time

	mu        sync.Mutex
	log       *logRead
	claims    *claimsRead
	takeovers []bus.StoredTakeoverRecord
	known     knownRead
	public    rolelease.Public
}

var _ rolemove.Side = (*Side)(nil)

// New is the listeners' side over the connection of listeners, which signs in with the rights of the mover. It asks the
// servers for nothing: the store of the registrations is opened by the first reading that needs it, so that a reading can say
// that it is missing. The caller closes the client, and the side itself has nothing to close. Without a name for Dispatch, a
// reading that finds an unread message of Dispatch's is an error.
func New(_ context.Context, listeners *bus.Client, options rolemove.SideOptions) (*Side, error) {
	conn := listeners.Connection()
	js, err := bus.JetStreamOn(conn)
	if err != nil {
		return nil, fmt.Errorf("listenerside: %w", err)
	}
	var opening sync.Mutex
	var opened *bus.KeyValue
	sessions := func(ctx context.Context) (bus.KeyValue, error) {
		opening.Lock()
		defer opening.Unlock()
		if opened == nil {
			store, err := bus.OpenKeyValue(ctx, conn, js, bus.KnownSessionBucket)
			if err != nil {
				return bus.KeyValue{}, fmt.Errorf("open the registrations of the sessions: %w", err)
			}
			opened = &store
		}
		return *opened, nil
	}
	return newSide(listeners, func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		return bus.RequestConfirmedMsgOnConn(ctx, listeners.Connection(), message)
	}, func(ctx context.Context, sessionID string) (session.KnownSession, error) {
		store, err := sessions(ctx)
		if err != nil {
			return session.KnownSession{}, err
		}
		return session.ReadKnownSession(ctx, store, sessionID)
	}, options)
}

func newSide(of listeners, ask atleader.Request, sessions registrations, options rolemove.SideOptions) (*Side, error) {
	switch {
	case options.Group != contracts.CutoffSmall && options.Group != contracts.CutoffRest:
		return nil, fmt.Errorf("listenerside: %q is no group of roles", options.Group)
	case options.Private == nil || options.Now == nil:
		return nil, errors.New("listenerside: the private projects and a clock are needed")
	}
	s := &Side{
		group: options.Group, request: ask, bus: of, sessions: sessions, private: options.Private, dispatch: options.Dispatch, now: options.Now,
		claims: newClaimsRead(leader{request: ask, stream: "KV_" + bus.RoleClaimBucket}),
		known:  knownRead{from: leader{request: ask, stream: "KV_" + bus.KnownSessionBucket}},
	}
	s.log = newLogRead(leader{request: ask, stream: bus.Stream}, options.Group, s.nameOf)
	return s, nil
}

// Read says what the log and the holder records hold of the group. The first reading reads the whole log, and one that
// its time cuts off goes on in the next. A mark of a lane counts only if it lies before the cutoff that the request
// names for it. The person of a holder is the one in the newest registration of its session: where the request names no
// cutoff, as before a first stop, each registration is read again, and else those of new holders and those that changed.
//
// Ended has each ID of the request of which the log holds a copy that the place does not cover and that was read or has
// ended, if no copy of this message waits. It was read if a session has confirmed it on its own subject, and has ended if
// its notice lies in the log. That one is named by the marks of its lane, and to Dispatch and to a daemon by its number.
// What a mark says is done counts for neither, since a mover marks what it has carried over too.
//
// In a lane a copy waits until a mark says that it is done or that its end has begun, and on the subject of a session
// until the session has confirmed it. A mark that nobody can read leaves the copy waiting.
//
// A listener hands a mover's copy on to a session without its name. The reading gives this message the name of the copy
// that it came from, as long as the log still holds the copy.
//
// Each question has the limit atleader.AnswerLimit. The records of the takeovers take a question each, so there the
// client's own limit for a question counts, which it keeps only under a context without a deadline.
func (s *Side) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	read, err := s.read(ctx, request)
	if err == nil {
		read.State = rolemove.ReadFound
		return read
	}
	read = rolemove.SideRead{State: rolemove.ReadUnknown, Cause: err.Error()}
	if refusedAs(err, nats.JSErrCodeStreamNotFound) {
		read.State = rolemove.ReadMissing
	}
	return read
}

func (s *Side) read(ctx context.Context, request rolemove.ReadRequest) (read rolemove.SideRead, err error) {
	if !request.Stopped {
		s.public = nil
	}
	q := question{group: s.group, small: map[string]bool{}, place: request.Place, cutoffs: map[uint8]uint64{}}
	for _, key := range request.Small {
		q.small[key] = true
	}
	for _, own := range request.After {
		if _, known := s.cutoffSubject(own.Store); !known {
			return read, fmt.Errorf("the request names a cutoff that the listeners' side does not have: %+v", own.Store)
		}
		if own.Store.Kind == rolemove.StoreLog {
			q.cutoffs[own.Store.Number] = own.Revision
		}
	}
	claimsCutoff, _ := s.cutoffSubject(rolemove.Store{Kind: rolemove.StoreClaims})
	var over passedOver
	both, reading := errgroup.WithContext(ctx)
	both.Go(func() (err error) {
		over, err = s.log.catchUp(reading, request.After)
		return err
	})
	both.Go(func() (err error) {
		if err = s.claims.catchUp(reading, claimsCutoff, request.After); err != nil {
			return err
		}
		if read.Holders, err = s.claims.holders(q); err != nil {
			return err
		}
		return s.register(reading, read.Holders, len(request.After) == 0)
	})
	if err := both.Wait(); err != nil {
		return read, err
	}
	q.over = over
	if s.log.takeovers {
		if s.takeovers, err = s.takeoverRecords(ctx); err != nil {
			return read, fmt.Errorf("read the records of takeovers: %w", err)
		}
		s.log.takeovers = false
	}
	q.takeovers = s.takeovers
	s.log.nameForwards()
	waiting := s.log.waiting(q)
	if err := s.confirmations(ctx, waiting); err != nil {
		return read, err
	}
	for number := range logStores() {
		at := rolemove.Store{Kind: rolemove.StoreLog, Number: number}
		subject, _ := s.cutoffSubject(at)
		read.Cutoffs = append(read.Cutoffs, cutoffRead(at, s.log.cutoffs[subject]))
		read.Positions = append(read.Positions, rolemove.Position{Store: at, Sequence: s.log.last, At: s.log.lastAt})
	}
	holders := rolemove.CutoffValue{}
	if f, written := s.claims.held[claimsCutoff]; written {
		holders = cutoffValue(f)
	}
	read.Cutoffs = append(read.Cutoffs, cutoffRead(rolemove.Store{Kind: rolemove.StoreClaims}, holders))
	read.Lanes, read.Gaps = s.log.lanes(q)
	owed, unknown, open := s.log.unread(q, waiting)
	if err := s.log.hold(ctx, owed); err != nil {
		return read, err
	}
	public := s.publicIn(ctx)
	for _, m := range owed {
		if fromDispatch(m.mail) && s.dispatch == "" {
			return read, fmt.Errorf("message %d on %s is from Dispatch, and ENVOY_DISPATCH_IDENTITY says that this stack has none. Correct that setting", m.seq, m.subject)
		}
		read.Messages = append(read.Messages, s.message(m, public))
		read.Positions[numberOf(m.role)].Read++
	}
	read.Ended = s.ended(request.Sent, waiting, open)
	for i := range read.Positions {
		read.Positions[i].Listed = read.Positions[i].Read
	}
	for _, subject := range slices.Compact(slices.Sorted(slices.Values(unknown))) {
		name, _, _ := bus.ParseKeptRoleSubject(subject)
		role, _ := roleNamed(name)
		read.Positions[numberOf(role)].Listed++
	}
	gaps, err := s.passedOver(ctx, q, read.Positions)
	read.Gaps = append(read.Gaps, gaps...)
	return read, err
}

func cutoffRead(at rolemove.Store, value rolemove.CutoffValue) rolemove.CutoffRead {
	read := rolemove.CutoffRead{Store: at, Keeps: 1}
	if value.Revision > 0 {
		read.Values = []rolemove.CutoffValue{value}
	}
	return read
}

func (s *Side) passedOver(ctx context.Context, q question, positions []rolemove.Position) (gaps []rolemove.Gap, err error) {
	for _, subject := range slices.Sorted(maps.Keys(q.over.counts)) {
		count := q.over.counts[subject]
		broken := fmt.Errorf("the leader of %s holds %d messages on %s that it cannot read: %s", bus.Stream, count, subject, q.over.numbers())
		name, _, lane := bus.ParseKeptRoleSubject(subject)
		role, nameless := roleNamed(name)
		session := contracts.SubjectSession(subject)
		switch {
		case lane && nameless == nil && !q.asks(role), isMark(subject) && !q.asks(roleOfMark(subject)), strings.HasPrefix(subject, bus.KeptExpiredSubjectPrefix):
		case lane && nameless == nil:
			gaps = append(gaps, s.log.unreadable(q, role, subject, positions)...)
		case session != "":
			floor, known, err := s.readFloor(ctx, session)
			if err != nil {
				return nil, fmt.Errorf("read how far session %s has read: %w", session, err)
			}
			if !known || len(q.over.among) == 0 || slices.Max(q.over.among) > floor {
				return nil, broken
			}
		case lane, isMark(subject), strings.HasPrefix(subject, bus.TakeoverSubjectPrefix), s.log.cutoffSubject(subject) != "":
			return nil, broken
		}
	}
	return gaps, nil
}

func (s *Side) readFloor(ctx context.Context, session string) (uint64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, atleader.AnswerLimit)
	defer cancel()
	return s.bus.SessionReadFloorAsItStands(ctx, session)
}

func (s *Side) takeoverRecords(ctx context.Context) ([]bus.StoredTakeoverRecord, error) {
	undated, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	return s.bus.TakeoverRecords(undated, "")
}

func (s *Side) confirmations(ctx context.Context, waiting []*mail) error {
	sessions := map[string][]*mail{}
	for _, m := range waiting {
		if m.session != "" && !m.read {
			sessions[m.session] = append(sessions[m.session], m)
		}
	}
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(atOnce)
	for name, unread := range sessions {
		reads.Go(func() error {
			floor, known, err := s.readFloor(ctx, name)
			if err != nil {
				return fmt.Errorf("read how far session %s has read: %w", name, err)
			}
			for _, m := range unread {
				m.read = known && m.seq <= floor
			}
			return nil
		})
	}
	return reads.Wait()
}
