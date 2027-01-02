package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	MembershipMaxAge = time.Hour
	refreshTimeout   = 15 * time.Second
)

type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (oidc.Session, error)
}

type Membership struct {
	People auth.PeopleStore
	SignIn Refresher
	Rule   SignInRule

	Clock clock.Timeouts
	Cache *Cache

	refreshes connwait.Group
}

// Confirm answers how much longer email's membership stands, and asks the issuer again where its
// confirmation is MembershipMaxAge old. Where the same account's newer sign-in or another process's
// confirmation replaced the sign-in it asked about, it answers for what the row holds now: the
// issuer may give a new refresh token with each refresh, after which it refuses the old one. For that
// reason the check of an open socket shares a renewal that a request began, and no other read of one.
func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	return m.confirm(ctx, email, false)
}

// ConfirmUntilCanceled stops waiting at the caller's deadline without canceling the shared refresh.
func (m *Membership) ConfirmUntilCanceled(ctx context.Context, email string) error {
	_, err := m.confirm(ctx, email, true)
	return err
}

func (m *Membership) confirm(ctx context.Context, email string, cancelWait bool) (time.Duration, error) {
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	if !found || membership.RefreshToken == "" {
		return 0, ErrNoIdentity
	}
	if m.fresh(membership) {
		return MembershipMaxAge - membership.ConfirmedAge, nil
	}
	answers, joined, leave := m.refreshes.DoChanForAll(ctx, email, func(ctx context.Context) (any, error) {
		return m.refresh(ctx, email)
	})
	defer leave()
	var answer singleflight.Result
	select {
	case answer = <-answers:
	case <-joined.Done():
		if _, refused := connwait.Refused(joined.Err()); refused || cancelWait {
			return 0, joined.Err()
		}
		if err := connwait.EndedOnRefusal(ctx); err != nil {
			return 0, err
		}
		answer = <-answers
	}
	if answer.Err != nil {
		return 0, answer.Err
	}
	return answer.Val.(time.Duration), nil
}

func (m *Membership) ConfirmCurrent(ctx context.Context, email string, read func(context.Context, string) (auth.PersonMembership, bool, error)) error {
	membership, found, err := read(ctx, email)
	if err != nil {
		return err
	}
	switch {
	case found && m.fresh(membership):
		return nil
	case !found || membership.RefreshToken == "":
		return ErrNoIdentity
	default:
		return ErrSignInUnavailable
	}
}

func (m *Membership) refresh(ctx context.Context, email string) (time.Duration, error) {
	c := m.Clock
	if c == nil {
		c = clock.Real()
	}
	asking, cancel := c.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	wanted, done := connwait.WhileWanted(asking)
	defer done()
	membership, found, err := m.People.Membership(wanted, email)
	if err != nil {
		return 0, err
	}
	if !found || membership.RefreshToken == "" {
		return 0, ErrNoIdentity
	}
	if m.fresh(membership) {
		return MembershipMaxAge - membership.ConfirmedAge, nil
	}
	if !m.Rule.CanRefresh(membership.Subject) {
		return 0, m.end(wanted, email, membership, "the address's sign-in recorded no Google account to confirm")
	}
	done()
	if err := connwait.EndedOnRefusal(wanted); err != nil {
		return 0, err
	}
	connwait.NoteOutsideCall(ctx)
	session, err := m.SignIn.Refresh(asking, membership.RefreshToken)
	refused := errors.Is(err, oidc.ErrGrantRefused)
	if err == nil || refused {
		connwait.Unbound(ctx)
	}
	if refused {
		if err := m.end(ctx, email, membership, oidc.ErrGrantRefused.Error()); !errors.Is(err, ErrSignInReplaced) {
			return 0, err
		}
		return m.replacement(ctx, email, membership)
	}
	if err != nil {
		slog.Warn("dispatch: the sign-in issuer could not confirm a lapsed membership; the request is refused and the sign-in kept", "error", redact.Class(err))
		return 0, fmt.Errorf("%w: %w", ErrSignInUnavailable, err)
	}
	person, err := m.Rule.Person(session.Claims)
	if err != nil {
		return 0, m.end(ctx, email, membership, err.Error())
	}
	if person != email {
		return 0, m.end(ctx, email, membership, "the refreshed sign-in names "+person)
	}
	if err := m.Rule.ConfirmSubject(session.Claims, membership.Subject); err != nil {
		return 0, m.end(ctx, email, membership, err.Error())
	}
	confirmed, err := m.People.ConfirmJudged(ctx, email, membership, session.RefreshToken)
	if err != nil {
		return 0, err
	}
	if !confirmed {
		m.Cache.ForgetLogin(email)
		return m.replacement(ctx, email, membership)
	}
	return MembershipMaxAge, nil
}

func (m *Membership) replacement(ctx context.Context, email string, judged auth.PersonMembership) (time.Duration, error) {
	current, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	if !found || current.Subject != judged.Subject || !m.fresh(current) {
		return 0, ErrSignInReplaced
	}
	return MembershipMaxAge - current.ConfirmedAge, nil
}

func (m *Membership) end(ctx context.Context, email string, judged auth.PersonMembership, reason string) error {
	ended, err := m.People.EndJudged(ctx, email, judged)
	m.Cache.ForgetLogin(email)
	if err != nil {
		return err
	}
	if !ended {
		slog.Info("dispatch: a failed confirmation ended nothing: a newer sign-in or confirmation has replaced the refresh token it judged, or that sign-in had already ended", "email", email, "reason", reason)
		return ErrSignInReplaced
	}
	m.Rule.EndLog(email, reason)
	return ErrNoIdentity
}

func (m *Membership) fresh(membership auth.PersonMembership) bool {
	return membership.Confirmed && membership.ConfirmedAge < MembershipMaxAge
}
