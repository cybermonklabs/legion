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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
	return reg.RenewRoleClaims(context.Background(), sessionID, instance, registeredRow(t, reg, sessionID), 0, nil, nil, nil)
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
		renewal, err := reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, registered, nil, nil, nil)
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
			renewal, err := reg.RenewRoleClaims(context.Background(), tc.session, tc.instance, row, 0, nil, nil, nil)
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
