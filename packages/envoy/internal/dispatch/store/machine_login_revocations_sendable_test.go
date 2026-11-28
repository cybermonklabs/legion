package store

import (
	"context"
	"testing"
	"time"
)

// TestAClaimedMachineLoginRevocationIsSendableWithinItsWindow: a claim answers when the removal that
// owes it was recorded, the time the pass judges each login by, and the claimed row may send broker
// calls only while its claim is younger than the window the pass gives and its generation is still
// the one owed. A row whose claim is older than the window, and a row a removal recorded again since
// the claim, may send none.
//
// Control: Sendable without its claim's age, and the row with the old claim reads sendable, named.
//
// On the database's clock (judgeAt nil, as every deployment runs), the claim just made is inside
// openClaimWindow however long a loaded machine takes after it, and once aged 26 s back it is past a
// pass's 25 s window, which more time only ages further. At the instants the row names (judgeAt),
// from that aged claim, it is sendable 1 s before the 25 s window has passed and not 1 s after; and
// 1 s before, only the claim's generation can refuse the last one.
func TestAClaimedMachineLoginRevocationIsSendableWithinItsWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	revocations := NewMachineLoginRevocations(database.Pool)
	record := func(email string) { recordedMachineLoginRevocation(t, database, email) }
	const email = "erin@other.example"
	before := databaseNow(t, database.Pool)
	record(email)
	// The claim's window does not decide it: the row was never tried (tried_at is null).
	claimed, err := revocations.Claim(ctx, time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("Claim = %+v, %v; want erin's one revocation", claimed, err)
	}
	var recordedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select recorded_at from machine_login_revocations where email = $1`, email).Scan(&recordedAt); err != nil {
		t.Fatal(err)
	}
	if !claimed[0].RecordedAt.Equal(recordedAt) || claimed[0].RecordedAt.Before(before) {
		t.Fatalf("the claim's RecordedAt = %s, want the row's recorded_at %s, after %s", claimed[0].RecordedAt, recordedAt, before)
	}
	if sendable, err := revocations.Sendable(ctx, claimed[0], openClaimWindow); err != nil || !sendable {
		t.Fatalf("Sendable just after the claim = %t, %v; want sendable", sendable, err)
	}

	if _, err := database.Pool.Exec(ctx, `update machine_login_revocations set tried_at = tried_at - interval '26 seconds' where email = $1`, email); err != nil {
		t.Fatal(err)
	}
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable with the claim 26 s old and a 25 s window = %t, %v; want not sendable", sendable, err)
	}

	aged := claimed[0].ClaimedAt.Add(-26 * time.Second)
	inside, past := aged.Add(24*time.Second), aged.Add(26*time.Second)
	revocations.judgeAt = &inside
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || !sendable {
		t.Fatalf("Sendable at the instant the claim is 24 s old, with a 25 s window = %t, %v; want sendable", sendable, err)
	}
	revocations.judgeAt = &past
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable at the instant the claim is 26 s old, with a 25 s window = %t, %v; want not sendable", sendable, err)
	}

	revocations.judgeAt = &inside
	record(email)
	if sendable, err := revocations.Sendable(ctx, claimed[0], 25*time.Second); err != nil || sendable {
		t.Errorf("Sendable under the claim's generation after a removal recorded it again = %t, %v; want not sendable", sendable, err)
	}
}
