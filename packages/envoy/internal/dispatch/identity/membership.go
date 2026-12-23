package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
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
// token, so they sign in again or not at all. Under a domain the refreshed token must also name the
// Google account the address's row records (Subject): an address Google gave to another account,
// or a row no domain sign-in recorded, ends the same way. A refresh that fails for any other
// reason (the issuer is down, slow or answers what does not verify: oidc.ErrIssuerUnavailable)
// ends nothing: the request that found the confirmation lapsed is refused with
// ErrSignInUnavailable, since no one is served on a lapsed confirmation, and the session
// generation and refresh token stay, so the first request after the issuer answers again
// refreshes and is served.
type Membership struct {
	People   auth.PeopleStore
	Sessions auth.SessionStore
	SignIn   Refresher
	Rule     SignInRule

	// Clock bounds the refresh, not the confirmation's age. A nil Clock uses clock.Real().
	Clock clock.Timeouts
	// Cache is the process's identity cache, the one the CookieIdentity holding this Membership
	// keeps its entries in: every end of a sign-in drops the person's entries from it once the
	// end has committed (end). Nil drops nothing.
	Cache *Cache

	// refreshes holds one refresh per person in flight in this process: a page load's many
	// requests share it. Another server process refreshes on its own, so two processes that find
	// one confirmation lapsed at once may each refresh it; each records the refresh token its
	// issuer answered, and the later write stands.
	refreshes singleflight.Group
}

// Confirm returns how long email's confirmation still stands, by the store's measure of its age
// (MembershipMaxAge less auth.PersonMembership.ConfirmedAge, or MembershipMaxAge after a refresh
// this call made or waited for), when email may still use Dispatch. Otherwise it returns
// ErrNoIdentity when their sign-in has ended (now or earlier), an error matching
// ErrSignInUnavailable, the refresh's own failure in its chain, when the confirmation has lapsed
// and the issuer could not renew it now, and any other error when the membership could not be
// read or recorded. The refresh is bounded by refreshTimeout on m.Clock.
func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	if found && m.fresh(membership) {
		return MembershipMaxAge - membership.ConfirmedAge, nil
	}
	// The refresh belongs to the person, not to the request that found it due: a browser
	// hanging up must neither cancel it nor have its cancellation read as the issuer's refusal.
	stands, err, _ := m.refreshes.Do(email, func() (any, error) {
		c := m.Clock
		if c == nil {
			c = clock.Real()
		}
		refreshCtx, cancel := c.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		return m.refresh(refreshCtx, email)
	})
	if err != nil {
		return 0, err
	}
	return stands.(time.Duration), nil
}

// ConfirmCurrent is the membership fence inside a command transaction. The
// caller confirms at admission, before opening the transaction, where Confirm
// can renew or end a lapsed sign-in independently of the command. This read
// refuses a confirmation that has since ended or lapsed.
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

// refresh renews email's lapsed confirmation with the issuer, and answers how long the
// confirmation stands once it has: MembershipMaxAge after its own write, or what is left of one
// a refresh just before it wrote.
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
		return 0, m.end(ctx, email, membership.Subject, "the address's sign-in recorded no Google account to confirm")
	}
	session, err := m.SignIn.Refresh(ctx, membership.RefreshToken)
	if errors.Is(err, oidc.ErrGrantRefused) {
		return 0, m.end(ctx, email, membership.Subject, err.Error())
	}
	if err != nil {
		slog.Warn("dispatch: the sign-in issuer could not confirm a lapsed membership; the request is refused and the sign-in kept", "email", email, "error", err)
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

// end ends email's sign-in under m.Rule's end policy (SignInRule.End), then drops email's entries
// from m.Cache, so this process's next request on any of their cookies reads the end. It drops
// them whatever the end answered: a drop costs one read, and an end that failed may have
// committed part of its writes.
func (m *Membership) end(ctx context.Context, email, subject, reason string) error {
	err := m.Rule.End(ctx, m.People, m.Sessions, email, subject, reason)
	m.Cache.ForgetLogin(email)
	return err
}

// fresh reports whether membership's confirmation stands: it exists and the store measures it
// younger than MembershipMaxAge.
func (m *Membership) fresh(membership auth.PersonMembership) bool {
	return membership.Confirmed && membership.ConfirmedAge < MembershipMaxAge
}
