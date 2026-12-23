package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// With the broker answering nothing until its 5 s CallTimeout, the membership pass's first step
// asks at +0 s and +5 s and starts no ask 10 s or more after the pass began, so its second step
// begins within 15 s of the pass, whatever the number of signed-out rows that keep a token.
func TestMembershipPassStartsNoSignedOutAskTenSecondsAfterItBegan(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ctx := context.Background()
	for i := range 5 {
		email := fmt.Sprintf("out%02d@example.com", i+1)
		r.signIn(googleClaims(email, "g-"+email))
		if kept, err := r.people.KeepAfterSignOut(ctx, email, r.row(email).SignedInAt); err != nil || !kept {
			t.Fatalf("keep %s's token at the sign-out: %t, %v", email, kept, err)
		}
	}
	start := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	var asked []time.Duration
	ask := func(ctx, _ context.Context, email string, _ func() bool) (bool, error) {
		asked = append(asked, fake.Now().Sub(start))
		fake.Advance(5 * time.Second)
		return false, errors.New("the broker answered nothing within CallTimeout")
	}
	MembershipPass{People: r.people, Membership: r.membership, Outliving: ask, Clock: fake}.Run(ctx)
	if want := []time.Duration{0, 5 * time.Second}; !slices.Equal(asked, want) {
		t.Errorf("the first step asked at %v after the pass began, want %v: none 10 s or more after", asked, want)
	}
}

// A due row whose sign-in recorded no Google account is forgotten by the pass's refresh step
// without asking Google, and the pass counts it forgotten.
func TestMembershipPassCountsARefreshThatForgets(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signInWithNoAccount()
	r.confirmedAgo(ada, 2*time.Hour)
	counts := MembershipPass{People: r.people, Membership: r.membership}.Run(context.Background())
	if counts != (PassCounts{Forgot: 1}) {
		t.Errorf("the pass over one due row with no Google account counted %+v, want {Forgot:1}", counts)
	}
	if row := r.row(ada); row.RefreshToken != nil || row.held() {
		t.Errorf("ada's row after the pass: %+v, want the token forgotten and no hold", row)
	}
	if calls := r.refresher.calls.Load(); calls != 0 {
		t.Errorf("the pass asked Google %d times, want none", calls)
	}
}

type delayedPassClaims struct {
	signedOut func(context.Context) bool
	due       func(context.Context) bool
}

func (p delayedPassClaims) ClaimSignedOutHolder(ctx context.Context, _ time.Duration) (auth.SignedOutClaim, bool, error) {
	return auth.SignedOutClaim{Email: "ada@example.com"}, p.signedOut != nil && p.signedOut(ctx), nil
}

func (delayedPassClaims) ReleaseSignedOutHolder(context.Context, auth.SignedOutClaim) error {
	return nil
}

func (delayedPassClaims) ForgetSignedOut(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, errors.New("the late claim must not forget a token")
}

func (p delayedPassClaims) ClaimOverdueConfirmation(ctx context.Context, _ time.Duration) (auth.ConfirmationClaim, bool, error) {
	return auth.ConfirmationClaim{Email: "ada@example.com"}, p.due != nil && p.due(ctx), nil
}

func (delayedPassClaims) ReleaseOverdueConfirmation(context.Context, auth.ConfirmationClaim) error {
	return nil
}

type delayedConfirmationRead struct {
	auth.PeopleStore
	read func(context.Context) (auth.PersonMembership, bool, error)
}

func (p delayedConfirmationRead) Membership(ctx context.Context, _ string) (auth.PersonMembership, bool, error) {
	return p.read(ctx)
}

func TestMembershipPassDoesNotStartWorkAfterASlowClaim(t *testing.T) {
	for _, phase := range []struct {
		name string
		wait time.Duration
	}{
		{"signed-out", passAskWindow},
		{"confirmation", passRefreshWindow},
	} {
		t.Run(phase.name, func(t *testing.T) {
			c := clocktest.New(time.Now())
			start := c.Now()
			claim := func(ctx context.Context) bool {
				c.Advance(phase.wait)
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Error("the claim's context still stood at its phase cutoff")
				}
				return true // A claim can succeed just as its window ends.
			}
			pass := MembershipPass{Clock: c}
			pass.People = delayedPassClaims{}
			if phase.wait == passAskWindow {
				pass.People = delayedPassClaims{signedOut: claim}
				pass.Outliving = func(context.Context, context.Context, string, func() bool) (bool, error) {
					t.Errorf("the signed-out ask started %s after the phase began", c.Now().Sub(start))
					return true, nil
				}
			} else {
				pass.People = delayedPassClaims{due: claim}
				pass.Membership = &Membership{People: delayedConfirmationRead{read: func(context.Context) (auth.PersonMembership, bool, error) {
					t.Errorf("the confirmation started %s after the phase began", c.Now().Sub(start))
					return auth.PersonMembership{}, false, errors.New("late confirmation")
				}}}
			}
			pass.Run(t.Context())
		})
	}
}

func TestMembershipPassBoundsTheFirstConfirmationRead(t *testing.T) {
	c := clocktest.New(time.Now())
	start := c.Now()
	reads := 0
	people := delayedConfirmationRead{read: func(ctx context.Context) (auth.PersonMembership, bool, error) {
		reads++
		if reads > 1 {
			t.Errorf("the refresh started at %s, after its initial membership read crossed the cutoff", c.Now().Sub(start))
			return auth.PersonMembership{}, false, errors.New("late refresh")
		}
		c.Advance(passRefreshWindow)
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Error("the first confirmation read had no cutoff at 20s")
			c.Advance(31 * time.Second)
		}
		return auth.PersonMembership{ConfirmedAge: 2 * time.Hour, RefreshToken: "due"}, true, nil
	}}
	pass := MembershipPass{Clock: c, People: delayedPassClaims{due: func(context.Context) bool { return true }},
		Membership: &Membership{People: people, Clock: c}}
	pass.Run(t.Context())
	if reads != 1 {
		t.Errorf("the pass made %d membership reads, want exactly one initial read", reads)
	}
	if took := c.Now().Sub(start); took > 50*time.Second {
		t.Errorf("the pass took %s, want at most 50s", took)
	}
}
