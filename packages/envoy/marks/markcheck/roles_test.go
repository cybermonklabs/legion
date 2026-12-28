//go:build natslive

package markcheck_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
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

// lease is who holds a role, and up to which copy the role's mail is handled.
type lease struct {
	Holder string `json:"holder"`
	Owner  string `json:"owner"`
	Place  uint64 `json:"place"`
}

func leaseKey(role string) key { return key{rolesStore, "lease." + role} }

var errHeld = errors.New("the role is held")

// roles stands in for the role service (INFRA-7055): leases, the mail of roles, and its answer to a mark.
type roles struct {
	*process
	w     *world
	name  string
	conn  *nats.Conn
	api   bus.JetStreamAPI
	store *markstore.Store
	isOff atomic.Bool

	mu      sync.Mutex
	counted map[string]time.Time
}

func (w *world) startRoles(name string) *roles {
	w.t.Helper()
	r := &roles{w: w, name: name, conn: w.connect(adminName), counted: map[string]time.Time{}}
	r.api = bus.JetStreamAPI{Requests: r.conn}
	var err error
	r.store, err = markstore.New(r.conn, name, nil)
	require.NoError(w.t, err)
	r.process = w.start(w.ages.pass, r.pass)
	return r
}

// claims gives role to session. A soft claim takes it from nobody who is heard, or whose mark counts or
// did so within the hold.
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
		if isFree, err := r.isFree(ctx, held.Owner, held.Holder); err != nil || !isFree {
			return errors.Join(errHeld, err)
		}
	}
	if _, err := write(ctx, r.conn, leaseKey(role), lease{session, owner, held.Place}, revision); err != nil {
		return err
	}
	return r.judge(ctx, owner, session)
}

func (r *roles) isFree(ctx context.Context, owner, session string) (bool, error) {
	standing, err := r.standing(ctx, owner, session)
	if err != nil {
		return false, err
	}
	if standing.Counts() || time.Since(r.lastCounted(session)) < r.w.ages.hold {
		return false, nil
	}
	if err := r.w.holds.pass(ctx, r.name+" has read the mark"); err != nil {
		return false, err
	}
	heard, err := silentSince(ctx, r.api, session)
	return time.Since(heard) >= r.w.ages.silence, err
}

// standing judges the mark, and keeps when it last counted. An end holds the role from its own time on.
func (r *roles) standing(ctx context.Context, owner, session string) (marks.Standing, error) {
	reading, err := r.store.Read(ctx, owner, session)
	standing, mark := marks.Unknown, native.Mark{}
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
	case err != nil:
		return marks.Unknown, err
	default:
		standing, mark = reading.Judge(bothOwners)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case standing.Counts():
		r.counted[session] = time.Now()
	case standing == marks.Ended && mark.At.After(r.counted[session]):
		r.counted[session] = mark.At
	}
	return standing, nil
}

func (r *roles) lastCounted(session string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counted[session]
}

// sends stores a message for role, and wakes a marked holder.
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

// takes gives the holder the mail of its role.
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

// judge writes the answer to owner's mark on session. The mark is read last.
func (r *roles) judge(ctx context.Context, owner, session string) error {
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
	standing, mark := marks.Unknown, native.Mark{}
	reading, err := r.store.Read(ctx, owner, session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
	case err != nil:
		return err
	default:
		standing, mark = reading.Judge(nil)
	}
	next := native.Answer{ID: answer.ID, State: native.AnswerStateWaits, Since: time.Now()}
	switch standing {
	case marks.Absent, marks.Ended:
		if stored.Data == nil {
			return nil
		}
		return kvpublish.Delete(ctx, r.conn, at.subject(), stored.Seq)
	case marks.Unknown:
		if answer.State != native.AnswerStateNone {
			return nil
		}
	case marks.Stands:
		if answer.ID == mark.ID && answer.State == native.AnswerStateWaits {
			return nil
		}
		doesWait, err := r.mailWaits(ctx, session)
		if err != nil {
			return err
		}
		next.ID = mark.ID
		if !doesWait {
			next.State, next.Since = native.AnswerStateNone, time.Time{}
			if answer.ID == mark.ID && answer.State == native.AnswerStateNone {
				return nil
			}
		}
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

// pass judges each mark and each holder again.
func (r *roles) pass(ctx context.Context) error {
	if r.isOff.Load() {
		return nil
	}
	news, err := r.store.Since(ctx, markstore.Position{})
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range slices.Concat(news.Entries, news.Unreadable) {
		failures = append(failures, r.judge(ctx, entry.Owner, entry.Session))
	}
	leases, err := r.leases(ctx)
	failures = append(failures, err)
	for _, held := range leases {
		_, err := r.standing(ctx, held.Owner, held.Holder)
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func numbered(text string, number int) string { return text + "-" + strconv.Itoa(number) }
