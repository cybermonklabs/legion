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
	return m.confirm(ctx, email, false, false)
}

// ConfirmPasskey answers for a session that a passkey signed in. It reads the passkey's own
// confirmation alone: a Google confirmation of the same address says nothing of the passkey's
// invitation.
func (m *Membership) ConfirmPasskey(ctx context.Context, email string) (time.Duration, error) {
	return m.confirm(ctx, email, false, true)
}

// ConfirmUntilCanceled stops waiting at the caller's deadline without canceling the shared refresh.
func (m *Membership) ConfirmUntilCanceled(ctx context.Context, email string) error {
	_, err := m.confirm(ctx, email, true, false)
	return err
}

func (m *Membership) confirm(ctx context.Context, email string, cancelWait, passkeySession bool) (time.Duration, error) {
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	// A passkey member holds no refresh token; the shared refresh confirms them by their passkey.
	passkey := passkeySession || membership.RefreshToken == ""
	if !found || (passkey && (!membership.PasskeyConfirmed || m.Passkeys == nil)) {
		return 0, ErrNoIdentity
	}
	if passkey {
		return m.confirmOnce(ctx, email, cancelWait, true, passkeyLeft(membership))
	}
	// A Google confirmation says nothing of the same address's passkey invitation. While the address
	// holds a passkey account, each of its sign-ins, with the command-bar grants and push subscriptions
	// the sign-ins made, stands only while the passkey's confirmation does, and a lapsed one is rechecked
	// here first: an invitation that went ends the account, and with its generation every sign-in of the
	// address, within the hour whether or not the sweep (Passkeys.SweepUninvited) kept up, and a recheck
	// that fails refuses.
	stands := MembershipMaxAge
	if m.holdsPasskey(membership) {
		if stands, err = m.confirmOnce(ctx, email, cancelWait, true, passkeyLeft(membership)); err != nil {
			return 0, err
		}
	}
	left, err := m.confirmOnce(ctx, email, cancelWait, false, m.timeLeft(membership))
	if err != nil {
		return 0, err
	}
	return min(stands, left), nil
}

// confirmOnce answers left where it is positive, and otherwise confirms again in a refresh that the
// requests for the same address and method share.
func (m *Membership) confirmOnce(ctx context.Context, email string, cancelWait, passkey bool, left time.Duration) (time.Duration, error) {
	if left > 0 {
		return left, nil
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
	var stands any
	var err error
	if cancelWait {
		select {
		case result := <-m.refreshes.DoChan(flight, refresh):
			stands, err = result.Val, result.Err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	} else {
		stands, err, _ = m.refreshes.Do(flight, refresh)
	}
	if err != nil {
		return 0, err
	}
	return stands.(time.Duration), nil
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

// refresh confirms email's membership again. A refresh shared under the passkey key rechecks the
// passkey alone, even where its own read finds a Google token that a sign-in restored after the
// requests that share it read none: a Google answer is not theirs.
func (m *Membership) refresh(ctx context.Context, email string, passkey bool) (time.Duration, error) {
	membership, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, ErrNoIdentity
	}
	if passkey || membership.RefreshToken == "" {
		return m.confirmPasskey(ctx, email, membership)
	}
	if left := m.timeLeft(membership); left > 0 {
		return left, nil
	}
	if !m.Rule.CanRefresh(membership.Subject) {
		return 0, m.end(ctx, email, membership, "the address's sign-in recorded no Google account to confirm")
	}
	session, err := m.SignIn.Refresh(ctx, membership.RefreshToken)
	if errors.Is(err, oidc.ErrGrantRefused) {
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
	if err != nil && membership.InvitedSignIn {
		return m.confirmInvited(ctx, email, person, membership, session, err)
	}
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

// confirmInvited confirms a Google sign-in an invitation admitted (auth.PersonMembership.InvitedSignIn)
// whose refreshed claims the rule refused as not in its domain. As Admit decides, the refusal ends
// the sign-in unless the rule is a Workspace domain rule that admits invitations
// (DomainRule.InvitedSignIn) and the people store reads invitations, and
// an address of the Workspace, an email Google no longer verifies, another address or another Google
// account ends it too. Otherwise the store confirms it while an invitation stands and ends it, with
// every browser session of the address, where none does (InvitedPeople.ConfirmInvitedJudged). A
// failed read of the invitation ends nothing and returns its error, so the request is refused as any
// other failure to read its caller is.
func (m *Membership) confirmInvited(ctx context.Context, email, person string, membership auth.PersonMembership, session oidc.Session, refusal error) (time.Duration, error) {
	domain, isDomain := m.Rule.(DomainRule)
	people, reads := m.People.(InvitedPeople)
	switch {
	case !isDomain || !domain.InvitedSignIn || !reads || !errors.Is(refusal, ErrNotInDomain) || WorkspaceAddress(domain, person):
		return 0, m.end(ctx, email, membership, refusal.Error())
	case person != email:
		return 0, m.end(ctx, email, membership, "the refreshed sign-in names "+person)
	case !session.Claims.EmailVerified:
		return 0, m.end(ctx, email, membership, fmt.Errorf("%s: %w", person, ErrEmailNotVerified).Error())
	}
	if err := m.Rule.ConfirmSubject(session.Claims, membership.Subject); err != nil {
		return 0, m.end(ctx, email, membership, err.Error())
	}
	confirmed, ended, err := people.ConfirmInvitedJudged(ctx, email, membership, session.RefreshToken)
	switch {
	case err != nil:
		return 0, err
	case ended:
		m.Cache.ForgetLogin(email)
		m.Rule.EndLog(email, ErrNotInvited.Error())
		return 0, ErrNoIdentity
	case !confirmed:
		m.Cache.ForgetLogin(email)
		return m.replacement(ctx, email, membership)
	}
	return MembershipMaxAge, nil
}

// confirmPasskey answers from the passkey's own confirmation, and rechecks its invitation where that
// confirmation is MembershipMaxAge old.
func (m *Membership) confirmPasskey(ctx context.Context, email string, membership auth.PersonMembership) (time.Duration, error) {
	if !membership.PasskeyConfirmed || m.Passkeys == nil {
		return 0, ErrNoIdentity
	}
	if left := passkeyLeft(membership); left > 0 {
		return left, nil
	}
	if err := m.Passkeys.Confirm(ctx, email); err != nil {
		return 0, err
	}
	return MembershipMaxAge, nil
}

func (m *Membership) replacement(ctx context.Context, email string, judged auth.PersonMembership) (time.Duration, error) {
	current, found, err := m.People.Membership(ctx, email)
	if err != nil {
		return 0, err
	}
	left := m.timeLeft(current)
	if !found || current.Subject != judged.Subject || left <= 0 {
		return 0, ErrSignInReplaced
	}
	return left, nil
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
