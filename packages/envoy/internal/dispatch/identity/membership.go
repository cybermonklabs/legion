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
	People   auth.PeopleStore
	Sessions auth.SessionStore
	SignIn   Refresher
	Rule     SignInRule

	Clock clock.Timeouts
	Cache *Cache

	refreshes singleflight.Group
}

func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	return m.confirm(ctx, email, false)
}

// ConfirmUntilCanceled stops waiting at the caller's deadline without canceling the shared refresh.
func (m *Membership) ConfirmUntilCanceled(ctx context.Context, email string) error {
	_, err := m.confirm(ctx, email, true)
	return err
}

func (m *Membership) confirm(ctx context.Context, email string, cancelWait bool) (time.Duration, error) {
	if _, stands, err := m.standing(ctx, email); err != nil || stands > 0 {
		return stands, err
	}
	refresh := func() (any, error) {
		c := m.Clock
		if c == nil {
			c = clock.Real()
		}
		refreshCtx, cancel := c.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		return m.refresh(refreshCtx, email)
	}
	var (
		stands any
		err    error
	)
	if cancelWait {
		select {
		case result := <-m.refreshes.DoChan(email, refresh):
			stands, err = result.Val, result.Err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	} else {
		stands, err, _ = m.refreshes.Do(email, refresh)
	}
	if err != nil {
		return 0, err
	}
	return stands.(time.Duration), nil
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
	membership, stands, err := m.standing(ctx, email)
	if err != nil || stands > 0 {
		return stands, err
	}
	if !m.Rule.CanRefresh(membership.Subject) {
		return 0, m.end(ctx, email, membership.Subject, "the address's sign-in recorded no Google account to confirm")
	}
	session, err := m.SignIn.Refresh(ctx, membership.RefreshToken)
	if errors.Is(err, oidc.ErrGrantRefused) {
		return 0, m.end(ctx, email, membership.Subject, err.Error())
	}
	if err != nil {
		slog.Warn("dispatch: the sign-in issuer could not confirm a lapsed membership; the request is refused and the sign-in kept", "error", redact.Class(err))
		return 0, fmt.Errorf("%w: %w", ErrSignInUnavailable, err)
	}
	person, err := m.Rule.Person(session.Claims)
	if err != nil {
		return 0, m.end(ctx, email, membership.Subject, err.Error())
	}
	if person != email {
		return 0, m.end(ctx, email, membership.Subject, "the refreshed sign-in names "+person)
	}
	subject, err := m.Rule.ConfirmSubject(session.Claims, membership.Subject)
	if err != nil {
		return 0, m.end(ctx, email, membership.Subject, err.Error())
	}
	if err := m.Rule.WriteConfirm(ctx, m.People, email, subject, session.RefreshToken); err != nil {
		return 0, err
	}
	return MembershipMaxAge, nil
}

func (m *Membership) standing(ctx context.Context, email string) (auth.PersonMembership, time.Duration, error) {
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return membership, 0, err
	}
	if !found || membership.RefreshToken == "" {
		return membership, 0, ErrNoIdentity
	}
	if !m.fresh(membership) {
		return membership, 0, nil
	}
	return membership, MembershipMaxAge - membership.ConfirmedAge, nil
}

func (m *Membership) end(ctx context.Context, email, subject, reason string) error {
	err := m.Rule.End(ctx, m.People, m.Sessions, email, subject, reason)
	m.Cache.ForgetLogin(email)
	return err
}

func (m *Membership) fresh(membership auth.PersonMembership) bool {
	return membership.Confirmed && membership.ConfirmedAge < MembershipMaxAge
}
