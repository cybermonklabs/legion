package identity

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const (
	// passRows is how many rows each of a membership pass's two steps takes at most.
	passRows = 20
	// passAskWindow is how long after a membership pass begins its first step still takes a
	// signed-out row to ask about: none this long or more after.
	passAskWindow = 10 * time.Second
	// passRefreshWindow is how long after a membership pass's second step begins it still takes a
	// row to refresh: none this long or more after. A refresh taken just before runs to its own
	// refreshTimeout, so with the first step's window and an ask's 5 s a pass ends within 50 s.
	passRefreshWindow = 20 * time.Second
	// A broker ask started inside the 10-second window has up to five seconds
	// to finish. The refresh step then has 20 seconds to start work, and the
	// last refresh has its own 15-second bound.
	passSignedOutLimit = 15 * time.Second
	passLimit          = passSignedOutLimit + passRefreshWindow + refreshTimeout
	// signedOutCheckAge is how long after its last check a signed-out row that keeps its refresh
	// token is due to be asked about again.
	signedOutCheckAge  = time.Hour
	claimReleaseBudget = time.Second
)

// PassPeople is the people store a membership pass takes its rows through
// (peoplestore.PgPeopleStore). Each claim dates the row it takes in the same statement, so two passes
// never take one row. A check that does not start gives the row back.
type PassPeople interface {
	// ClaimSignedOutHolder takes the signed-out row with a stored refresh token whose last check
	// is missing or older than age, the missing first, then the oldest, and answers the sign-out
	// and the sign-in ForgetSignedOut compares; ok is false when no row is due.
	// On an uncertain commit, err is non-nil and claim still names the known stamp.
	ClaimSignedOutHolder(ctx context.Context, age time.Duration) (claim auth.SignedOutClaim, ok bool, err error)
	// ReleaseSignedOutHolder restores the prior check date if this claim is still current.
	ReleaseSignedOutHolder(ctx context.Context, claim auth.SignedOutClaim) error
	// ForgetSignedOut forgets email's refresh token while the row still holds the sign-out and the
	// sign-in its claim read.
	ForgetSignedOut(ctx context.Context, email string, signedOutAt, signedInAt time.Time) (bool, error)
	// ClaimOverdueConfirmation takes the row with a stored refresh token due longest, due meaning
	// the later of its confirmation and its last attempt is older than age. It dates an
	// attempt to reserve the row. ok is false when no row is due.
	// On an uncertain commit, err is non-nil and claim still names the known stamp.
	ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (claim auth.ConfirmationClaim, ok bool, err error)
	// ReleaseOverdueConfirmation restores the prior attempt if this claim is still current.
	ReleaseOverdueConfirmation(ctx context.Context, claim auth.ConfirmationClaim) error
}

// MembershipPass checks the people no request checks: a person whose credentials are idle, or who
// signed in before Dispatch recorded holds, still has a stored refresh token that only a refresh
// with Google tells about. It runs under the Google rule alone (Membership.Holds), once in each
// maintenance pass, under that pass's lease, so no two processes run it at once. Each run takes
// two steps (Run).
type MembershipPass struct {
	People PassPeople
	// Membership refreshes each due row (Membership.Confirm): the one the process's requests
	// share, so a person's refresh is one flight whoever needs it.
	Membership *Membership
	// Outliving asks whether a signed-out person still has access that outlives the browser.
	Outliving auth.PassOutlivingAsk
	// Clock reads the moments the two steps' windows are measured from. A nil Clock is
	// clock.Real().
	Clock clock.Clock
}

// PassCounts is what one membership pass did: the counts its line logs.
type PassCounts struct {
	// Confirmed is each refresh that confirmed its person, and each row another process confirmed
	// after the claim.
	Confirmed int
	// Held, Kept and Forgot are each refresh that ended the sign-in with a hold, keeping the
	// refresh token, or forgetting it (SignInRule.End); Forgot also counts the first step's
	// forgets.
	Held, Kept, Forgot int
	// CouldNotAsk is each other outcome of a refresh: Google not reached, a token that does not
	// open, invitations that cannot be read, and an end whose write lost its guard.
	CouldNotAsk int
}

// Run is one membership pass. Its first step takes, one at a time, signed-out rows that keep a
// refresh token and were last checked an hour ago or never, up to passRows, taking none
// passAskWindow or more after the pass began. It asks about each whether the person still has
// access that outlives the browser, and forgets the token only on a clean no: an error is "cannot
// be asked", which keeps it. Its second step then takes, one at a time, rows whose stored refresh
// token is due, longest due first, up to passRows, taking none passRefreshWindow or more after the
// step began, and refreshes each with Google (Membership.Confirm). A run that took a row logs
// `dispatch: membership pass` with its counts; the first step's checks that keep a token are not
// counted. Each write is guarded by what its claim or its refresh read, so a sign-in or a sign-out
// since is not undone.
func (p MembershipPass) Run(ctx context.Context) PassCounts {
	c := p.Clock
	if c == nil {
		c = clock.Real()
	}
	began := c.Now()
	ctx, cancel := c.WithDeadline(ctx, began.Add(passLimit))
	defer cancel()
	var counts PassCounts
	claimed := p.checkSignedOut(ctx, c, began, &counts)
	claimed += p.confirmDue(ctx, c, &counts)
	if claimed > 0 {
		slog.Info("dispatch: membership pass", "confirmed", counts.Confirmed, "held", counts.Held, "kept", counts.Kept, "forgot", counts.Forgot, "could_not_ask", counts.CouldNotAsk)
	}
	return counts
}

// checkSignedOut is Run's first step, answering how many rows it took.
func (p MembershipPass) checkSignedOut(ctx context.Context, c clock.Clock, began time.Time, counts *PassCounts) (claimed int) {
	ctx, finish := c.WithDeadline(ctx, began.Add(passSignedOutLimit))
	defer finish()
	cutoff := began.Add(passAskWindow)
	beforeStart, stop := c.WithDeadline(ctx, cutoff)
	defer stop()
	mayStart := func() bool { return beforeStart.Err() == nil && c.Now().Before(cutoff) }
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
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimReleaseBudget)
	defer cancel()
	if err := p.People.ReleaseSignedOutHolder(releaseCtx, claim); err != nil {
		slog.Warn("dispatch: the membership pass could not release an unused signed-out claim", "email", claim.Email, "error", err)
	}
}

// confirmDue is Run's second step, answering how many rows it took.
func (p MembershipPass) confirmDue(ctx context.Context, c clock.Clock, counts *PassCounts) (claimed int) {
	cutoff := c.Now().Add(passRefreshWindow)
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
			_, err = p.Membership.confirm(ctx, beforeStart, claim.Email, mayStart)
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
			// Google not reached, a token that does not open and an end each log a line of their
			// own, and a token gone since the claim needs none.
			if !errors.Is(err, ErrSignInUnavailable) && !errors.Is(err, ErrNoIdentity) {
				slog.Warn("dispatch: the membership pass could not confirm a person", "email", claim.Email, "error", err)
			}
		}
	}
	return claimed
}

func (p MembershipPass) releaseConfirmationClaim(ctx context.Context, claim auth.ConfirmationClaim) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimReleaseBudget)
	defer cancel()
	if err := p.People.ReleaseOverdueConfirmation(releaseCtx, claim); err != nil {
		slog.Warn("dispatch: the membership pass could not release an unused confirmation claim", "email", claim.Email, "error", err)
	}
}
