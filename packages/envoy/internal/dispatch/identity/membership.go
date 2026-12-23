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
	// MembershipMaxAge is how long a confirmation of a person's membership stands: the first
	// request after it lapses refreshes the person's sign-in with the issuer, so someone the rule
	// no longer admits loses Dispatch within the hour.
	MembershipMaxAge = time.Hour
	// refreshTimeout bounds a refresh, which runs on a context of its own.
	refreshTimeout = 15 * time.Second
)

// Refresher renews a sign-in with its refresh token; *oidc.CodeFlow is the one Dispatch uses. Its
// error matches oidc.ErrGrantRefused when the issuer refused the refresh token, and
// oidc.ErrIssuerUnavailable when the issuer could not be asked or did not answer with a verified
// ID token.
type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (oidc.Session, error)
}

// Membership confirms that a person signed in through the sign-in issuer may still use Dispatch:
// a confirmation younger than MembershipMaxAge stands, and an older one is renewed by refreshing
// the person's sign-in. The confirmation's age is the people store's (the database's clock, as
// auth.PersonMembership.ConfirmedAge says), never this process's clock, so server processes whose
// clocks disagree still agree on when a confirmation lapses. A refresh the issuer refuses
// (oidc.ErrGrantRefused), or one whose ID token no longer names this person under Rule, ends
// every session the person holds: it advances their session generation and forgets their refresh
// token, so they sign in again or not at all. Under a rule that holds people (Rule.Holds) the end
// also records a hold (auth.EndHold), so their personal tokens and broker credentials are refused
// until they sign in again (Standing). Under a domain the refreshed token must also name the Google
// account the address's row records (Subject): an address Google gave to another account ends the
// same way, and a row no domain sign-in recorded ends forgetting its token and holding nobody. A
// refresh that fails for any other reason (the issuer is down, slow or answers what does not
// verify: oidc.ErrIssuerUnavailable) ends nothing: the request that found the confirmation lapsed
// is refused with ErrSignInUnavailable, since no one is served on a lapsed confirmation, and the
// session generation and refresh token stay, so the first request after the issuer answers again
// refreshes and is served.
type Membership struct {
	People   auth.PeopleStore
	Sessions auth.SessionStore
	SignIn   Refresher
	Rule     SignInRule

	// Clock bounds the refresh. A nil Clock uses clock.Real(). The confirmation's age is the
	// database's, and Standing's wait and pause are this process's wall clock.
	Clock clock.Timeouts
	Cache *Cache

	// refreshes holds one refresh per person in flight in this process: a page load's many
	// requests and Standing's calls share it. Another server process refreshes on its own, so two
	// processes that find one confirmation lapsed at once may each refresh it; each records the
	// refresh token its issuer answered, and the later write stands.
	refreshes singleflight.Group
	// started maps an address to the time the refresh of it in flight in this process began, so
	// Standing does not wait on one that has already run longer than standingWait.
	started sync.Map
	// paused maps an address to the time a refresh of it in this process last ended with Google
	// not reached (ErrSignInUnavailable); for standingPause after it, Standing starts no refresh.
	paused sync.Map
}

// Confirm returns how long email's confirmation still stands by the database's measure of its
// age, or MembershipMaxAge after a fresh confirmation. It returns ErrNoIdentity when the sign-in
// ended and ErrSignInUnavailable when the issuer could not renew a lapsed confirmation.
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
	// Read again under the flight: a refresh that finished just before this one began has
	// already confirmed the person.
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
