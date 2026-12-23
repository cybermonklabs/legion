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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// roleClaimInstance is the client instance a test claim names: the process that holds it, as a
// session registration names one (session.SessionEntry.ClientInstanceID).
const roleClaimInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"

// A claim this build writes names the process that holds it and the moment that process last
// answered for it, and both survive the round trip through the bucket. The two stamps a claim
// write makes are one reading of the registry's clock, so a claim is renewed as of the instant it
// lands and LastAnsweredAt reads it there.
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

// A claim whose request refreshed the claimant's registration first is stamped claimed and renewed
// at the registration time that refresh wrote (RoleClaimRequest.RegisteredAt), not at the later
// reading of the registry's clock its own write comes at. A role lookup judges the holder by that
// registration and lapses it once the registration is older than the live window, so from that
// moment the claim reads as no longer renewed too, though its write came 1.5 s after the refresh,
// the gap a stalled request opened between the two writes.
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

// A record that carries no client instance and no renewal is one an earlier build wrote, and it
// is read as it is rather than refused: both fields are zero, and the claim last answered when it
// was claimed, which is what keeps it inside a live window its holder is still inside. The bare
// session id that build also stored carries neither a holder's process nor a time at all.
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

// No reader of the role bucket reports a record of either older shape unreadable: the registry's
// own read answers the holder each one names, the watched copy RolesHeldBy and the session
// listing answer from gives that holder the role, and nothing is logged at WARN, which is how a
// claim this build cannot read is reported (roleCache.Apply). The registry, its role claim scan
// and its watchers log to a logger of the test's own (WithLogger); the lines of the bucket's open
// (bus.EnsureKeyValue) go where slog.Default() points, and read no record a claim is stored in.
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

// renewedRoleClaim gives holder role at a fixed moment, through a registry whose clock the
// returned advance moves that far past the claim: nothing ever registers holder's session, so
// every isAlive these tests pass answers that the holder is gone and the claim's own renewal is
// all that keeps it.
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

// When the holder's session is gone and its claim has not been renewed within
// the live window, both an explicit release and a sweep free the role.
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

// Registry.ClaimRenewedWithin is the one test of a claim's renewal, and the sweep and POST
// /v1/roles/set weighing a claim held under the claimant's own session id both read a claim
// through it, against this registry's own clock: there is one clock for the two of them, and a
// test that moves it moves both readings. A claim an earlier build wrote carries no renewal and
// is weighed at the moment it was claimed, so it is renewed while that moment is inside the
// window and stale once it is older; a window of zero holds nothing renewed, and neither does a
// record carrying no time at all.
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

// roleClaimSecondInstance is the second process one session id can be claimed under: another
// client instance that resumed the session the claim names, which a renewal must not let move
// the holder's claim.
const roleClaimSecondInstance = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"

// roleClaimPredecessor is the session a seeded claim continues, carried on the claim as
// provenance: a renewal leaves it exactly as the claim that took the role left it.
const roleClaimPredecessor = "ses_renewal_predecessor"

// renewableRoleClaim opens a registry whose role claim view answers, since RenewRoleClaims weighs
// the roles that view names beside the interest record it is given, and gives holder role through
// the process instance names, which writes the role's lane topic into holder's interest record
// too (SetRoleWithPrevious). The claim is a soft one continuing a predecessor, so what a renewal
// leaves alone - the holder, the moment the role was taken, and whom it was taken from - is all
// on the record to read back. The returned advance moves the registry's clock that far past the
// claim, which is where every renewal these cases make lands.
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

// storedRoleClaim reads role's claim back from the bucket, with the revision the record stands at.
func storedRoleClaim(t *testing.T, reg *Registry, role string) RoleClaim {
	t.Helper()
	claim, err := reg.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim
}

// registeredRow is sessionID's interest record as the bucket holds it now, the row a
// registration's own write returns and hands to RenewRoleClaims, and a row naming no topic for a
// session the bucket holds no record for.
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

// renewRoleClaims is RenewRoleClaims over sessionID's stored interest record (registeredRow), the
// row a registration's write of that same record returns.
func renewRoleClaims(t *testing.T, reg *Registry, sessionID, instance string) (RoleRenewal, error) {
	t.Helper()
	return reg.RenewRoleClaims(context.Background(), sessionID, instance, registeredRow(t, reg, sessionID), 0, nil, HolderStatement{})
}

// A registration by the very process a claim names moves that claim's renewal to the moment it
// registered, which is what makes RenewedAt the holder's heartbeat rather than the instant the
// role was taken. Everything else on the record is the claim's own provenance and is left as the
// claim that took the role left it.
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

// A registration renews its process's claim at the registration time its own entry write stamped
// (RenewRoleClaims' registeredAt), not at the later reading of the registry's clock its renewal's
// write comes at, so a lookup that lapses the holder at that registration finds its claim no longer
// renewed. The time is taken as it stands, never the later of it and the stored renewal: the next
// registration, written through a listener whose clock runs a second behind the one that wrote the
// stored renewal and less than a second later, stamps an earlier time, which is the time the lookup
// then judges the holder by, so the claim's renewal moves back with it. The claim's provenance is
// left as the claim that took the role left it.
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

// A claim whose claimant stated no process names none, and the first registration of the
// session holding it that states a process writes that process in, since no registration has
// renewed the claim stating none: the one heartbeat in which such a claim is open to any process
// of its session. It is still the same claim, taken at the same moment from the same
// predecessor, so nothing but the process and the renewal is written.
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

// A renewal is the holder's own heartbeat and moves nothing else: not a claim a second process
// that resumed the holder's session id registers under, not a claim naming a process when the
// registration states none - an absent instance names no process, so it matches no claim that
// names one and adopts none either - and not a claim of a session the registration is not for.
// Each registration's row names the role's lane, so the role is in the renewal's set and its
// claim record is what leaves it alone, and none of these is a failure to record.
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

// A renewal that loses its conditional write lost it to a claim that landed after the renewal
// read the record: the record is that claimant's now, so the renewal is dropped where it stands.
// It is never read again and written into the claim that won, which would stamp this process's
// heartbeat on a claim it does not hold, and the registration that made it is not failed.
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
		// A hard claim retries a conflict until it lands, so it lands under the renewal's read
		// and the renewal's own update meets the bucket's refusal, not one this hook invented.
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

// A renewal asks its caller's rule (RenewRoleClaims' holds) once for each role it weighs, where it
// weighs that role. A role it states an epoch for whose rule cannot be read is answered in
// Unjudged and neither renewed nor written, while the same rule over a role stated with no epoch
// leaves the renewal as it is, and the claim is renewed. Under a statement a renewal earlier in
// the request judged (HolderStatement.JudgedBy), each refusal that renewal made is answered again
// whether or not its role is in this renewal's set, which does not name it, once the rule is asked
// of it: here another session took the role between the two renewals, so the role is in neither
// source. With no rule, or one that holds the role, the refusal is answered again; one that
// refuses the role drops it; one that cannot be read answers the role in Unjudged. Control: a
// renewal that answers a refusal again only for a role of its set drops that refusal.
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
	t.Run("a stated role whose rule cannot be read is unjudged and unwritten", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
		granted := storedRoleClaim(t, reg, role)

		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, counting(t, unread), NewHolderStatement(HolderEpochs{role: granted.HolderEpoch()}, nil))

		if err != nil || !slices.Equal(renewal.Unjudged, []string{role}) || len(renewal.Set) != 0 || len(renewal.Renewed) != 0 || len(renewal.Superseded) != 0 {
			t.Fatalf("the renewal stating %s's epoch under a rule that cannot be read answered %+v with %v, want %s unjudged alone and no error", role, renewal, err, role)
		}
		if after := storedRoleClaim(t, reg, role); after.Revision != granted.Revision {
			t.Fatalf("the unjudged renewal moved the claim from revision %d to %d, want it written by none", granted.Revision, after.Revision)
		}
	})
	t.Run("a role stated with no epoch is renewed under the same rule", func(t *testing.T) {
		t.Parallel()
		reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)

		renewal, err := reg.RenewRoleClaims(testwait.Context(t), holder, roleClaimInstance, registeredRow(t, reg, holder), 0, counting(t, unread), HolderStatement{})

		if err != nil || !slices.Equal(renewal.Renewed, []string{role}) || renewal.Unjudged != nil {
			t.Fatalf("the renewal stating no epoch under a rule that cannot be read answered %+v with %v, want %s renewed and no error", renewal, err, role)
		}
	})
	t.Run("an earlier refusal of a role outside the set is answered again as the rule says", func(t *testing.T) {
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
			{name: "a rule that cannot be read", holds: unread, unjudged: []string{role}},
		} {
			// Sequential: these rules weigh the same earlier refusal and registry.
			t.Run(row.name, func(t *testing.T) {
				renewal, err := reg.RenewRoleClaims(ctx, holder, roleClaimInstance, Interest{SessionID: holder}, 0, counting(t, row.holds), judged)
				if err != nil || len(renewal.Set) != 0 || !slices.Equal(renewal.Superseded, row.superseded) || !slices.Equal(renewal.Unjudged, row.unjudged) {
					t.Errorf("under %s the renewal after the first answered %+v with %v, want no set, %+v refused, %v unjudged and no error", row.name, renewal, err, row.superseded, row.unjudged)
				}
			})
		}
	})
}

// The hand-back a client built before a release named its process sends: it names the role's
// own lane topic and states no process, so it frees no claim (RoleReleaseAuthority.frees) and
// marks the claim handed back instead. The defect this guards is what followed such a release
// before the mark: the holder went on renewing the claim for as long as its process ran, so the
// role stayed with the very process that gave it up. No registration renews a marked claim,
// whoever sends it, so the renewal stands where the hand-back left it and the role claim reaper
// frees the role at its first pass past the live window.
//
// The client that handed the role back is still running and still registering, so the sweep is
// given an isAlive that answers true for its session throughout: a role handed back comes free
// a live window later, at the sweep that follows, while its old holder lives, which is the
// whole of what the mark buys.
// A row that asked the sweep over a holder the session bucket had lost would pass with the
// reaper reading that liveness and the hand-back doing nothing. The control is the heartbeat
// before the hand-back, which renews this very claim through this very call: without it a case
// that proved nothing - a renewal that never happened at all - would read as this defect fixed.
func TestNoRegistrationRenewsAClaimItsHolderHandedBack(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_handing_back"
		liveWindow = time.Minute
		beat       = 20 * time.Second
	)
	reg, advance := renewableRoleClaim(t, role, holder, roleClaimInstance)
	// The handing-back client goes on running, and goes on registering the session id it
	// handed the role back under (the registrations below), so its session is alive to every
	// reader for as long as this case runs.
	alive := func(string) bool { return true }

	// The control: before the hand-back the holder's registration renews the claim.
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

	// Every heartbeat the holder's process sends after it, and every one that states no process.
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

	// A live window past that last renewal, the claim is nobody's live hold and the sweep frees
	// the role, though the process that handed it back is still there and still registering.
	advance(2 * liveWindow)
	sweep, err := reg.ReapRoleClaims(context.Background(), alive, 0, liveWindow)
	if err != nil || sweep.Reaped != 1 {
		t.Fatalf("the sweep a live window after the hand-back freed %+v, %v; want the one claim nobody answers for", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

// A registration that states no process renews the claims of its own session that name none, and
// leaves them naming none: the claim of a client that cannot say which process it is stays
// renewed while that client registers. It adopts nothing, which is the other half of the rule the
// rows above hold, and it notes the renewal (RoleClaim.RenewedWithoutProcess): the claim's holder
// answers for it, so from then on a registration that states a process - which may be a second
// process that resumed the session's id - adopts it no more than it renews a claim naming another
// process.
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

	// The holder's next registration, stating no process again, renews the claim that already
	// carries the note: a client that cannot say which process it is keeps its claim renewed for
	// as long as it runs, not only at its first heartbeat.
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

// The holder that did not hand its role back keeps it however long it runs: every registration of
// the process the claim names renews the claim, and no sweep inside the live window of that
// renewal frees the role. It is the control the hand-back case is read against - a renewal that
// stopped for any other reason would make that case pass for the wrong reason.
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
