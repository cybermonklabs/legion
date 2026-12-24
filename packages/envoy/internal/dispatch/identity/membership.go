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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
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
	People   auth.PeopleStore
	Sessions auth.SessionStore
	SignIn   Refresher
	Rule     SignInRule

	Clock clock.Timeouts
	Cache *Cache

	refreshes singleflight.Group
	// started maps an address to the time the refresh of it in flight in this process began, so
	// Standing does not wait on one that has already run longer than standingWait.
	started sync.Map
	// paused maps an address to the time a refresh of it in this process last ended with Google
	// not reached (ErrSignInUnavailable); for standingPause after it, Standing starts no refresh.
	paused sync.Map
}

func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	return m.confirm(ctx, ctx, email, nil)
}

// errConfirmationStartWindow means a pass did not start or join a refresh.
var errConfirmationStartWindow = errors.New("the membership pass's refresh start window ended")

// confirm bounds the initial read and the start of a pass's refresh separately
// from the refresh itself. A request has no separate start window.
func (m *Membership) confirm(ctx, beforeStart context.Context, email string, mayStart func() bool) (time.Duration, error) {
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
	flight := m.flight(ctx, email)
	var result singleflight.Result
	if mayStart == nil {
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

// flight starts, or joins, the one refresh of email in flight in this process, bounded by
// refreshTimeout on m.Clock. The refresh belongs to the person, not to the caller that found it
// due: a browser hanging up must neither cancel it nor have its cancellation read as the issuer's
// refusal, and a caller that stops waiting (Standing) leaves it to run to its bound while the
// request goes on. So it runs on ctx's values alone, with a connection mark of its own
// (poolguard.ForConcurrentWorker) and none of a keyed request's commit step
// (store.WithoutBeforeCommit): what it writes is the person's, no part of the request's write.
func (m *Membership) flight(ctx context.Context, email string) <-chan singleflight.Result {
	detached := poolguard.ForConcurrentWorker(store.WithoutBeforeCommit(context.WithoutCancel(ctx)))
	return m.refreshes.DoChan(email, func() (any, error) {
		c := m.Clock
		if c == nil {
			c = clock.Real()
		}
		refreshCtx, cancel := c.WithTimeout(detached, refreshTimeout)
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

// recoveredRefresh is refresh with a panic in it read as a refresh that failed as if the issuer
// could not be reached (ErrSignInUnavailable), so it holds and forgets nobody, and logged at ERROR
// with the person and the stack. The flight runs on a goroutine of its own, where no HTTP server's
// recover catches a panic, so one would otherwise end the process.
func (m *Membership) recoveredRefresh(ctx context.Context, email string) (stands time.Duration, err error) {
	defer func() {
		if panicked := recover(); panicked != nil {
			slog.Error("dispatch: the refresh of a lapsed membership panicked; the request is refused and the sign-in kept", "email", email, "panic", fmt.Sprint(panicked), "stack", string(debug.Stack()))
			err = fmt.Errorf("%w: the refresh panicked: %v", ErrSignInUnavailable, panicked)
		}
	}()
	return m.refresh(ctx, email)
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
		return 0, m.end(ctx, email, membership, m.refusalMode(), err.Error())
	}
	if err != nil {
		slog.Warn("dispatch: the sign-in issuer could not confirm a lapsed membership; the request is refused and the sign-in kept", "email", email, "error", err)
		return 0, fmt.Errorf("%w: %w", ErrSignInUnavailable, err)
	}
	person, err := m.Rule.Person(session.Claims)
	if err != nil {
		return 0, m.end(ctx, email, membership, m.refusalMode(), err.Error())
	}
	if person != email {
		return 0, m.end(ctx, email, membership, m.refusalMode(), "the refreshed sign-in names "+person)
	}
	subject, err := m.Rule.ConfirmSubject(session.Claims, membership.Subject)
	if err != nil {
		return 0, m.end(ctx, email, membership, m.refusalMode(), err.Error())
	}
	if err := m.Rule.WriteConfirm(ctx, m.People, email, subject, membership.TokenRead, session.RefreshToken, session.Claims.HostedDomain); err != nil {
		return 0, err
	}
	return MembershipMaxAge, nil
}

// end guards the write with the subject and token the refresh read. Drop the person's entries
// after the write returns; even an error may follow a commit that the store could not confirm.
func (m *Membership) end(ctx context.Context, email string, membership auth.PersonMembership, mode auth.EndMode, reason string) error {
	err := m.Rule.End(ctx, m.People, m.Sessions, email, membership.Subject, membership.TokenRead, mode, reason)
	m.Cache.ForgetLogin(email)
	return err
}

// refusalMode is how a refresh that Google, or the rule, refused ends the sign-in: with a hold
// under a rule that holds people, and forgetting the token under the sign-in pool's, which holds
// nobody.
func (m *Membership) refusalMode() auth.EndMode {
	if m.Rule.Holds() {
		return auth.EndHold
	}
	return auth.EndForget
}

// fresh reports whether membership's confirmation stands: it exists and the store measures it
// younger than MembershipMaxAge.
func (m *Membership) fresh(membership auth.PersonMembership) bool {
	return membership.Confirmed && membership.ConfirmedAge < MembershipMaxAge
}
