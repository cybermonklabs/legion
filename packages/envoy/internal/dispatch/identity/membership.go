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
	SignIn   Refresher
	Rule     SignInRule
	Passkeys PasskeyConfirmer

	Clock clock.Timeouts
	Cache *Cache

	refreshes singleflight.Group
}

// Confirm answers how much longer email's membership stands, and asks the issuer again where its
// confirmation is MembershipMaxAge old. Where the same account's newer sign-in or another process's
// confirmation replaced the sign-in it asked about, it answers for what the row holds now: the
// issuer may give a new refresh token with each refresh, after which it refuses the old one. Where the
// address also holds a passkey account, the membership stands no longer than that passkey's own
// confirmation (confirm).
func (m *Membership) Confirm(ctx context.Context, email string) (time.Duration, error) {
	_, left, err := m.confirm(ctx, email, false, false, nil)
	return left, err
}

// ConfirmUntilCanceled stops waiting at the caller's deadline without canceling the shared refresh,
// and confirms as Confirm does. It answers the moment the membership's confirmation ends, on the
// Membership's Clock, so that a caller who waited on it counts none of the wait twice.
func (m *Membership) ConfirmUntilCanceled(ctx context.Context, email string) (time.Time, error) {
	until, _, err := m.confirm(ctx, email, true, false, nil)
	return until, err
}

// confirm answers when email's membership's confirmation ends, and how much of it is left at the
// moment it answers. Each read and recheck dates the end of its confirmation from before it began,
// so that a slow recheck of one of an address's methods cannot carry another method's earlier answer
// past that answer's end: where the earliest end has come by the time the last recheck answers,
// confirm reads and rechecks once more, and refuses where that answer has ended too. beforeRefresh,
// where it is not nil, runs before each refresh (an ask of the issuer, a passkey recheck, or a join
// of another request's), and its error refuses without the refresh.
func (m *Membership) confirm(ctx context.Context, email string, cancelWait, passkeySession bool, beforeRefresh func(context.Context) error) (time.Time, time.Duration, error) {
	for range 2 {
		until, err := m.confirmUntil(ctx, email, cancelWait, passkeySession, beforeRefresh)
		if err != nil {
			return time.Time{}, 0, err
		}
		if left := until.Sub(m.now()); left > 0 {
			return until, left, nil
		}
	}
	return time.Time{}, 0, fmt.Errorf("%w: the membership's confirmation ended before its recheck answered", ErrSignInUnavailable)
}

func (m *Membership) confirmUntil(ctx context.Context, email string, cancelWait, passkeySession bool, beforeRefresh func(context.Context) error) (time.Time, error) {
	readAt := m.now()
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return time.Time{}, err
	}
	// A passkey member holds no refresh token; the shared refresh confirms them by their passkey.
	passkey := passkeySession || membership.RefreshToken == ""
	if !found || (passkey && (!membership.PasskeyConfirmed || m.Passkeys == nil)) {
		return time.Time{}, ErrNoIdentity
	}
	if passkey {
		return m.confirmOnce(ctx, email, cancelWait, true, readAt, passkeyLeft(membership), beforeRefresh)
	}
	// A Google confirmation says nothing of the same address's passkey invitation. While the address
	// holds a passkey account, each of its sign-ins, with the command-bar grants and push subscriptions
	// the sign-ins made, stands only while the passkey's confirmation does, and a lapsed one is rechecked
	// here first: an invitation that went ends the account, and with its generation every sign-in of the
	// address, within the hour whether or not the sweep (Passkeys.SweepUninvited) kept up, and a recheck
	// that fails refuses.
	var passkeyUntil time.Time
	if m.holdsPasskey(membership) {
		if passkeyUntil, err = m.confirmOnce(ctx, email, cancelWait, true, readAt, passkeyLeft(membership), beforeRefresh); err != nil {
			return time.Time{}, err
		}
	}
	until, err := m.confirmOnce(ctx, email, cancelWait, false, readAt, m.timeLeft(membership), beforeRefresh)
	if err != nil {
		return time.Time{}, err
	}
	if !passkeyUntil.IsZero() && passkeyUntil.Before(until) {
		until = passkeyUntil
	}
	return until, nil
}

// confirmOnce answers when the confirmation that a read at readAt found left of ends, where left is
// positive, and otherwise runs beforeRefresh and confirms again in a refresh that the requests for
// the same address and method share.
func (m *Membership) confirmOnce(ctx context.Context, email string, cancelWait, passkey bool, readAt time.Time, left time.Duration, beforeRefresh func(context.Context) error) (time.Time, error) {
	if left > 0 {
		return readAt.Add(left), nil
	}
	if beforeRefresh != nil {
		if err := beforeRefresh(ctx); err != nil {
			return time.Time{}, err
		}
	}
	// A request that read no refresh token joins only a passkey recheck: a Google refresh of the same
	// address read a token that a retirement may since have cleared, so its answer is not this one's.
	flight := email
	if passkey {
		flight = email + "\x00passkey"
	}
	refresh := func() (any, error) {
		c := m.Clock
		if c == nil {
			c = clock.Real()
		}
		refreshCtx, cancel := c.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
		defer cancel()
		return m.refresh(refreshCtx, email, passkey)
	}
	var until any
	var err error
	if cancelWait {
		select {
		case result := <-m.refreshes.DoChan(flight, refresh):
			until, err = result.Val, result.Err
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
	} else {
		until, err, _ = m.refreshes.Do(flight, refresh)
	}
	if err != nil {
		return time.Time{}, err
	}
	return until.(time.Time), nil
}

// now reads the Clock where it tells the time, and the system clock otherwise.
func (m *Membership) now() time.Time {
	if c, ok := m.Clock.(interface{ Now() time.Time }); ok {
		return c.Now()
	}
	return time.Now()
}

// ConfirmCurrent answers from read alone, with no refresh. A lapsed passkey confirmation of an address
// that Google also confirms answers ErrSignInUnavailable, as a lapsed Google confirmation does: only a
// recheck (confirm) can renew it.
func (m *Membership) ConfirmCurrent(ctx context.Context, email string, read func(context.Context, string) (auth.PersonMembership, bool, error)) error {
	membership, found, err := read(ctx, email)
	if err != nil {
		return err
	}
	switch {
	case found && membership.RefreshToken != "" && m.holdsPasskey(membership) && passkeyLeft(membership) <= 0:
		return ErrSignInUnavailable
	case found && m.timeLeft(membership) > 0:
		return nil
	case !found || membership.RefreshToken == "":
		return ErrNoIdentity
	default:
		return ErrSignInUnavailable
	}
}

// refresh confirms email's membership again, and answers when that confirmation ends, dated from
// before its read. A refresh shared under the passkey key rechecks the passkey alone, even where its
// own read finds a Google token that a sign-in restored after the requests that share it read none:
// a Google answer is not theirs.
func (m *Membership) refresh(ctx context.Context, email string, passkey bool) (time.Time, error) {
	readAt := m.now()
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		return time.Time{}, ErrNoIdentity
	}
	if passkey || membership.RefreshToken == "" {
		return m.confirmPasskey(ctx, email, readAt, membership)
	}
	if left := m.timeLeft(membership); left > 0 {
		return readAt.Add(left), nil
	}
	if !m.Rule.CanRefresh(membership.Subject) {
		return time.Time{}, m.end(ctx, email, membership, "the address's sign-in recorded no Google account to confirm")
	}
	session, err := m.SignIn.Refresh(ctx, membership.RefreshToken)
	if errors.Is(err, oidc.ErrGrantRefused) {
		if err := m.end(ctx, email, membership, oidc.ErrGrantRefused.Error()); !errors.Is(err, ErrSignInReplaced) {
			return time.Time{}, err
		}
		return m.replacement(ctx, email, membership)
	}
	if err != nil {
		slog.Warn("dispatch: the sign-in issuer could not confirm a lapsed membership; the request is refused and the sign-in kept", "error", redact.Class(err))
		return time.Time{}, fmt.Errorf("%w: %w", ErrSignInUnavailable, err)
	}
	person, err := m.Rule.Person(session.Claims)
	if err != nil && membership.InvitedSignIn {
		return m.confirmInvited(ctx, email, readAt, person, membership, session, err)
	}
	if err != nil {
		return time.Time{}, m.end(ctx, email, membership, err.Error())
	}
	if person != email {
		return time.Time{}, m.end(ctx, email, membership, "the refreshed sign-in names "+person)
	}
	if err := m.Rule.ConfirmSubject(session.Claims, membership.Subject); err != nil {
		return time.Time{}, m.end(ctx, email, membership, err.Error())
	}
	confirmed, err := m.People.ConfirmJudged(ctx, email, membership, session.RefreshToken)
	if err != nil {
		return time.Time{}, err
	}
	if !confirmed {
		m.Cache.ForgetLogin(email)
		return m.replacement(ctx, email, membership)
	}
	return readAt.Add(MembershipMaxAge), nil
}

// confirmInvited confirms a Google sign-in an invitation admitted (auth.PersonMembership.InvitedSignIn)
// whose refreshed claims the rule refused as not in its domain. As Admit decides, the refusal ends
// the sign-in unless the rule is a Workspace domain rule that admits invitations
// (DomainRule.InvitedSignIn) and the people store reads invitations, and
// an address of the Workspace, an email Google no longer verifies, another address or another Google
// account ends it too. Otherwise the store confirms it while an invitation stands and ends it, with
// every browser session of the address, where none does (InvitedPeople.ConfirmInvitedJudged). A
// failed read of the invitation ends nothing and returns its error, so the request is refused as any
// other failure to read its caller is.
func (m *Membership) confirmInvited(ctx context.Context, email string, readAt time.Time, person string, membership auth.PersonMembership, session oidc.Session, refusal error) (time.Time, error) {
	domain, isDomain := m.Rule.(DomainRule)
	people, reads := m.People.(InvitedPeople)
	switch {
	case !isDomain || !domain.InvitedSignIn || !reads || !errors.Is(refusal, ErrNotInDomain) || WorkspaceAddress(domain, person):
		return time.Time{}, m.end(ctx, email, membership, refusal.Error())
	case person != email:
		return time.Time{}, m.end(ctx, email, membership, "the refreshed sign-in names "+person)
	case !session.Claims.EmailVerified:
		return time.Time{}, m.end(ctx, email, membership, fmt.Errorf("%s: %w", person, ErrEmailNotVerified).Error())
	}
	if err := m.Rule.ConfirmSubject(session.Claims, membership.Subject); err != nil {
		return time.Time{}, m.end(ctx, email, membership, err.Error())
	}
	confirmed, ended, err := people.ConfirmInvitedJudged(ctx, email, membership, session.RefreshToken)
	switch {
	case err != nil:
		return time.Time{}, err
	case ended:
		m.Cache.ForgetLogin(email)
		m.Rule.EndLog(email, ErrNotInvited.Error())
		return time.Time{}, ErrNoIdentity
	case !confirmed:
		m.Cache.ForgetLogin(email)
		return m.replacement(ctx, email, membership)
	}
	return readAt.Add(MembershipMaxAge), nil
}

// confirmPasskey answers when the passkey's own confirmation, which a read at readAt found, ends,
// and rechecks its invitation where that confirmation is MembershipMaxAge old.
func (m *Membership) confirmPasskey(ctx context.Context, email string, readAt time.Time, membership auth.PersonMembership) (time.Time, error) {
	if !membership.PasskeyConfirmed || m.Passkeys == nil {
		return time.Time{}, ErrNoIdentity
	}
	if left := passkeyLeft(membership); left > 0 {
		return readAt.Add(left), nil
	}
	if err := m.Passkeys.Confirm(ctx, email); err != nil {
		return time.Time{}, err
	}
	return readAt.Add(MembershipMaxAge), nil
}

func (m *Membership) replacement(ctx context.Context, email string, judged auth.PersonMembership) (time.Time, error) {
	readAt := m.now()
	current, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return time.Time{}, err
	}
	left := m.timeLeft(current)
	if !found || current.Subject != judged.Subject || left <= 0 {
		return time.Time{}, ErrSignInReplaced
	}
	return readAt.Add(left), nil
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

func (m *Membership) timeLeft(membership auth.PersonMembership) time.Duration {
	if membership.RefreshToken == "" && m.holdsPasskey(membership) {
		return passkeyLeft(membership)
	}
	if membership.Confirmed {
		return MembershipMaxAge - membership.ConfirmedAge
	}
	return 0
}

// holdsPasskey reports whether membership's address holds a passkey account this process can recheck.
func (m *Membership) holdsPasskey(membership auth.PersonMembership) bool {
	return membership.PasskeyConfirmed && m.Passkeys != nil
}

func passkeyLeft(membership auth.PersonMembership) time.Duration {
	return MembershipMaxAge - membership.PasskeyConfirmedAge
}
