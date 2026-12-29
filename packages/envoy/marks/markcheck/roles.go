package markcheck

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const roleMailPrefix = "mailbox.role."

type lease struct {
	Holder string `json:"holder"`
	Owner  string `json:"owner"`
	Place  uint64 `json:"place"`
}

func leaseKey(role string) key { return key{rolesStore, "lease." + role} }

// Each reason for which a soft claim of a role is refused.
var (
	errMarked   = errors.New("the mark of its holder counts")
	errHoldTime = errors.New("the mark of its holder counted a moment ago")
	errHeard    = errors.New("its holder was heard a moment ago")
)

type roles struct {
	*process
	w     *world
	name  string
	conn  *nats.Conn
	api   bus.JetStreamAPI
	store *markstore.Store
	isOff atomic.Bool

	judging sync.Mutex
	mu      sync.Mutex
	counted map[string]time.Time
	counts  map[string]bool
}

func (w *world) startRoles(name string) *roles {
	return w.startRolesOn(name, w.connect(adminName))
}

// startRolesOn starts a role service that reads the marks over the connection marksOver.
func (w *world) startRolesOn(name string, marksOver *nats.Conn) *roles {
	w.t.Helper()
	r := &roles{w: w, name: name, conn: w.connect(adminName), counted: map[string]time.Time{}, counts: map[string]bool{}}
	r.api = bus.JetStreamAPI{Requests: r.conn}
	var err error
	r.store, err = markstore.New(marksOver, name, nil)
	require.NoError(w.t, err)
	r.process = w.start(w.ages.pass, r.pass)
	return r
}

func (r *roles) claims(ctx context.Context, role, owner, session string, isSoft bool) error {
	if r.isOff.Load() {
		return errStopped
	}
	var held lease
	revision, err := read(ctx, r.api, leaseKey(role), &held)
	if err != nil {
		return err
	}
	if isSoft && held.Holder != "" && held.Holder != session {
		if err := r.isFree(ctx, held.Owner, held.Holder); err != nil {
			return err
		}
	}
	if _, err := write(ctx, r.conn, leaseKey(role), lease{session, owner, held.Place}, revision); err != nil {
		return err
	}
	return r.judge(ctx, owner, session)
}

func (r *roles) isFree(ctx context.Context, owner, session string) error {
	standing, err := r.standing(ctx, owner, session)
	switch {
	case err != nil:
		return err
	case standing.Counts():
		return errMarked
	case time.Since(r.lastCounted(session)) < r.w.ages.hold:
		return errHoldTime
	}
	if err := r.w.holds.pass(ctx, r.name+" has read the mark"); err != nil {
		return err
	}
	heard, err := silentSince(ctx, r.api, session)
	if err == nil && time.Since(heard) < r.w.ages.silence {
		return errHeard
	}
	return err
}

func (r *roles) standing(ctx context.Context, owner, session string) (marks.Standing, error) {
	reading, err := r.store.Read(ctx, owner, session)
	if err != nil {
		return marks.Unknown, err
	}
	standing, mark := reading.Judge(bothOwners)
	if standing == marks.Ended && reading.Mark.Stored.IsZero() {
		standing = marks.Unknown
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case standing.Counts():
		r.counted[session] = time.Now()
	case standing == marks.Ended:
		for _, at := range []time.Time{mark.At, reading.Mark.Stored} {
			if at.After(r.counted[session]) {
				r.counted[session] = at
			}
		}
	case standing == marks.Absent && r.counts[session]:
		r.counted[session] = time.Now()
	}
	r.counts[session] = standing.Counts()
	return standing, nil
}

func (r *roles) lastCounted(session string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counted[session]
}

func (r *roles) sends(ctx context.Context, role, text string) error {
	if r.isOff.Load() {
		return errStopped
	}
	if _, err := kvpublish.Put(ctx, r.conn, roleMailPrefix+role, []byte(text)); err != nil {
		return err
	}
	var held lease
	if _, err := read(ctx, r.api, leaseKey(role), &held); err != nil || held.Holder == "" {
		return err
	}
	return r.judge(ctx, held.Owner, held.Holder)
}

func (r *roles) takes(ctx context.Context, role string) (texts []string, err error) {
	var held lease
	revision, err := read(ctx, r.api, leaseKey(role), &held)
	if err != nil {
		return nil, err
	}
	for {
		next, err := bus.NextValue(ctx, r.api, mailboxStore, roleMailPrefix+role, held.Place+1)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, err
		}
		held.Place = next.Seq
		texts = append(texts, string(next.Data))
	}
	_, err = write(ctx, r.conn, leaseKey(role), held, revision)
	return texts, err
}

func (r *roles) leases(ctx context.Context) (map[string]lease, error) {
	subjects, err := bus.ListSubjects(ctx, r.api, rolesStore, leaseKey(">").subject())
	leases := map[string]lease{}
	for _, subject := range subjects {
		var held lease
		role := strings.TrimPrefix(subject, leaseKey("").subject())
		if _, err := read(ctx, r.api, leaseKey(role), &held); err != nil {
			return nil, err
		}
		leases[role] = held
	}
	return leases, err
}

func (r *roles) mailWaits(ctx context.Context, session string) (bool, error) {
	leases, err := r.leases(ctx)
	if err != nil {
		return false, err
	}
	for role, held := range leases {
		if held.Holder != session {
			continue
		}
		last, err := bus.LastValue(ctx, r.api, mailboxStore, roleMailPrefix+role, r.name)
		if err != nil {
			return false, err
		}
		if last.Seq > held.Place {
			return true, nil
		}
	}
	return false, nil
}

func (r *roles) judge(ctx context.Context, owner, session string) error {
	r.judging.Lock()
	defer r.judging.Unlock()
	name, err := native.RolesKey(owner, session)
	if err != nil {
		return err
	}
	at := key{rolesStore, name}
	stored, err := bus.LastValue(ctx, r.api, rolesStore, at.subject(), r.name)
	if err != nil {
		return err
	}
	answer, _ := native.DecodeAnswer(stored.Data)
	reading, err := r.store.Read(ctx, owner, session)
	if err != nil {
		return err
	}
	standing, mark := reading.Judge(bothOwners)
	isMissing := reading.Mark.Data == nil && !reading.Mark.IsUnreadable
	answered, isLeft := marks.AnsweredMark(native.MarkKindRoles, stored.Data)
	id := cmp.Or(answered, mark.ID)
	switch {
	case stored.Data != nil && (answered != "" && reading.Ends(answered) || answered == "" && !standing.Counts()):
		return kvpublish.Delete(ctx, r.conn, at.subject(), stored.Seq)
	case answered != "" && answer.State == native.AnswerStateWaits, answered == "" && standing != marks.Stands:
		return nil
	}
	doesWait := standing == marks.Unknown && !isMissing || isLeft && answered == ""
	if !doesWait {
		if doesWait, err = r.mailWaits(ctx, session); err != nil {
			return err
		}
	}
	next := native.Answer{ID: id, State: native.AnswerStateNone}
	switch {
	case doesWait:
		next.State, next.Since = native.AnswerStateWaits, time.Now()
	case answered != "", reading.IsOwnerGone():
		return nil
	}
	value, err := native.EncodeAnswer(next)
	if err != nil {
		return err
	}
	if err := r.w.holds.pass(ctx, r.name+" writes "+next.State); err != nil {
		return err
	}
	_, err = kvpublish.Update(ctx, r.conn, at.subject(), value, stored.Seq)
	return err
}

func (r *roles) pass(ctx context.Context) error {
	if r.isOff.Load() {
		return nil
	}
	news, err := r.store.Since(ctx, markstore.Position{})
	if err != nil {
		return err
	}
	names := map[native.MarkKeyName]struct{}{}
	for _, entry := range news.Entries {
		names[native.MarkKeyName{Owner: entry.Owner, Session: entry.Session}] = struct{}{}
	}
	prefix := key{rolesStore, ""}.subject()
	answered, err := bus.ListSubjects(ctx, r.api, rolesStore, prefix+native.MarkKindRoles+".*.*")
	failures := []error{err}
	for _, subject := range answered {
		if name, ok := native.ParseMarkKey(strings.TrimPrefix(subject, prefix)); ok {
			names[native.MarkKeyName{Owner: name.Owner, Session: name.Session}] = struct{}{}
		}
	}
	for name := range names {
		failures = append(failures, r.judge(ctx, name.Owner, name.Session))
	}
	leases, err := r.leases(ctx)
	failures = append(failures, err)
	for _, held := range leases {
		_, err := r.standing(ctx, held.Owner, held.Holder)
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}
