package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roleClaimInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"

func TestAClaimThisBuildWritesNamesItsHoldersProcessAndWhenItLastAnswered(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	reg.now = func() time.Time { return claimed }
	const (
		role   = "legion-controller"
		holder = "ses_claiming_process"
	)
	claim := RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role}
	if _, _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}

	stored, err := reg.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim back: %v", role, err)
	}
	if stored.HolderSessionID != holder || stored.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the stored claim is held by %q of instance %q, want %q of %q: a claim names the process that holds it, not the session id alone",
			stored.HolderSessionID, stored.ClientInstanceID, holder, roleClaimInstance)
	}
	if want := claimed.UnixMilli(); stored.ClaimedAt != want || stored.RenewedAt != want {
		t.Fatalf("the stored claim was claimed at %d and renewed at %d, want both %d: one reading of the clock stamps both", stored.ClaimedAt, stored.RenewedAt, want)
	}
	if got := stored.LastAnsweredAt(); got != stored.RenewedAt {
		t.Fatalf("the stored claim last answered at %d, want its renewal %d", got, stored.RenewedAt)
	}
}

func TestAClaimIsStampedAtTheRegistrationTimeItsRequestWrote(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	const (
		role       = "legion-controller"
		holder     = "ses_refreshed_claimant"
		liveWindow = 10 * time.Second
		stall      = 1500 * time.Millisecond
	)
	registered := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	reg.now = func() time.Time { return registered.Add(stall) }
	claim := RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role, RegisteredAt: registered.UnixMilli()}
	if _, _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}

	stored := storedRoleClaim(t, reg, role)
	if want := registered.UnixMilli(); stored.ClaimedAt != want || stored.RenewedAt != want {
		t.Fatalf("the stored claim was claimed at %d and renewed at %d, want both the registration time %d its request wrote, not the registry's clock %d",
			stored.ClaimedAt, stored.RenewedAt, want, reg.now().UnixMilli())
	}
	lapsed := registered.Add(liveWindow + time.Millisecond)
	reg.now = func() time.Time { return lapsed }
	if reg.ClaimRenewedWithin(stored, liveWindow) {
		t.Fatalf("the claim reads renewed within %s at %s, when a lookup reads its holder lapsed: its registration is %s old",
			liveWindow, lapsed.Format(time.RFC3339Nano), liveWindow+time.Millisecond)
	}
}

func TestARecordWithNoProcessOrRenewalDecodesWithBothZeroAndIsReadAtItsClaimTime(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC).UnixMilli()
	for name, older := range map[string]struct {
		record   string
		answered int64
	}{
		"a structured claim an earlier build wrote": {
			record:   fmt.Sprintf(`{"holder_session_id":"ses_older","claimed_at":%d,"previous_session_id":"ses_oldest"}`, claimed),
			answered: claimed,
		},
		"the bare session id an earlier build stored": {record: "ses_older"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claim, err := DecodeRoleClaim([]byte(older.record))
			if err != nil {
				t.Fatalf("decode %q: %v; want it read, since a missing field is not a record this build cannot read", older.record, err)
			}
			if claim.HolderSessionID != "ses_older" {
				t.Fatalf("the decoded claim is held by %q, want ses_older", claim.HolderSessionID)
			}
			if claim.ClientInstanceID != "" || claim.RenewedAt != 0 {
				t.Fatalf("the decoded claim names instance %q and renewal %d, want both zero: the record carries neither", claim.ClientInstanceID, claim.RenewedAt)
			}
			if got := claim.LastAnsweredAt(); got != older.answered {
				t.Fatalf("the decoded claim last answered at %d, want %d: a claim with no renewal answered when it was claimed", got, older.answered)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestNoReaderOfTheRoleBucketReportsARecordWithNoProcessOrRenewalUnreadable(t *testing.T) {
	t.Parallel()
	logs, logger := ownLogs()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC).UnixMilli()
	records := map[string]string{
		"structured": fmt.Sprintf(`{"holder_session_id":"ses_structured","claimed_at":%d,"previous_session_id":""}`, claimed),
		"legacy":     "ses_legacy",
	}
	for role, record := range records {
		if _, err := rawRoles.Put(role, []byte(record)); err != nil {
			t.Fatalf("store %s's record %q: %v", role, record, err)
		}
	}

	reg := openRegistry(t, conn, WithLogger(logger))
	ctx := testwait.Context(t)
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	for role, holder := range map[string]string{"structured": "ses_structured", "legacy": "ses_legacy"} {
		claim, err := reg.RoleClaim(ctx, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v; want the holder it names", role, err)
		}
		if claim.HolderSessionID != holder {
			t.Fatalf("%s's claim is held by %q, want %q", role, claim.HolderSessionID, holder)
		}
		if got := heldRoles(t, reg, holder); !slices.Equal(got, []string{role}) {
			t.Fatalf("the claim view gives %s the roles %v, want [%s]", holder, got, role)
		}
	}
	if out := logs.String(); strings.Contains(out, "level=WARN") {
		t.Fatalf("a record carrying no client instance and no renewal was reported unreadable:\n%s", out)
	}
}

func renewedRoleClaim(t *testing.T, role, holder string) (*Registry, func(time.Duration)) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ := coldRegistry(t, conn)
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	var elapsed atomic.Int64
	reg.now = func() time.Time { return claimed.Add(time.Duration(elapsed.Load())) }
	claim := RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role}
	if _, _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	return reg, func(since time.Duration) { elapsed.Store(int64(since)) }
}

// If this test fails because it is brittle, delete it.
func TestAClaimWhoseRenewalIsOlderThanTheLiveWindowIsFreed(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		liveWindow = time.Minute
	)
	t.Run("the release frees it", func(t *testing.T) {
		t.Parallel()
		const holder = "ses_lapsed_holder"
		reg, advance := renewedRoleClaim(t, role, holder)
		advance(liveWindow)
		claim, err := reg.RoleClaim(context.Background(), role)
		if err != nil {
			t.Fatalf("read %s's claim to release: %v", role, err)
		}
		release, err := reg.releaseReadExpiredRoleClaim(context.Background(), role, claim, 0)
		if err != nil || release != ExpiredRoleClaimReleased {
			t.Fatalf("release a claim renewed one live window ago = %v, %v; want it released", release, err)
		}
		assertRoleHolder(t, reg, role, "")
	})
	t.Run("the sweep frees it", func(t *testing.T) {
		t.Parallel()
		const holder = "ses_lapsed_sweep"
		reg, advance := renewedRoleClaim(t, role, holder)
		advance(liveWindow + time.Second)
		sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
		if err != nil || sweep.Reaped != 1 {
			t.Fatalf("the sweep freed %+v, %v; want the one claim whose holder stopped answering", sweep, err)
		}
		assertRoleHolder(t, reg, role, "")
	})
}

func TestClaimRenewedWithinWeighsEveryClaimAgainstTheWindowItIsGiven(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	const liveWindow = time.Minute
	at := func(age time.Duration) int64 { return now.Add(-age).UnixMilli() }
	reg := &Registry{now: func() time.Time { return now }}
	for name, tc := range map[string]struct {
		claim      RoleClaim
		liveWindow time.Duration
		want       bool
	}{
		"a claim renewed inside the window":               {claim: RoleClaim{ClaimedAt: at(time.Hour), RenewedAt: at(time.Second)}, liveWindow: liveWindow, want: true},
		"a claim renewed one window ago":                  {claim: RoleClaim{ClaimedAt: at(time.Hour), RenewedAt: at(liveWindow)}, liveWindow: liveWindow},
		"a claim with no renewal, claimed inside it":      {claim: RoleClaim{ClaimedAt: at(time.Second)}, liveWindow: liveWindow, want: true},
		"a claim with no renewal, claimed one window ago": {claim: RoleClaim{ClaimedAt: at(liveWindow)}, liveWindow: liveWindow},
		"a record carrying no time at all":                {claim: RoleClaim{}, liveWindow: liveWindow},
		"a caller that configured no window":              {claim: RoleClaim{ClaimedAt: at(time.Second), RenewedAt: at(time.Second)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := reg.ClaimRenewedWithin(tc.claim, tc.liveWindow); got != tc.want {
				t.Fatalf("a claim claimed at %d and renewed at %d reads renewed=%t within %s, want %t",
					tc.claim.ClaimedAt, tc.claim.RenewedAt, got, tc.liveWindow, tc.want)
			}
		})
	}
}

const roleClaimSecondInstance = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"

const roleClaimPredecessor = "ses_renewal_predecessor"

func renewableRoleClaim(t *testing.T, role, holder, instance string) (*Registry, func(time.Duration)) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	claimed := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	var elapsed atomic.Int64
	reg := openRegistry(t, conn, WithClock(func() time.Time { return claimed.Add(time.Duration(elapsed.Load())) }))
	ctx := testwait.Context(t)
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	claim := RoleClaimRequest{
		SessionID:         holder,
		MachineID:         "example-host",
		ClientInstanceID:  instance,
		Role:              role,
		PreviousSessionID: roleClaimPredecessor,
		Soft:              true,
	}
	if _, _, err := reg.SetRoleWithPrevious(ctx, claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	return reg, func(since time.Duration) { elapsed.Store(int64(since)) }
}

func storedRoleClaim(t *testing.T, reg *Registry, role string) RoleClaim {
	t.Helper()
	claim, err := reg.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim
}

func registeredRow(t *testing.T, reg *Registry, sessionID string) Interest {
	t.Helper()
	row, _, err := reg.RefreshAt(context.Background(), sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return Interest{SessionID: sessionID}
	}
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	return row
}

func renewRoleClaims(t *testing.T, reg *Registry, sessionID, instance string) (RoleRenewal, error) {
	t.Helper()
	return reg.RenewRoleClaims(context.Background(), sessionID, instance, registeredRow(t, reg, sessionID), 0, nil, HolderStatement{})
}

func TestARenewalFromTheProcessTheClaimNamesMovesTheRenewalAndNothingElse(t *testing.T) {
	t.Parallel()
	const (
		role     = "legion-controller"
		holder   = "ses_renewing_holder"
		beat     = 2 * time.Minute
		instance = roleClaimInstance
	)
	reg, advance := renewableRoleClaim(t, role, holder, instance)
	claimed := storedRoleClaim(t, reg, role)
	advance(beat)

	if _, err := renewRoleClaims(t, reg, holder, instance); err != nil {
		t.Fatalf("renew %s's role claims: %v", holder, err)
	}

	renewed := storedRoleClaim(t, reg, role)
	if want := claimed.ClaimedAt + beat.Milliseconds(); renewed.RenewedAt != want {
		t.Fatalf("the renewed claim was renewed at %d, want %d: the registration's own moment", renewed.RenewedAt, want)
	}
	if renewed.HolderSessionID != holder || renewed.ClaimedAt != claimed.ClaimedAt || renewed.PreviousSessionID != roleClaimPredecessor {
		t.Fatalf("the renewed claim is %+v, want %s's claim of %d continuing %s: a renewal writes the renewal alone",
			renewed, holder, claimed.ClaimedAt, roleClaimPredecessor)
	}
	if renewed.ClientInstanceID != instance {
		t.Fatalf("the renewed claim names the process %q, want %q", renewed.ClientInstanceID, instance)
	}
	if renewed.Revision == claimed.Revision {
		t.Fatalf("the claim still stands at revision %d: the renewal never reached the bucket", renewed.Revision)
	}
	if !slices.Equal(heldRoles(t, reg, holder), []string{role}) {
		t.Fatalf("the claim view no longer gives %s the role %s after its renewal", holder, role)
	}
}

func TestARenewalIsStampedAtTheRegistrationTimeItsEntryWrote(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_registration_stamped"
		beat       = 2 * time.Minute
		stall      = 1500 * time.Millisecond
		skew       = time.Second
		liveWindow = 10 * time.Second
	)
	reg, advance := renewableRoleClaim(t, role, holder, roleClaimInstance)
	claimed := storedRoleClaim(t, reg, role)
	row := registeredRow(t, reg, holder)
	renew := func(registered int64) RoleClaim {
		t.Helper()
		renewal, err := reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, registered, nil, HolderStatement{})
		if err != nil || !slices.Equal(renewal.Renewed, []string{role}) {
			t.Fatalf("the renewal of registration time %d renewed %v with %v, want [%s] and no error", registered, renewal.Renewed, err, role)
		}
		return storedRoleClaim(t, reg, role)
	}

	registered := claimed.ClaimedAt + beat.Milliseconds()
	advance(beat + stall)
	if renewed := renew(registered); renewed.RenewedAt != registered || renewed.ClaimedAt != claimed.ClaimedAt || renewed.PreviousSessionID != roleClaimPredecessor {
		t.Fatalf("the claim is %+v, want it renewed at the registration time %d, not the registry's clock %d, and still claimed at %d continuing %s",
			renewed, registered, reg.now().UnixMilli(), claimed.ClaimedAt, roleClaimPredecessor)
	}
	behind := registered - skew.Milliseconds()
	renewed := renew(behind)
	if renewed.RenewedAt != behind {
		t.Fatalf("a later registration stamped %d on a clock %s behind left the claim renewed at %d, want %d: the registration time the lookup now judges the holder by",
			behind, skew, renewed.RenewedAt, behind)
	}
	advance(time.UnixMilli(behind).Add(liveWindow + time.Millisecond).Sub(time.UnixMilli(claimed.ClaimedAt)))
	if reg.ClaimRenewedWithin(renewed, liveWindow) {
		t.Fatalf("the claim reads renewed within %s at %d, when a lookup reads its holder, registered at %d, lapsed", liveWindow, reg.now().UnixMilli(), behind)
	}
}

func TestTheFirstRenewalOfAClaimThatNamesNoProcessAdoptsItForThatProcess(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_adopting_holder"
		beat   = 2 * time.Minute
	)
	reg, advance := renewableRoleClaim(t, role, holder, "")
	claimed := storedRoleClaim(t, reg, role)
	if claimed.ClientInstanceID != "" {
		t.Fatalf("the seeded claim names the process %q, want none: this case is the claim an earlier build wrote", claimed.ClientInstanceID)
	}
	advance(beat)

	if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
		t.Fatalf("renew %s's role claims: %v", holder, err)
	}

	adopted := storedRoleClaim(t, reg, role)
	if adopted.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the adopted claim names the process %q, want %q: the first registration of its holder adopts it", adopted.ClientInstanceID, roleClaimInstance)
	}
	if want := claimed.ClaimedAt + beat.Milliseconds(); adopted.RenewedAt != want {
		t.Fatalf("the adopted claim was renewed at %d, want %d", adopted.RenewedAt, want)
	}
	if adopted.HolderSessionID != holder || adopted.ClaimedAt != claimed.ClaimedAt || adopted.PreviousSessionID != roleClaimPredecessor {
		t.Fatalf("the adopted claim is %+v, want %s's claim of %d continuing %s: adoption writes the process alone",
			adopted, holder, claimed.ClaimedAt, roleClaimPredecessor)
	}
}

func TestARenewalMovesNoClaimTheRegisteringProcessDoesNotHold(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_held_claim"
		beat   = 2 * time.Minute
	)
	for name, tc := range map[string]struct {
		claimInstance string
		session       string
		instance      string
	}{
		"a second process that resumed the holder's session id": {claimInstance: roleClaimInstance, session: holder, instance: roleClaimSecondInstance},
		"a registration that states no process":                 {claimInstance: roleClaimInstance, session: holder},
		"a registration of a session the claim does not name":   {claimInstance: roleClaimInstance, session: "ses_another_holder", instance: roleClaimInstance},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reg, advance := renewableRoleClaim(t, role, holder, tc.claimInstance)
			claimed := storedRoleClaim(t, reg, role)
			advance(beat)

			row := Interest{SessionID: tc.session, Topics: []string{contracts.RoleTopicPrefix + role}}
			renewal, err := reg.RenewRoleClaims(context.Background(), tc.session, tc.instance, row, 0, nil, HolderStatement{})
			if err != nil {
				t.Fatalf("a renewal by %s of process %q: %v; want it to pass the claim over, not fail", tc.session, tc.instance, err)
			}

			if !slices.Equal(renewal.Set, []string{role}) || len(renewal.Renewed) != 0 {
				t.Fatalf("the renewal weighed %v and renewed %v, want %s weighed and nothing renewed", renewal.Set, renewal.Renewed, role)
			}
			if stored := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stored, claimed) {
				t.Fatalf("the claim is now %+v, want it exactly as it stood, %+v", stored, claimed)
			}
			assertNoRenewalFailure(t, reg, role, tc.session)
		})
	}
}

func TestARenewalThatLosesItsCompareAndSwapWritesNothingAndIsNotRetried(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_raced_holder"
		winner = "ses_winning_claimant"
		beat   = 2 * time.Minute
	)
	reg, advance := renewableRoleClaim(t, role, holder, roleClaimInstance)
	advance(beat)
	racing := &racingUpdateKeyValue{KeyValue: reg.roleKV.Legacy()}
	racing.beforeFirstUpdate = func() {
		winning := RoleClaimRequest{SessionID: winner, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role}
		if _, _, err := reg.SetRoleWithPrevious(context.Background(), winning); err != nil {
			t.Errorf("the claim that wins the race: %v", err)
		}
	}
	reg.roleKV = withTwin(racing, reg.roleKV)

	if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
		t.Fatalf("a renewal that lost its compare-and-swap: %v; want it dropped, not reported", err)
	}
	assertNoRenewalFailure(t, reg, role, holder)

	if racing.updates != 1 {
		t.Fatalf("the renewal made %d conditional updates, want exactly one: a lost renewal is never retried", racing.updates)
	}
	stored := storedRoleClaim(t, reg, role)
	if stored.HolderSessionID != winner || stored.ClientInstanceID != roleClaimSecondInstance {
		t.Fatalf("the claim is held by %q of process %q, want the winner %q of %q: the renewal wrote into the claim that landed",
			stored.HolderSessionID, stored.ClientInstanceID, winner, roleClaimSecondInstance)
	}
	if stored.RenewedAt != stored.ClaimedAt {
		t.Fatalf("the winning claim was claimed at %d and renewed at %d, want its own single stamp: the renewal moved a claim it does not hold",
			stored.ClaimedAt, stored.RenewedAt)
	}
}

// A renewal refused as superseded answers, beside its role, the holder epoch of the claim that
// refused it (SupersededRenewal), which the registration route logs as the refusal's
// holder_epoch: the claim the renewal read, where that read already carries a later epoch than
// the one stated, and the claim the leader holds once the renewal's write lost its
// compare-and-swap to a grant made under it. Neither refusal writes the claim or is a failure.
func TestARenewalRefusedAsSupersededAnswersTheStandingClaimsEpoch(t *testing.T) {
	t.Parallel()
	const (
		role   = "renewal-superseded"
		holder = "ses_renewal_superseded"
		winner = "ses_renewal_superseded_winner"
	)
	t.Run("refused before its write", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
		granted := storedRoleClaim(t, reg, role)
		stated := granted.HolderEpoch() - 1

		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, nil, NewHolderStatement(HolderEpochs{role: stated}, nil))

		want := []SupersededRenewal{{Role: role, HolderEpoch: granted.HolderEpoch()}}
		if err != nil || len(renewal.Renewed) != 0 || !slices.Equal(renewal.Superseded, want) {
			t.Fatalf("the renewal stating epoch %d over the claim at %d renewed %v and refused %+v with %v, want %+v refused and no error",
				stated, granted.HolderEpoch(), renewal.Renewed, renewal.Superseded, err, want)
		}
		if after := storedRoleClaim(t, reg, role); after.Revision != granted.Revision {
			t.Fatalf("the refused renewal moved the claim from revision %d to %d, want it written by none", granted.Revision, after.Revision)
		}
		assertNoRenewalFailure(t, reg, role, holder)
	})
	t.Run("refused at the leader's read after its write lost", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
		granted := storedRoleClaim(t, reg, role)
		racing := raceFirstMarkWith(reg, func() {
			winning := RoleClaimRequest{SessionID: winner, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role}
			if _, _, err := reg.SetRoleWithPrevious(context.Background(), winning); err != nil {
				t.Errorf("the grant that lands between the renewal's read and its write: %v", err)
			}
		})

		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, nil, NewHolderStatement(HolderEpochs{role: granted.HolderEpoch()}, nil))

		won := storedRoleClaim(t, reg, role)
		if racing.updates != 1 || won.HolderSessionID != winner || won.HolderEpoch() <= granted.HolderEpoch() {
			t.Fatalf("UNKNOWN: the renewal made %d conditional updates and the leader holds %+v, not one update lost to %s's grant above epoch %d, so the row tests nothing",
				racing.updates, won, winner, granted.HolderEpoch())
		}
		want := []SupersededRenewal{{Role: role, HolderEpoch: won.HolderEpoch()}}
		if err != nil || len(renewal.Renewed) != 0 || !slices.Equal(renewal.Superseded, want) {
			t.Fatalf("the renewal stating epoch %d whose write lost to the claim at %d renewed %v and refused %+v with %v, want %+v refused and no error",
				granted.HolderEpoch(), won.HolderEpoch(), renewal.Renewed, renewal.Superseded, err, want)
		}
		assertNoRenewalFailure(t, reg, role, holder)
	})
}

// A renewal asks its caller's rule (RenewRoleClaims' holds) once for each role it weighs, before it
// writes any claim. A role whose rule cannot be read is renewed. Where the renewal states an epoch
// for that role, the epoch is compared all the same, the role is answered in Unjudged too, no claim
// of any role that names no process is taken over, whether the role sorts before or after the one
// whose rule cannot be read, and such a claim and a refused epoch have the failure recorded. Under
// a statement a renewal earlier in the request judged (HolderStatement.JudgedBy), each refusal that
// renewal made is answered again, whether or not its role is in this renewal's set, once the rule is
// asked of it, and has no failure recorded: here another session took the role between the two
// renewals, so the role is in the set only where the session's record names it. With no rule, or one
// that holds the role, the refusal is answered again; one that refuses the role drops it; one that
// cannot be read answers it in Unjudged as well. Control: a renewal that answers a refusal again only
// for a role of its set drops that refusal.
func TestARenewalAsksItsRuleOnceForEachRoleItWeighs(t *testing.T) {
	t.Parallel()
	const (
		role   = "renewal-rule"
		holder = "ses_renewal_rule"
		winner = "ses_renewal_rule_winner"
	)
	errRuleUnread := errors.New("the caller's rule could not be read")
	unread := RoleRule(func(string) (bool, error) { return false, errRuleUnread })
	counting := func(t *testing.T, rule RoleRule) RoleRule {
		t.Helper()
		if rule == nil {
			return nil
		}
		calls := map[string]int{}
		t.Cleanup(func() {
			if len(calls) != 1 || calls[role] != 1 {
				t.Errorf("the renewal asked its rule %v, want %s once", calls, role)
			}
		})
		return func(key string) (bool, error) {
			calls[key]++
			return rule(key)
		}
	}
	for _, row := range []struct {
		name, instance string
		older          uint64
	}{
		{"a role stated with its claim's epoch is renewed and unjudged where its rule cannot be read", roleClaimInstance, 0},
		{"a role stated with an older epoch is refused and unjudged where its rule cannot be read", roleClaimInstance, 1},
		{"a role whose claim names no process is not taken over and unjudged where its rule cannot be read", "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg, _ := renewableRoleClaim(t, role, holder, row.instance)
			granted := storedRoleClaim(t, reg, role)

			renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, counting(t, unread), NewHolderStatement(HolderEpochs{role: granted.HolderEpoch() - row.older}, nil))

			var renewed []string
			var superseded []SupersededRenewal
			switch {
			case row.older > 0:
				superseded = []SupersededRenewal{{Role: role, HolderEpoch: granted.HolderEpoch()}}
			case row.instance != "":
				renewed = []string{role}
			}
			if err != nil || !slices.Equal(renewal.Renewed, renewed) || !slices.Equal(renewal.Superseded, superseded) || !slices.Equal(renewal.Unjudged, []string{role}) || !errors.Is(renewal.RuleErr, errRuleUnread) {
				t.Fatalf("the renewal answered %+v with %v, want %v renewed, %+v refused, %s unjudged for %v and no error", renewal, err, renewed, superseded, role, errRuleUnread)
			}
			if after := storedRoleClaim(t, reg, role); (after.Revision != granted.Revision) != (renewed != nil) || after.HolderEpoch() != granted.HolderEpoch() || after.ClientInstanceID != row.instance {
				t.Errorf("the renewal left the claim %+v, from %+v, want it written only where %s renews it, at its epoch and its process", after, granted, roleClaimInstance)
			}
			if failure, failed := reg.RenewalFailedWithin(role, holder, time.Hour); failed != (renewed == nil) || failed && !errors.Is(failure.Err, errRuleUnread) {
				t.Errorf("the renewal failure of %s is %v (recorded %t), want %v recorded where the claim was not renewed", role, failure.Err, failed, errRuleUnread)
			}
		})
	}
	for _, judged := range []string{"renewal-judged", "renewal-seen"} {
		t.Run("a claim that names no process is not taken over beside a role whose rule cannot be read/"+judged, func(t *testing.T) {
			t.Parallel()
			both := slices.Sorted(slices.Values([]string{judged, role}))
			reg, _ := renewableRoleClaim(t, judged, holder, "")
			ctx := testwait.Context(t)
			if _, _, err := reg.SetRoleWithPrevious(ctx, RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role}); err != nil {
				t.Fatalf("%s takes %s: %v", holder, role, err)
			}
			waitForHeld(t, reg, holder, both...)
			before, granted := storedRoleClaim(t, reg, judged), storedRoleClaim(t, reg, role)
			rule := func(key string) (bool, error) {
				if key == judged {
					return true, nil
				}
				return unread(key)
			}

			renewal, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, registeredRow(t, reg, holder), 0, rule, NewHolderStatement(HolderEpochs{role: granted.HolderEpoch()}, nil))

			if err != nil || !slices.Equal(renewal.Set, both) || !slices.Equal(renewal.Renewed, []string{role}) || !slices.Equal(renewal.Unjudged, []string{role}) {
				t.Fatalf("the renewal answered %+v with %v, want %s and %s weighed, %s alone renewed and unjudged, and no error", renewal, err, judged, role, role)
			}
			if after := storedRoleClaim(t, reg, judged); !reflect.DeepEqual(after, before) {
				t.Errorf("the renewal left %s's claim %+v, from %+v, want it as it stood: the request is answered an outage", judged, after, before)
			}
			if failure, failed := reg.RenewalFailedWithin(judged, holder, time.Hour); !failed || !errors.Is(failure.Err, errRuleUnread) {
				t.Errorf("the renewal failure of %s is %v (recorded %t), want %v", judged, failure.Err, failed, errRuleUnread)
			}
			assertNoRenewalFailure(t, reg, role, holder)
		})
	}
	t.Run("a role stated with no epoch is renewed under the same rule", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)

		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, counting(t, unread), HolderStatement{})

		if err != nil || !slices.Equal(renewal.Renewed, []string{role}) || renewal.Unjudged != nil {
			t.Fatalf("the renewal stating no epoch under a rule that cannot be read answered %+v with %v, want %s renewed and no error", renewal, err, role)
		}
	})
	t.Run("an earlier refusal is answered again as the rule says, and no failure is recorded", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
		ctx := testwait.Context(t)
		granted := storedRoleClaim(t, reg, role)
		stated := NewHolderStatement(HolderEpochs{role: granted.HolderEpoch() - 1}, nil)
		first, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, registeredRow(t, reg, holder), 0, nil, stated)
		refused := []SupersededRenewal{{Role: role, HolderEpoch: granted.HolderEpoch()}}
		if err != nil || !slices.Equal(first.Superseded, refused) {
			t.Fatalf("UNKNOWN: the first renewal answered %+v with %v, not %+v refused, so the row tests nothing", first, err, refused)
		}
		winning := RoleClaimRequest{SessionID: winner, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role}
		if _, _, err := reg.SetRoleWithPrevious(ctx, winning); err != nil {
			t.Fatalf("%s takes %s: %v", winner, role, err)
		}
		waitForHeld(t, reg, winner, role)
		judged := stated.JudgedBy(first)
		for _, row := range []struct {
			name       string
			holds      RoleRule
			superseded []SupersededRenewal
			unjudged   []string
		}{
			{name: "no rule", superseded: refused},
			{name: "a rule that holds the role", holds: func(string) (bool, error) { return true, nil }, superseded: refused},
			{name: "a rule that refuses the role", holds: func(string) (bool, error) { return false, nil }},
			{name: "a rule that cannot be read", holds: unread, superseded: refused, unjudged: []string{role}},
		} {
			for _, topics := range [][]string{nil, {contracts.RoleTopicPrefix + role}} {
				t.Run(fmt.Sprintf("%s/%d role topics recorded", row.name, len(topics)), func(t *testing.T) {
					var set []string
					if len(topics) > 0 && row.superseded != nil {
						set = []string{role}
					}

					renewal, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, Interest{SessionID: holder, Topics: topics}, 0, counting(t, row.holds), judged)

					if err != nil || !slices.Equal(renewal.Set, set) || !slices.Equal(renewal.Superseded, row.superseded) || !slices.Equal(renewal.Unjudged, row.unjudged) {
						t.Errorf("under %s the renewal after the first answered %+v with %v, want %v weighed, %+v refused, %v unjudged and no error", row.name, renewal, err, set, row.superseded, row.unjudged)
					}
					assertNoRenewalFailure(t, reg, role, holder)
				})
			}
		}
	})
}

type lostUpdateAnswer struct {
	jetstream.KeyValue
	lands bool
	tried *RoleClaim
}

func (kv lostUpdateAnswer) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	tried, err := DecodeRoleClaim(value)
	if err != nil {
		return 0, err
	}
	*kv.tried = tried
	if kv.lands {
		if _, err := kv.KeyValue.Update(ctx, key, value, revision); err != nil {
			return 0, err
		}
	}
	return 0, bus.ErrRequestLostWithConnection
}

func TestARenewalWhoseAnswerWasLostAcceptsTheClaimItTriedToWriteAlone(t *testing.T) {
	t.Parallel()
	const (
		role   = "renewal-lost-answer"
		holder = "ses_renewal_lost_answer"
		winner = "ses_renewal_lost_answer_winner"
	)
	grant := func(session, instance string) func(*testing.T, *Registry, RoleClaim) {
		return func(t *testing.T, reg *Registry, _ RoleClaim) {
			t.Helper()
			claimRoleAs(t, reg, session, "example-host", role, instance)
		}
	}
	grantAtTheTriedEpoch := func(session string) func(*testing.T, *Registry, RoleClaim) {
		return func(t *testing.T, reg *Registry, tried RoleClaim) {
			t.Helper()
			standing := RoleClaim{HolderSessionID: session, ClaimedAt: tried.ClaimedAt, ClientInstanceID: roleClaimInstance, GrantID: formatEpochGrantID(tried.HolderEpoch(), "0123456789abcdef0123456789abcdef")}
			data, err := encodeRoleClaim(standing)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.roleKV.Legacy().Put(role, data); err != nil {
				t.Fatalf("store %s's grant of %s: %v", session, role, err)
			}
		}
	}
	adoption := func(t *testing.T, reg *Registry, tried RoleClaim) {
		t.Helper()
		following := Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}}
		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, following, 0, nil, HolderStatement{})
		standing := storedRoleClaim(t, reg, role)
		if err != nil || len(renewal.Renewed) != 1 || standing.ClientInstanceID != tried.ClientInstanceID || !standing.sameGrant(tried) || standing.HolderEpoch() == tried.HolderEpoch() {
			t.Fatalf("UNKNOWN: the adoption by another request of the process answered %+v with %v and left %+v, not the process and grant that the first renewal tried to write, %+v, at another epoch, so the row tests nothing", renewal, err, standing, tried)
		}
	}
	adoptionAtTheTriedEpoch := func(t *testing.T, reg *Registry, tried RoleClaim) {
		t.Helper()
		standing := tried
		standing.ClientInstanceID = roleClaimSecondInstance
		data, err := encodeRoleClaim(standing)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.roleKV.Legacy().Put(role, data); err != nil {
			t.Fatalf("store the second process's adoption of %s: %v", role, err)
		}
	}
	withoutEpoch := func(grantID string) func(*testing.T, *Registry) {
		return func(t *testing.T, reg *Registry) {
			t.Helper()
			claim := storedRoleClaim(t, reg, role)
			storeRoleClaim(t, reg.roleKV.Legacy(), role, RoleClaim{HolderSessionID: holder, ClaimedAt: claim.ClaimedAt, ClientInstanceID: roleClaimInstance, GrantID: grantID})
		}
	}
	for _, row := range []struct {
		name    string
		from    func(*testing.T, *Registry)
		lands   bool
		then    []func(*testing.T, *Registry, RoleClaim)
		refused bool
	}{
		{name: "the write landed", lands: true},
		{name: "the write bound an epoch to the process's own claim of a build without epochs, and landed", lands: true, from: withoutEpoch("0123456789abcdef0123456789abcdef")},
		{name: "the write bound an epoch to the process's own claim of a build without grant ids, and landed", lands: true, from: withoutEpoch("")},
		{name: "the write did not land"},
		{name: "the write bound an epoch to the process's own claim of a build without epochs, and did not land", from: withoutEpoch("0123456789abcdef0123456789abcdef")},
		{name: "the write landed, and the same process lost the role and took it back", lands: true, refused: true,
			then: []func(*testing.T, *Registry, RoleClaim){grant(winner, roleClaimSecondInstance), grant(holder, roleClaimInstance)}},
		{name: "the write did not land, and another session was granted the role at the epoch it tried", refused: true,
			then: []func(*testing.T, *Registry, RoleClaim){grantAtTheTriedEpoch(winner)}},
		{name: "the write did not land, and the same session was granted the role again at the epoch it tried", refused: true,
			then: []func(*testing.T, *Registry, RoleClaim){grantAtTheTriedEpoch(holder)}},
		{name: "the write did not land, and another request of the process adopted the claim", refused: true,
			then: []func(*testing.T, *Registry, RoleClaim){adoption}},
		{name: "the write did not land, and another process of the session adopted the claim at the epoch it tried", refused: true,
			then: []func(*testing.T, *Registry, RoleClaim){adoptionAtTheTriedEpoch}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reg, _ := renewableRoleClaim(t, role, holder, "")
			ctx := testwait.Context(t)
			if row.from != nil {
				row.from(t, reg)
			}
			before := storedRoleClaim(t, reg, role)
			stated := NewHolderStatement(HolderEpochs{role: max(before.HolderEpoch(), 1)}, nil)
			following := Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}}
			var tried RoleClaim
			answering := reg.roleKV
			reg.roleKV = bus.NewKeyValue(answering.Legacy(), lostUpdateAnswer{KeyValue: answering.WatchHandle(), lands: row.lands, tried: &tried}, answering.Streams())
			first, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, following, 0, nil, stated)
			reg.roleKV = answering
			if !errors.Is(err, bus.ErrRequestLostWithConnection) || len(first.Renewed) != 0 || tried.HolderEpoch() <= before.HolderEpoch() {
				t.Fatalf("UNKNOWN: the first renewal answered %+v with %v and tried to write %+v over epoch %d, not a lost answer to a raised epoch, so the row tests nothing", first, err, tried, before.HolderEpoch())
			}
			for _, then := range row.then {
				then(t, reg, tried)
			}
			standing := storedRoleClaim(t, reg, role)
			if landed := standing.HolderEpoch() == tried.HolderEpoch() && standing.GrantID == tried.GrantID; len(row.then) == 0 && landed != row.lands {
				t.Fatalf("UNKNOWN: after the first renewal the claim is %+v, want the write landed %t, so the row tests nothing", standing, row.lands)
			}

			second, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, following, 0, nil, stated.JudgedBy(first))

			after := storedRoleClaim(t, reg, role)
			if row.refused {
				if want := []SupersededRenewal{{Role: role, HolderEpoch: standing.HolderEpoch()}}; err != nil || !slices.Equal(second.Superseded, want) {
					t.Errorf("the request's second renewal answered %+v with %v, want %+v refused: the standing claim is not the one its first renewal tried to write", second, err, want)
				}
				if !reflect.DeepEqual(after, standing) {
					t.Errorf("the refused renewal left %+v, want %+v unwritten", after, standing)
				}
				return
			}
			if err != nil || len(second.Superseded) != 0 || !slices.Equal(second.Renewed, []string{role}) {
				t.Errorf("the request's second renewal answered %+v with %v, want %s renewed: its own write refuses nothing it stated", second, err, role)
			}
			if after.HolderSessionID != holder || after.ClientInstanceID != roleClaimInstance || row.lands && after.HolderEpoch() != tried.HolderEpoch() {
				t.Errorf("after the second renewal the claim is %+v, want %s's process holding it, at epoch %d where the first write landed", after, holder, tried.HolderEpoch())
			}
		})
	}
}

func TestNoRegistrationRenewsAClaimItsHolderHandedBack(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_handing_back"
		liveWindow = time.Minute
		beat       = 20 * time.Second
	)
	reg, advance := renewableRoleClaim(t, role, holder, roleClaimInstance)
	alive := func(string) bool { return true }

	advance(beat)
	if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
		t.Fatalf("renew %s's role claims before the hand-back: %v", holder, err)
	}
	renewed := storedRoleClaim(t, reg, role)
	if renewed.RenewedAt != renewed.ClaimedAt+beat.Milliseconds() {
		t.Fatalf("the claim was renewed at %d, want the registration's own moment %d", renewed.RenewedAt, renewed.ClaimedAt+beat.Milliseconds())
	}

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("hand %s's role back from a release naming no process: %v", role, err)
	}
	marked := storedRoleClaim(t, reg, role)
	if !marked.HandedBack || marked.HolderSessionID != holder || marked.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the claim after the hand-back is %+v, want %s's claim of process %q marked handed back", marked, holder, roleClaimInstance)
	}

	for _, since := range []time.Duration{2 * beat, liveWindow, liveWindow + beat} {
		advance(since)
		for _, instance := range []string{roleClaimInstance, ""} {
			if _, err := renewRoleClaims(t, reg, holder, instance); err != nil {
				t.Fatalf("a registration %s after the hand-back by process %q: %v; want it to renew nothing, not fail", since, instance, err)
			}
			if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, marked) {
				t.Fatalf("the claim %s after the hand-back, registered by process %q, is %+v, want it exactly as the hand-back left it, %+v",
					since, instance, stood, marked)
			}
			assertNoRenewalFailure(t, reg, role, holder)
		}
	}

	advance(2 * liveWindow)
	sweep, err := reg.ReapRoleClaims(context.Background(), alive, 0, liveWindow)
	if err != nil || sweep.Reaped != 1 {
		t.Fatalf("the sweep a live window after the hand-back freed %+v, %v; want the one claim nobody answers for", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

func TestARegistrationThatStatesNoProcessRenewsTheClaimsThatNameNone(t *testing.T) {
	t.Parallel()
	const (
		role   = "legion-controller"
		holder = "ses_registering_no_process"
		beat   = 2 * time.Minute
	)
	reg, advance := renewableRoleClaim(t, role, holder, "")
	claimed := storedRoleClaim(t, reg, role)
	advance(beat)

	if _, err := renewRoleClaims(t, reg, holder, ""); err != nil {
		t.Fatalf("renew %s's role claims from a registration stating no process: %v", holder, err)
	}

	renewed := storedRoleClaim(t, reg, role)
	if want := claimed.ClaimedAt + beat.Milliseconds(); renewed.RenewedAt != want {
		t.Fatalf("the claim was renewed at %d, want the registration's own moment %d: a registration stating no process renews the claims that name none",
			renewed.RenewedAt, want)
	}
	if renewed.ClientInstanceID != "" {
		t.Fatalf("the renewed claim names the process %q, want none: a registration that cannot say which process it is adopts no claim", renewed.ClientInstanceID)
	}
	if renewed.HolderSessionID != holder || renewed.ClaimedAt != claimed.ClaimedAt || renewed.PreviousSessionID != roleClaimPredecessor || !renewed.RenewedWithoutProcess {
		t.Fatalf("the renewed claim is %+v, want %s's claim of %d continuing %s, noting a renewal that stated no process: a renewal writes the renewal alone",
			renewed, holder, claimed.ClaimedAt, roleClaimPredecessor)
	}

	advance(2 * beat)
	if _, err := renewRoleClaims(t, reg, holder, roleClaimSecondInstance); err != nil {
		t.Fatalf("a registration stating a process after that renewal: %v", err)
	}
	if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, renewed) {
		t.Fatalf("the claim after a registration stating a process is %+v, want it exactly as the renewal that stated none left it, %+v: a claim its holder renews stating no process is adopted by no registration", stood, renewed)
	}

	advance(3 * beat)
	if _, err := renewRoleClaims(t, reg, holder, ""); err != nil {
		t.Fatalf("the holder's second registration stating no process: %v", err)
	}
	again := storedRoleClaim(t, reg, role)
	if want := claimed.ClaimedAt + (3 * beat).Milliseconds(); again.RenewedAt != want || again.ClientInstanceID != "" || !again.RenewedWithoutProcess || again.Revision == renewed.Revision {
		t.Fatalf("the claim after the holder's second registration is %+v (revision %d), want it renewed at %d past revision %d, still naming no process and noting the renewal", again, again.Revision, want, renewed.Revision)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

// If this test fails because it is brittle, delete it.
func TestAHoldersRegistrationsKeepItsClaimRenewedWhileItRuns(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_still_holding"
		liveWindow = time.Minute
		beat       = 20 * time.Second
	)
	reg, advance := renewableRoleClaim(t, role, holder, roleClaimInstance)
	gone := func(string) bool { return false }

	for since := beat; since < 2*liveWindow; since += beat {
		advance(since)
		if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
			t.Fatalf("renew %s's role claims %s after the claim: %v", holder, since, err)
		}
		if renewed := storedRoleClaim(t, reg, role); renewed.RenewedAt != renewed.ClaimedAt+since.Milliseconds() {
			t.Fatalf("the claim %s after it was taken was renewed at %d, want %d: the holder's own registration renews it",
				since, renewed.RenewedAt, renewed.ClaimedAt+since.Milliseconds())
		}
		sweep, err := reg.ReapRoleClaims(context.Background(), gone, 0, liveWindow)
		if err != nil || sweep.Reaped != 0 {
			t.Fatalf("the sweep %s after the claim freed %+v, %v; want none: the holder answered for it this beat", since, sweep, err)
		}
		assertRoleHolder(t, reg, role, holder)
	}
}

func TestARenewalKeepsTheHigherOrderOnTheClaimSoAnOlderReleaseLeavesIt(t *testing.T) {
	t.Parallel()
	const (
		role  = "legion-controller"
		older = 5
	)
	type renewal struct {
		order uint64
		at    time.Duration
	}
	for _, tc := range []struct {
		name     string
		holder   string
		renewals []renewal
		recorded uint64
		freed    bool
	}{
		{name: "a renewal at order 4 stamped before the renewal at order 6 lands after it", holder: "ses_late_lower_order",
			renewals: []renewal{{6, 2 * time.Minute}, {4, time.Minute}}, recorded: 6},
		{name: "a renewal with no order lands in the millisecond of the renewal at order 4", holder: "ses_unnumbered_same_millisecond",
			renewals: []renewal{{4, time.Minute}, {0, time.Minute}}},
		{name: "control: the renewal at order 6 alone", holder: "ses_higher_order_alone",
			renewals: []renewal{{6, 2 * time.Minute}}, recorded: 6},
		{name: "control: a renewal with no order lands a millisecond after the renewal at order 4", holder: "ses_unnumbered_next_millisecond",
			renewals: []renewal{{4, time.Minute}, {0, time.Minute + time.Millisecond}}},
		{name: "control: the renewal at order 4 alone", holder: "ses_lower_order_alone",
			renewals: []renewal{{4, time.Minute}}, freed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, _ := renewableRoleClaim(t, role, tc.holder, roleClaimInstance)
			ctx := testwait.Context(t)
			claimed := storedRoleClaim(t, reg, role)
			row := registeredRow(t, reg, tc.holder)
			var snap RoleReleaseSnapshot
			refusesEach := func(string) (bool, error) { return false, nil }
			if err := reg.SnapshotRefusedRoleClaims(ctx, tc.holder, refusesEach, row.Topics, true, &snap); err != nil || snap.Empty() {
				t.Fatalf("the release's read of the claims the role view gives %s, %v, held no claim (empty %t): %v", tc.holder, heldRoles(t, reg, tc.holder), snap.Empty(), err)
			}
			for _, step := range tc.renewals {
				registered := claimed.ClaimedAt + step.at.Milliseconds()
				renewed, err := reg.RenewRoleClaims(ctx, tc.holder, roleClaimInstance, row, registered, nil, HolderStatement{}.AtOrder(step.order))
				if err != nil || !slices.Equal(renewed.Renewed, []string{role}) {
					t.Fatalf("the renewal at order %d stamped %d renewed %v with %v, want [%s] and no error", step.order, registered, renewed.Renewed, err, role)
				}
			}
			renewed := storedRoleClaim(t, reg, role)
			recorded, known := renewed.RecordedOrder()
			released, stood, err := reg.ReleaseRoleClaimSnapshot(ctx, tc.holder, snap, older)
			if err != nil {
				t.Fatalf("the release at order %d of the claim read at revision %d: %v", older, claimed.Revision, err)
			}
			after := storedRoleClaim(t, reg, role)
			if tc.freed {
				if after.HolderSessionID != "" || !slices.Equal(released, []string{role}) {
					t.Fatalf("control: the release at order %d released %v and stood %v over a claim that records order %d (known %t); the claim reads %+v, want it freed",
						older, released, stood, recorded, known, after)
				}
				return
			}
			if after.HolderSessionID != tc.holder || !slices.Equal(stood, []string{role}) {
				t.Errorf("after the renewals %v the claim records order %d (known %t); the release at order %d of the claim read at revision %d released %v and stood %v, and the claim reads %+v: the release freed a claim a newer renewal relies on",
					tc.renewals, recorded, known, older, claimed.Revision, released, stood, after)
			}
			if wantKnown := tc.recorded != 0; known != wantKnown || recorded != tc.recorded {
				t.Errorf("after the renewals %v the claim records order %d (known %t), want %d (known %t)", tc.renewals, recorded, known, tc.recorded, wantKnown)
			}
		})
	}
}
