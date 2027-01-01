package identity

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const (
	passRows           = 20
	passAskWindow      = 10 * time.Second
	passRefreshWindow  = 20 * time.Second
	passSignedOutLimit = 15 * time.Second
	passLimit          = passSignedOutLimit + passRefreshWindow + refreshTimeout
	signedOutCheckAge  = time.Hour
	claimReleaseBudget = time.Second
)

var ErrPassPhaseCutoff = errors.New("the membership pass's signed-out step reached its start cutoff")

type PassPeople interface {
	ClaimSignedOutHolder(ctx context.Context, age time.Duration) (claim auth.SignedOutClaim, ok bool, err error)
	ReleaseSignedOutHolder(ctx context.Context, claim auth.SignedOutClaim) error
	ForgetSignedOut(ctx context.Context, email string, signedOutAt, signedInAt time.Time) (bool, error)
	ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (claim auth.ConfirmationClaim, ok bool, err error)
	ReleaseOverdueConfirmation(ctx context.Context, claim auth.ConfirmationClaim) error
}

type MembershipPass struct {
	People     PassPeople
	Membership *Membership
	Outliving  auth.PassOutlivingAsk
	Clock      clock.Clock
}

type PassCounts struct {
	Confirmed          int
	Held, Kept, Forgot int
	CouldNotAsk        int
}

func (p MembershipPass) duration(d time.Duration) time.Duration {
	if p.Membership == nil {
		return d
	}
	return p.Membership.TimingScale.Duration(d)
}

func (p MembershipPass) Run(ctx context.Context) PassCounts {
	c := p.Clock
	if c == nil {
		c = clock.Real()
	}
	began := c.Now()
	ctx, cancel := c.WithDeadline(ctx, began.Add(p.duration(passLimit)))
	defer cancel()
	var counts PassCounts
	claimed := p.checkSignedOut(ctx, c, began, &counts)
	claimed += p.confirmDue(ctx, c, &counts)
	if claimed > 0 {
		slog.Info("dispatch: membership pass", "confirmed", counts.Confirmed, "held", counts.Held, "kept", counts.Kept, "forgot", counts.Forgot, "could_not_ask", counts.CouldNotAsk)
	}
	return counts
}

func (p MembershipPass) checkSignedOut(ctx context.Context, c clock.Clock, began time.Time, counts *PassCounts) (claimed int) {
	ctx, finish := c.WithDeadline(ctx, began.Add(p.duration(passSignedOutLimit)))
	defer finish()
	cutoff := began.Add(p.duration(passAskWindow))
	window, closeWindow := context.WithCancelCause(ctx)
	defer closeWindow(nil)
	beforeStart, stop := c.WithDeadlineCause(window, cutoff, ErrPassPhaseCutoff)
	defer stop()
	mayStart := func() bool {
		if beforeStart.Err() == nil && c.Now().Before(cutoff) {
			return true
		}
		closeWindow(ErrPassPhaseCutoff)
		return false
	}
	for claimed < passRows && mayStart() {
		claim, ok, err := p.People.ClaimSignedOutHolder(beforeStart, signedOutCheckAge)
		if err != nil {
			if claim.Email != "" {
				p.releaseSignedOutClaim(ctx, claim)
			}
			slog.Warn("dispatch: the membership pass could not take a signed-out person to check", "error", err)
			return claimed
		}
		if !ok {
			return claimed
		}
		claimed++
		if !mayStart() {
			p.releaseSignedOutClaim(ctx, claim)
			return claimed
		}
		if p.Outliving != nil {
			outlives, err := p.Outliving(ctx, beforeStart, claim.Email, mayStart)
			if errors.Is(err, auth.ErrOutlivingStartWindow) {
				p.releaseSignedOutClaim(ctx, claim)
				return claimed
			}
			if err != nil {
				slog.Warn("dispatch: the membership pass could not ask whether a signed-out person has access that outlives the browser, so their refresh token is kept", "email", claim.Email, "error", err)
				continue
			}
			if outlives {
				continue
			}
		}
		forgot, err := p.People.ForgetSignedOut(ctx, claim.Email, claim.SignedOutAt, claim.SignedInAt)
		if err != nil {
			slog.Warn("dispatch: the membership pass could not forget a signed-out person's refresh token", "email", claim.Email, "error", err)
			continue
		}
		if forgot {
			counts.Forgot++
		}
	}
	return claimed
}

func (p MembershipPass) releaseSignedOutClaim(ctx context.Context, claim auth.SignedOutClaim) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.duration(claimReleaseBudget))
	defer cancel()
	if err := p.People.ReleaseSignedOutHolder(releaseCtx, claim); err != nil {
		slog.Warn("dispatch: the membership pass could not release an unused signed-out claim", "email", claim.Email, "error", err)
	}
}

func (p MembershipPass) confirmDue(ctx context.Context, c clock.Clock, counts *PassCounts) (claimed int) {
	cutoff := c.Now().Add(p.duration(passRefreshWindow))
	beforeStart, stop := c.WithDeadline(ctx, cutoff)
	defer stop()
	mayStart := func() bool { return beforeStart.Err() == nil && c.Now().Before(cutoff) }
	for claimed < passRows && mayStart() {
		claim, ok, err := p.People.ClaimOverdueConfirmation(beforeStart, MembershipMaxAge)
		if err != nil {
			if claim.Email != "" {
				p.releaseConfirmationClaim(ctx, claim)
			}
			slog.Warn("dispatch: the membership pass could not take a person due for confirmation", "error", err)
			return claimed
		}
		if !ok {
			return claimed
		}
		claimed++
		if mayStart() {
			_, err = p.Membership.confirm(ctx, beforeStart, claim.Email, mayStart, true)
		} else {
			err = errConfirmationStartWindow
		}
		switch {
		case errors.Is(err, errConfirmationStartWindow):
			p.releaseConfirmationClaim(ctx, claim)
			return claimed
		case err == nil:
			counts.Confirmed++
		case errors.Is(err, ErrEndedHeld):
			counts.Held++
		case errors.Is(err, ErrEndedKept):
			counts.Kept++
		case errors.Is(err, ErrEndedForgot):
			counts.Forgot++
		default:
			counts.CouldNotAsk++
			if !errors.Is(err, ErrSignInUnavailable) && !errors.Is(err, ErrNoIdentity) {
				slog.Warn("dispatch: the membership pass could not confirm a person", "email", claim.Email, "error", err)
			}
		}
	}
	return claimed
}

func (p MembershipPass) releaseConfirmationClaim(ctx context.Context, claim auth.ConfirmationClaim) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.duration(claimReleaseBudget))
	defer cancel()
	if err := p.People.ReleaseOverdueConfirmation(releaseCtx, claim); err != nil {
		slog.Warn("dispatch: the membership pass could not release an unused confirmation claim", "email", claim.Email, "error", err)
	}
}
