package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/poolguard"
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

	Clock       clock.Timeouts
	Cache       *Cache
	TimingScale clock.DurationScale

	refreshes singleflight.Group
	started   sync.Map
	paused    sync.Map
}

// Confirm answers how much longer email's membership stands, and asks the issuer again where its
// confirmation is MembershipMaxAge old. Where the same account's newer sign-in or another process's
// confirmation replaced the sign-in it asked about, it answers for what the row holds now: the
// issuer may give a new refresh token with each refresh, after which it refuses the old one.
func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	return m.confirm(ctx, ctx, email, nil, false)
}

func (m *Membership) ConfirmUntilCanceled(ctx context.Context, email string) error {
	_, err := m.confirm(ctx, ctx, email, nil, true)
	return err
}

var errConfirmationStartWindow = errors.New("the membership pass's refresh start window ended")

func (m *Membership) confirm(ctx, beforeStart context.Context, email string, mayStart func() bool, cancelWait bool) (time.Duration, error) {
	membership, found, err := m.People.Membership(beforeStart, email)
	if err == nil && found && m.fresh(membership) {
		return MembershipMaxAge - membership.ConfirmedAge, nil
	}
	if mayStart != nil && !mayStart() {
		return 0, errConfirmationStartWindow
	}
	if err != nil {
		return 0, err
	}
	if !found || membership.RefreshToken == "" {
		return 0, ErrNoIdentity
	}
	flight := m.flight(ctx, email)
	var result singleflight.Result
	if !cancelWait {
		result = <-flight
	} else {
		select {
		case result = <-flight:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if result.Err != nil {
		return 0, result.Err
	}
	return result.Val.(time.Duration), nil
}

func (m *Membership) flight(ctx context.Context, email string) <-chan singleflight.Result {
	detached := poolguard.ForConcurrentWorker(store.WithoutBeforeCommit(context.WithoutCancel(ctx)))
	return m.refreshes.DoChan(email, func() (any, error) {
		c := m.Clock
		if c == nil {
			c = clock.Real()
		}
		refreshCtx, cancel := c.WithTimeout(detached, m.TimingScale.Duration(refreshTimeout))
		defer cancel()
		m.started.Store(email, time.Now())
		defer m.started.Delete(email)
		stands, err := m.recoveredRefresh(refreshCtx, email)
		if errors.Is(err, ErrSignInUnavailable) {
			m.paused.Store(email, time.Now())
		} else {
			m.paused.Delete(email)
		}
		return stands, err
	})
}

func (m *Membership) recoveredRefresh(ctx context.Context, email string) (stands time.Duration, err error) {
	defer func() {
		if panicked := recover(); panicked != nil {
			slog.Error("dispatch: the refresh of a lapsed membership panicked; the request is refused and the sign-in kept", "email", email, "panic", fmt.Sprint(panicked), "stack", string(debug.Stack()))
			err = fmt.Errorf("%w: the refresh panicked: %v", ErrSignInUnavailable, panicked)
		}
	}()
	return m.refresh(ctx, email)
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
	if !m.Rule.CanRefresh(membership.Subject) {
		return 0, m.end(ctx, email, membership, auth.EndForget, "the address's sign-in recorded no Google account to confirm")
	}
	session, err := m.SignIn.Refresh(ctx, membership.RefreshToken)
	if errors.Is(err, oidc.ErrGrantRefused) {
		if err := m.end(ctx, email, membership, m.refusalMode(), oidc.ErrGrantRefused.Error()); !errors.Is(err, ErrSignInReplaced) {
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
		return 0, m.end(ctx, email, membership, m.refusalMode(), err.Error())
	}
	if person != email {
		return 0, m.end(ctx, email, membership, m.refusalMode(), "the refreshed sign-in names "+person)
	}
	if err := m.Rule.ConfirmSubject(session.Claims, membership.Subject); err != nil {
		return 0, m.end(ctx, email, membership, m.refusalMode(), err.Error())
	}
	confirmed, err := m.People.ConfirmJudged(ctx, email, membership, session.RefreshToken, session.Claims.HostedDomain)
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

func (m *Membership) end(ctx context.Context, email string, judged auth.PersonMembership, mode auth.EndMode, reason string) error {
	ended, err := m.People.EndJudged(ctx, email, judged, mode)
	m.Cache.ForgetLogin(email)
	if err != nil {
		return err
	}
	if !ended {
		slog.Info("dispatch: a failed confirmation ended nothing: a newer sign-in or confirmation has replaced the refresh token it judged, or that sign-in had already ended", "email", email, "reason", reason)
		return ErrSignInReplaced
	}
	m.Rule.EndLog(email, mode, reason)
	switch mode {
	case auth.EndHold:
		return ErrEndedHeld
	case auth.EndKeep:
		return ErrEndedKept
	default:
		return ErrEndedForgot
	}
}

func (m *Membership) refusalMode() auth.EndMode {
	if m.Rule.Holds() {
		return auth.EndHold
	}
	return auth.EndForget
}

func (m *Membership) fresh(membership auth.PersonMembership) bool {
	return membership.Confirmed && membership.ConfirmedAge < MembershipMaxAge
}
