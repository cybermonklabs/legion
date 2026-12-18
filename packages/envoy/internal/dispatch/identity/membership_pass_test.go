package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	ask := func(ctx context.Context, email string) (bool, error) {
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
