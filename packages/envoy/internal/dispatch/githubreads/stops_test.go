package githubreads

import (
	"context"
	"slices"
	"testing"
	"time"
)

// A refusal stops one installation only where it is GitHub's limit, a recorded hold or the meter's
// allowance under that installation's key. Each refusal under the App's key, the pass's budget and
// every failure of the meter stop the pass.
func TestARefusalStopsOneInstallationOnlyForItsOwnLimits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		refusal Refusal
		want    bool
	}{
		{Refusal{Key: 7, Reason: ReasonRateLimited}, true},
		{Refusal{Key: 7, Reason: ReasonHeld}, true},
		{Refusal{Key: 7, Reason: ReasonAllowance}, true},
		{Refusal{Key: AppKey, Reason: ReasonRateLimited}, false},
		{Refusal{Key: AppKey, Reason: ReasonHeld}, false},
		{Refusal{Key: AppKey, Reason: ReasonAllowance}, false},
		{Refusal{Key: PassKey, Reason: ReasonPassBudget}, false},
		{Refusal{Key: 7, Reason: ReasonClock}, false},
		{Refusal{Key: 7, Reason: ReasonClosed}, false},
		{Refusal{Key: 7, Reason: ReasonCountUnavailable}, false},
		{Refusal{Key: 7, Reason: ReasonLockTimeout}, false},
		{Refusal{Key: 7, Reason: ReasonAmbiguousCommit}, false},
		{Refusal{Key: 7, Reason: ReasonHeldReadFailed}, false},
		{Refusal{Key: PassKey, Reason: ReasonUnknownCredential}, false},
		{Refusal{Key: PassKey, Reason: ReasonOffOrigin}, false},
	} {
		if got := row.refusal.Installation(); got != row.want {
			t.Errorf("%+v: Installation() = %t, want %t", row.refusal, got, row.want)
		}
	}
}

// The register keeps each refusal with the owner of the receipt whose read met it, in order, and
// a mark reads only the refusals after it. The first refusal that is not an installation's is the
// pass's stop. The owners of each key are those whose receipts used it, admitted or refused.
func TestTheRegisterKeepsEachRefusalWithItsOwner(t *testing.T) {
	t.Parallel()
	ctx, stops := WithStops(t.Context())
	if stops == nil || StopsOf(ctx) != stops {
		t.Fatal("WithStops gave no register its context carries")
	}
	NoteAdmitted(WithOwner(ctx, "acme"), 7)
	NoteAdmitted(WithOwner(ctx, "acme"), 7)
	NoteAdmitted(WithOwner(ctx, "acme"), AppKey)
	mark := stops.Len()
	NoteRefused(WithOwner(ctx, "zeta"), Refusal{Key: 7, Reason: ReasonRateLimited, Wait: time.Minute, Sent: true})
	NoteRefused(WithOwner(ctx, "acme"), Refusal{Key: AppKey, Reason: ReasonAllowance})
	NoteHoldRecordFailed(ctx, 7)
	since := stops.Since(mark)
	want := []Refusal{
		{Key: 7, Reason: ReasonRateLimited, Wait: time.Minute, Sent: true, Owner: "zeta"},
		{Key: AppKey, Reason: ReasonAllowance, Owner: "acme"},
	}
	if !slices.Equal(since, want) {
		t.Fatalf("refusals since the mark = %+v, want %+v", since, want)
	}
	if stop, ok := stops.PassStop(); !ok || stop != want[1] {
		t.Errorf("pass stop = %+v, %t; want the App key's allowance refusal", stop, ok)
	}
	if got := stops.OwnersOf(7); !slices.Equal(got, []string{"acme", "zeta"}) {
		t.Errorf("owners of installation 7 = %v, want [acme zeta]", got)
	}
	if got := stops.OwnersPerInstallationMax(); got != 2 {
		t.Errorf("owners per installation at most %d, want 2", got)
	}
	if got := stops.Calls(); got[7] != 2 || got[AppKey] != 1 {
		t.Errorf("admitted calls = %v, want 2 under 7 and 1 under the App", got)
	}
	if got := stops.HoldRecordFailed(); got[7] != 1 {
		t.Errorf("holds not recorded = %v, want 1 under 7", got)
	}
	// Control: a context without a register records nothing and reads empty.
	NoteRefused(context.Background(), Refusal{Key: 7, Reason: ReasonHeld})
	if StopsOf(context.Background()).Len() != 0 {
		t.Error("a context with no register read a refusal")
	}
}

// A refused Spend is the pass budget's refusal in the register.
func TestASpentBudgetIsAPassStop(t *testing.T) {
	t.Parallel()
	ctx, stops := WithStops(WithBudget(t.Context(), 1))
	if err := Spend(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := stops.PassStop(); ok {
		t.Fatal("a spend within the budget recorded a stop")
	}
	if err := Spend(ctx); err != ErrBudgetSpent {
		t.Fatalf("the second spend of a budget of 1 = %v, want ErrBudgetSpent", err)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Key != PassKey || stop.Reason != ReasonPassBudget || stop.Sent {
		t.Fatalf("pass stop after the refused spend = %+v, %t; want the pass key's pass_budget, not sent", stop, ok)
	}
}
