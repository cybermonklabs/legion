package store

import (
	"context"
	"encoding/json"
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
	reg, _, claimed, _ := clockedColdRegistry(t)
	const (
		role   = "legion-controller"
		holder = "ses_claiming_process"
	)
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	stored := storedRoleClaim(t, reg, role)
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

// A per-try refresh supplies the actual session stamp, not the registry's later clock reading.
// This store-only source fixture is distinct from the real listener/session ordering tests.
func TestAClaimIsStampedAtTheRegistrationTimeItsRequestWrote(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()

	reg, _ := coldRegistry(t, conn)
	registered := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	// The claim's write comes after the refresh, on the registry's clock.
	reg.now = func() time.Time { return registered.Add(1500 * time.Millisecond) }
	const (
		role       = "legion-controller"
		holder     = "ses_refreshed_claimant"
		liveWindow = time.Minute
	)
	claim := RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role,
		Refresh: func(context.Context) (int64, error) { return registered.UnixMilli(), nil }}
	if _, err := reg.SetRoleWithPrevious(context.Background(), claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}

	stored := storedRoleClaim(t, reg, role)
	if want := registered.UnixMilli(); stored.ClaimedAt != want || stored.RenewedAt != want {
		t.Fatalf("the stored claim was claimed at %d and renewed at %d, want both the registration time %d its request wrote, not the registry's clock %d",
			stored.ClaimedAt, stored.RenewedAt, want, reg.now().UnixMilli())
	}
	reg.now = func() time.Time { return registered.Add(liveWindow + time.Millisecond) }
	if reg.ClaimRenewedWithin(stored, liveWindow) {
		t.Fatalf("the claim reads renewed within %s once its registration is %s old, past the window a lookup reads its holder live in", liveWindow, liveWindow+time.Millisecond)
	}
}

// Acknowledged grants confirm the latest matching process's registration, not the largest clock.
// The confirmation changes only RenewedAt at the grant's exact revision.
func TestAGrantConfirmsItsOwnProcesssLatestStamp(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_reclaiming_holder"
	reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)
	refreshed := before.ClaimedAt + 2000
	latest := refreshed - 1000
	req := RoleClaimRequest{SessionID: holder, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role,
		Refresh:     func(context.Context) (int64, error) { return refreshed, nil },
		LatestStamp: func(context.Context) (int64, string, bool, error) { return latest, roleClaimInstance, true, nil }}
	if _, err := reg.SetRoleWithPrevious(testwait.Context(t), req); err != nil {
		t.Fatal(err)
	}
	granted := storedRoleClaim(t, reg, role)
	if granted.ClaimedAt != refreshed || granted.RenewedAt != latest || granted.GrantID == before.GrantID || granted.ClientInstanceID != roleClaimInstance {
		t.Fatalf("confirmed grant=%+v, want ClaimedAt=%d RenewedAt=%d and a fresh grant", granted, refreshed, latest)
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
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	return reg, func(since time.Duration) { elapsed.Store(int64(since)) }
}

// The incident this guards: a second process resumed the holder's session id and deregistered it,
// so the holder's session record is gone while the holder itself goes on answering for its claim.
// The claim's own renewal is inside the live window, so the sweep keeps the claim whatever the
// session bucket says of its holder - the renewal is the one thing that says the holder is still
// there, and the sweep reads it before it asks anything else (ReapRoleClaims).
func TestAClaimRenewedInsideTheLiveWindowIsKeptThoughItsHoldersSessionRecordIsGone(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_renewing_holder"
		liveWindow = time.Minute
	)
	reg, advance := renewedRoleClaim(t, role, holder)
	advance(liveWindow - time.Second)
	gone := func(string) bool { return false }

	// The renewal the sweep weighs, read off the claim as the sweep's own scan carries it.
	claim := storedRoleClaim(t, reg, role)
	if !reg.ClaimRenewedWithin(claim, liveWindow) {
		t.Fatalf("a claim renewed %s ago reads unrenewed within %s; want it renewed", liveWindow-time.Second, liveWindow)
	}

	sweep, err := reg.ReapRoleClaims(context.Background(), gone, 0, liveWindow)
	if err != nil || sweep.Reaped != 0 {
		t.Fatalf("the sweep freed %+v, %v; want none: the holder still renews its claim", sweep, err)
	}
	assertRoleHolder(t, reg, role, holder)
}

// The same claim once its holder has stopped answering: its renewal is as old as the live window,
// the holder's session record is gone, and both the release and a sweep free the role for the
// next claimant.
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
		claim := storedRoleClaim(t, reg, role)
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
	if _, err := reg.SetRoleWithPrevious(ctx, claim); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	return reg, func(since time.Duration) { elapsed.Store(int64(since)) }
}

// storedRoleClaim reads role's claim back from the bucket, with the revision the record stands at.
func storedRoleClaim(t *testing.T, reg *Registry, role string) RoleClaim {
	t.Helper()
	claim, err := readRoleClaim(reg, role)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func readRoleClaim(reg *Registry, role string) (RoleClaim, error) {
	claim, err := reg.RoleClaim(context.Background(), role)
	if err != nil {
		return RoleClaim{}, fmt.Errorf("read %s's claim: %w", role, err)
	}
	return claim, nil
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
// row a registration's write of that same record returns, with no registration time of its own,
// so the renewal is stamped on the registry's clock, which these cases move.
func renewRoleClaims(t *testing.T, reg *Registry, sessionID, instance string) (RoleRenewal, error) {
	t.Helper()
	return reg.RenewRoleClaims(context.Background(), RoleRenewalRequest{SessionID: sessionID, ClientInstanceID: instance, Record: registeredRow(t, reg, sessionID)})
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

// A matching fence proves the claim version preceded this session write, whatever either
// listener's clock reads. A later actual write is allowed to move both stamps backward.
func TestARenewalUsesItsFencedSessionWriteStampVerbatim(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-controller", "ses_causal_holder"
	reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
	claimed := storedRoleClaim(t, reg, role)
	row := registeredRow(t, reg, holder)
	for _, stamp := range []int64{claimed.ClaimedAt + 2000, claimed.ClaimedAt + 1000} {
		fences := reg.CaptureRenewalFences(holder, row)
		renewal, err := reg.RenewRoleClaims(testwait.Context(t), RoleRenewalRequest{
			SessionID: holder, ClientInstanceID: roleClaimInstance, Record: row, Fences: fences, RegisteredAt: stamp,
			Restamp: func(context.Context) (int64, bool, error) { return 0, false, errors.New("unexpected fallback") },
		})
		if err != nil || !slices.Equal(renewal.Renewed, []string{role}) {
			t.Fatalf("fenced renewal=%+v err=%v", renewal, err)
		}
		if renewed := storedRoleClaim(t, reg, role); renewed.RenewedAt != stamp || renewed.ClaimedAt != claimed.ClaimedAt {
			t.Fatalf("renewal=%+v, want the actual stamp %d and unchanged grant", renewed, stamp)
		}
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
			renewal, err := reg.RenewRoleClaims(context.Background(), RoleRenewalRequest{SessionID: tc.session, ClientInstanceID: tc.instance, Record: row})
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

// The explicit legacy nil-source mode keeps its single-pass, drop-on-CAS behavior.
// Production-source renewals instead restart the whole stage with a fresh session write.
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
	racing := raceFirstMarkWith(t, reg, func() {
		// A hard claim retries a conflict until it lands, so it lands under the renewal's read
		// and the renewal's own update meets the bucket's refusal, not one this hook invented.
		winning := RoleClaimRequest{SessionID: winner, MachineID: "example-host", ClientInstanceID: roleClaimSecondInstance, Role: role}
		if _, err := reg.SetRoleWithPrevious(context.Background(), winning); err != nil {
			t.Errorf("the claim that wins the race: %v", err)
		}
	})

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

	if _, err := reg.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}); err != nil {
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

// callbackRoleWrites keeps real NATS reads and conditional writes while letting a test replace
// an update's acknowledgement or place a real competing write immediately before it.
type callbackRoleWrites struct {
	natsgo.KeyValue
	update func(string, []byte, uint64) (uint64, error)
}

func (kv *callbackRoleWrites) Update(key string, data []byte, revision uint64) (uint64, error) {
	return kv.update(key, data, revision)
}

func TestAGrantKeepsItsStampWhereAnotherProcessRegisteredLast(t *testing.T) {
	t.Parallel()
	reg, _, at, _ := clockedColdRegistry(t)
	const role, holder = "other-process-stamp", "ses_other_process_stamp"
	stamp := at.UnixMilli()
	_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
		Refresh: func(context.Context) (int64, error) { return stamp, nil },
		LatestStamp: func(context.Context) (int64, string, bool, error) {
			return stamp + 1000, roleClaimSecondInstance, true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if claim := storedRoleClaim(t, reg, role); claim.ClaimedAt != stamp || claim.RenewedAt != stamp {
		t.Fatalf("another process's registration changed the grant: %+v", claim)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

func TestAGrantByAClaimantStatingNoProcessIsNeverRestamped(t *testing.T) {
	t.Parallel()
	reg, _, at, _ := clockedColdRegistry(t)
	const role, holder = "no-process-stamp", "ses_no_process_stamp"
	claimRoleAs(t, reg, holder, "example-host", role, "")
	stamp := at.Add(-time.Second).UnixMilli()
	_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role,
		Refresh:     func(context.Context) (int64, error) { return stamp, nil },
		LatestStamp: func(context.Context) (int64, string, bool, error) { return stamp + 1000, "", true, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if claim := storedRoleClaim(t, reg, role); claim.ClaimedAt != stamp || claim.RenewedAt != stamp || claim.ClientInstanceID != "" {
		t.Fatalf("a claimant naming no process was restamped: %+v", claim)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

func TestAClaimRefreshRunsAfterEachReadAndBeforeEveryWrite(t *testing.T) {
	t.Parallel()
	reg, raw, at, _ := clockedColdRegistry(t)
	const role, holder = "per-try-refresh", "ses_per_try_refresh"
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	first := storedRoleClaim(t, reg, role)
	var readRevision uint64
	hooks, refreshes, writes := 0, 0, 0
	swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
		return &callbackRoleWrites{KeyValue: legacy, update: func(key string, data []byte, revision uint64) (uint64, error) {
			writes++
			if hooks != writes || refreshes != writes || revision != readRevision {
				t.Errorf("write %d: hooks=%d refreshes=%d revision=%d, last read=%d", writes, hooks, refreshes, revision, readRevision)
			}
			if writes == 1 {
				current, err := raw.Get(key)
				if err != nil {
					return 0, err
				}
				if _, err := raw.Update(key, current.Value(), current.Revision()); err != nil {
					return 0, err
				}
			}
			return raw.Update(key, data, revision)
		}}
	}, nil)
	_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
		BeforeTry: func(_ context.Context, read RoleClaim) error {
			hooks++
			if read.Revision == 0 || (hooks == 1 && read.Revision != first.Revision) || (hooks > 1 && read.Revision <= first.Revision) {
				return fmt.Errorf("try %d read revision %d after %d", hooks, read.Revision, first.Revision)
			}
			readRevision = read.Revision
			return nil
		},
		Refresh: func(context.Context) (int64, error) {
			refreshes++
			if hooks != refreshes {
				return 0, fmt.Errorf("refresh %d ran before its BeforeTry (%d)", refreshes, hooks)
			}
			return at.UnixMilli() + int64(refreshes), nil
		},
	})
	if err != nil || hooks != 2 || refreshes != 2 || writes != 2 {
		t.Fatalf("claim err=%v hooks=%d refreshes=%d writes=%d, want two ordered tries", err, hooks, refreshes, writes)
	}
	claim := storedRoleClaim(t, reg, role)
	if claim.ClaimedAt != at.UnixMilli()+2 || claim.RenewedAt != claim.ClaimedAt {
		t.Fatalf("the second try reused its first stamp: %+v", claim)
	}
}

func TestAClaimRefreshFailureRollsBackItsTopic(t *testing.T) {
	t.Parallel()
	for _, stamp := range []int64{0, -1, 1} {
		t.Run(fmt.Sprintf("stamp %d", stamp), func(t *testing.T) {
			t.Parallel()
			reg, _, _, _ := clockedColdRegistry(t)
			const role, holder = "failed-refresh", "ses_failed_refresh"
			cause := errors.New("registration write failed")
			_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
				SessionID: holder, MachineID: "example-host", Role: role,
				Refresh: func(context.Context) (int64, error) {
					if stamp == 1 {
						return 0, cause
					}
					return stamp, nil
				},
			})
			var refreshErr *ClaimRefreshError
			if !errors.As(err, &refreshErr) || (stamp == 1 && !errors.Is(err, cause)) {
				t.Fatalf("pre-commit refresh error=%v, want typed refresh failure preserving its cause", err)
			}
			assertClaimFreed(t, reg, role)
			if row := registeredRow(t, reg, holder); slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
				t.Fatalf("the failed refresh left the claim's topic: %+v", row)
			}
		})
	}
}

func TestAGrantConfirmationLeavesALaterRoleWriterStanding(t *testing.T) {
	t.Parallel()
	reg, raw, at, _ := clockedColdRegistry(t)
	const role, holder = "later-confirmation-writer", "ses_later_confirmation"
	var winner RoleClaim
	_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
		Refresh: func(context.Context) (int64, error) { return at.UnixMilli(), nil },
		LatestStamp: func(context.Context) (int64, string, bool, error) {
			claim, err := readRoleClaim(reg, role)
			if err != nil {
				return 0, "", false, err
			}
			claim.RenewedAt = at.UnixMilli() + 3000
			claim.unknown = map[string]json.RawMessage{"future_key": json.RawMessage(`"later"`)}
			data, err := encodeRoleClaim(claim)
			if err != nil {
				return 0, "", false, err
			}
			claim.Revision, err = raw.Update(role, data, claim.Revision)
			winner = claim
			return at.UnixMilli() + 1000, roleClaimInstance, true, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if claim := storedRoleClaim(t, reg, role); !reflect.DeepEqual(claim, winner) {
		t.Fatalf("confirmation overwrote a later role write: got %+v want %+v", claim, winner)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

func TestAGrantConfirmationFailureKeepsTheCommittedClaimGuarded(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"reader error", "nonpositive", "write error", "missing", "bare record", "unwritten matching process"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			reg, _, at, _ := clockedColdRegistry(t)
			const role, holder = "confirmation-failure", "ses_confirmation_failure"
			cause := errors.New("confirmation failed")
			_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
				SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
				Refresh: func(context.Context) (int64, error) { return at.UnixMilli(), nil },
				LatestStamp: func(context.Context) (int64, string, bool, error) {
					switch scenario {
					case "reader error":
						return 0, "", false, cause
					case "nonpositive":
						return 0, roleClaimInstance, true, nil
					case "write error":
						// Install before confirmation, from the caller goroutine.
						counted := countRoleReads(t, reg)
						counted.failUpdates.Store(true)
					case "missing":
						return 0, "", false, nil
					case "bare record":
						return at.UnixMilli() + 1000, "", true, nil
					case "unwritten matching process":
						return at.UnixMilli() + 1000, roleClaimInstance, false, nil
					}
					return at.UnixMilli() + 1000, roleClaimInstance, true, nil
				},
			})
			if err != nil {
				t.Fatalf("a committed grant was failed: %v", err)
			}
			claim := storedRoleClaim(t, reg, role)
			if claim.HolderSessionID != holder || claim.RenewedAt != at.UnixMilli() || claim.ClaimedAt != at.UnixMilli() {
				t.Fatalf("confirmation failure changed the grant: %+v", claim)
			}
			_, failed := reg.RenewalFailedWithin(role, holder, time.Minute)
			wantFailure := scenario != "missing" && scenario != "bare record" && scenario != "unwritten matching process"
			if failed != wantFailure {
				t.Fatalf("confirmation %s recorded failure=%t, want %t", scenario, failed, wantFailure)
			}
			assertInterestTopicsForSession(t, reg, holder, contracts.RoleTopicPrefix+role)
		})
	}
}

func TestAClaimAnsweredByItsOwnProcesssStandingClaimIsStampedFromAFreshRefresh(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprintf("landed but error %t", landed), func(t *testing.T) {
			t.Parallel()
			const role, holder = "held-finalization", "ses_held_finalization"
			reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
			before := storedRoleClaim(t, reg, role)
			writes := 0
			swapRoleBucketHandle(t, reg, func(raw natsgo.KeyValue) *callbackRoleWrites {
				return &callbackRoleWrites{KeyValue: raw, update: func(key string, data []byte, revision uint64) (uint64, error) {
					writes++
					if writes == 1 {
						if landed {
							if _, err := raw.Update(key, data, revision); err != nil {
								return 0, err
							}
						}
						return 0, errClaimWriteFailed
					}
					return raw.Update(key, data, revision)
				}}
			}, nil)
			refreshes := 0
			var tries context.Context
			stamp := before.RenewedAt + 1000
			item, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
				SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
				Refresh: func(ctx context.Context) (int64, error) {
					refreshes++
					if refreshes == 1 {
						tries = ctx
					} else if ctx == tries {
						return 0, errors.New("finalization reused the tries context")
					}
					stamp++
					return stamp, nil
				},
			})
			if err != nil || item.SessionID != holder || refreshes != 2 {
				t.Fatalf("standing success item=%+v err=%v refreshes=%d, want success and a fresh finalization", item, err, refreshes)
			}
			claim := storedRoleClaim(t, reg, role)
			if claim.RenewedAt != stamp || claim.Revision <= before.Revision {
				t.Fatalf("standing success did not reconcile its renewal: %+v stamp=%d", claim, stamp)
			}
			if !landed && (claim.GrantID != before.GrantID || claim.ClaimedAt != before.ClaimedAt) {
				t.Fatalf("finalization rewrote the standing grant: before=%+v after=%+v", before, claim)
			}
			if landed && (claim.GrantID == before.GrantID || claim.ClaimedAt != stamp-1) {
				t.Fatalf("the unanswered landed grant lost its provenance: %+v", claim)
			}
			row := registeredRow(t, reg, holder)
			fences := reg.CaptureRenewalFences(holder, row)
			if fences.revisions[role] != claim.Revision {
				t.Fatalf("finalization left fence %d behind revision %d", fences.revisions[role], claim.Revision)
			}
			renewal, err := reg.RenewRoleClaims(testwait.Context(t), RoleRenewalRequest{SessionID: holder, ClientInstanceID: roleClaimInstance,
				Record: row, Fences: fences, RegisteredAt: stamp,
				Restamp: func(context.Context) (int64, bool, error) { return 0, false, errors.New("warm heartbeat restamped") }})
			if err != nil || !slices.Equal(renewal.Renewed, []string{role}) {
				t.Fatalf("warm heartbeat after finalization=%+v err=%v", renewal, err)
			}
		})
	}
}

func TestAHeldClaimsStampRetriesWhenAnOlderSourcedRenewalWinsItsWrite(t *testing.T) {
	t.Parallel()
	const role, holder = "held-older-source", "ses_held_older_source"
	reg, raw, at, _ := clockedColdRegistry(t)
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)
	writes := 0
	swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
		return &callbackRoleWrites{KeyValue: legacy, update: func(key string, data []byte, revision uint64) (uint64, error) {
			writes++
			if writes == 1 {
				return 0, errClaimWriteFailed
			}
			if writes == 2 {
				older := before
				older.RenewedAt = at.Add(time.Hour).UnixMilli()
				value, err := encodeRoleClaim(older)
				if err != nil {
					return 0, err
				}
				if _, err := raw.Update(key, value, revision); err != nil {
					return 0, err
				}
			}
			return raw.Update(key, data, revision)
		}}
	}, nil)
	refreshes := 0
	stamp := at.UnixMilli()
	_, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
		Refresh: func(context.Context) (int64, error) { refreshes++; stamp++; return stamp, nil },
	})
	if err != nil || refreshes != 3 || writes != 3 {
		t.Fatalf("held retry err=%v refreshes=%d writes=%d, want initial refresh and two whole stages", err, refreshes, writes)
	}
	claim := storedRoleClaim(t, reg, role)
	if claim.RenewedAt != stamp || claim.GrantID != before.GrantID || claim.ClaimedAt != before.ClaimedAt {
		t.Fatalf("held retry kept an older receipt or changed provenance: %+v, stamp=%d before=%+v", claim, stamp, before)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

func TestAHeldClaimThatCannotBeStampedIsAnswered200AndGuarded(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"three conflicts", "refresh error", "process changes", "handed back", "read error"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			reg, raw, at, _ := clockedColdRegistry(t)
			const role, holder = "held-uncertain", "ses_held_uncertain"
			claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
			writes, refreshes := 0, 0
			reader := &countedKeyValue{KeyValue: raw}
			swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
				return &callbackRoleWrites{KeyValue: reader, update: func(key string, data []byte, revision uint64) (uint64, error) {
					writes++
					if writes == 1 {
						return 0, errClaimWriteFailed
					}
					standing, err := raw.Get(key)
					if err != nil {
						return 0, err
					}
					value := standing.Value()
					if scenario == "process changes" || scenario == "handed back" {
						claim, err := DecodeRoleClaim(value)
						if err != nil {
							return 0, err
						}
						if scenario == "process changes" {
							claim.ClientInstanceID = roleClaimSecondInstance
						} else {
							claim.HandedBack = true
						}
						value, err = encodeRoleClaim(claim)
						if err != nil {
							return 0, err
						}
					}
					if _, err := raw.Update(key, value, standing.Revision()); err != nil {
						return 0, err
					}
					if scenario == "read error" {
						reader.failGets.Store(true)
					}
					return raw.Update(key, data, revision)
				}}
			}, nil)
			item, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
				SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
				Refresh: func(context.Context) (int64, error) {
					refreshes++
					if scenario == "refresh error" && refreshes > 1 {
						return 0, errClaimWriteFailed
					}
					return at.UnixMilli() + int64(refreshes), nil
				},
			})
			if err != nil || item.SessionID != holder {
				t.Fatalf("uncertain standing success item=%+v err=%v", item, err)
			}
			_, failed := reg.RenewalFailedWithin(role, holder, time.Minute)
			wantFailure := scenario != "process changes" && scenario != "handed back"
			if failed != wantFailure {
				t.Fatalf("held %s guarded=%t, want %t", scenario, failed, wantFailure)
			}
			if scenario == "three conflicts" && (refreshes != 4 || writes != 4) {
				t.Fatalf("held conflict bound refreshes=%d writes=%d, want one claim try and three stages", refreshes, writes)
			}
			assertInterestTopicsForSession(t, reg, holder, contracts.RoleTopicPrefix+role)
		})
	}
}

func TestALegacyClaimWithNoRefreshKeepsItsEarlySuccess(t *testing.T) {
	t.Parallel()
	reg, _, _, _ := clockedColdRegistry(t)
	const role, holder = "legacy-held-success", "ses_legacy_held"
	claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	before := storedRoleClaim(t, reg, role)
	writes := 0
	swapRoleBucketHandle(t, reg, func(raw natsgo.KeyValue) *callbackRoleWrites {
		return &callbackRoleWrites{KeyValue: raw, update: func(string, []byte, uint64) (uint64, error) {
			writes++
			return 0, errClaimWriteFailed
		}}
	}, nil)
	item, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: holder, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance,
	})
	if err != nil || item.SessionID != holder || writes != 1 {
		t.Fatalf("legacy early success item=%+v err=%v writes=%d", item, err, writes)
	}
	if claim := storedRoleClaim(t, reg, role); !reflect.DeepEqual(claim, before) {
		t.Fatalf("legacy early success rewrote its standing claim: before=%+v after=%+v", before, claim)
	}
	assertNoRenewalFailure(t, reg, role, holder)
}

func TestRenewalFencesCaptureWithoutIO(t *testing.T) {
	t.Parallel()
	const role, holder = "capture-fence", "ses_capture_fence"
	reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
	row := registeredRow(t, reg, holder)
	claim := storedRoleClaim(t, reg, role)
	roles := countRoleReads(t, reg)
	interests := countInterestReads(t, reg)
	roleReads, interestReads := roles.reads(), interests.reads()
	fences := reg.CaptureRenewalFences(holder, row)
	if !fences.watched || fences.epoch != reg.roleViewEpoch() || fences.revisions[role] != claim.Revision {
		t.Fatalf("captured fences=%+v, want epoch %d revision %d", fences, reg.roleViewEpoch(), claim.Revision)
	}
	if roles.reads() != roleReads || interests.reads() != interestReads {
		t.Fatalf("capture made bucket reads: roles %d->%d interests %d->%d", roleReads, roles.reads(), interestReads, interests.reads())
	}
}

func TestARenewalFallsBackWithoutAMatchingFence(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing fence", "changed revision", "changed epoch", "no watcher", "no eligible claim", "synthetic eviction"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			const role, holder = "renewal-fallback", "ses_renewal_fallback"
			reg, _ := renewableRoleClaim(t, role, holder, roleClaimInstance)
			row := registeredRow(t, reg, holder)
			before := storedRoleClaim(t, reg, role)
			fences := reg.CaptureRenewalFences(holder, row)
			switch scenario {
			case "missing fence":
				fences = RenewalFences{}
			case "changed revision":
				if _, err := renewRoleClaims(t, reg, holder, roleClaimInstance); err != nil {
					t.Fatal(err)
				}
			case "changed epoch":
				if err := reg.roleWatcher.Rewatch(testwait.Context(t), reg.roles().Conn()); err != nil {
					t.Fatal(err)
				}
			case "no watcher":
				// A separate cold registry shares the actual bucket but starts no role watcher.
				reg, _ = coldRegistry(t, reg.roles().Conn())
			case "synthetic eviction":
				reg.holdersMu.Lock()
				reg.roleHolders.Evict(reg.roleWatcher, fences.epoch, role, before.Revision+1)
				reg.holdersMu.Unlock()
				fences = reg.CaptureRenewalFences(holder, row)
			}
			instance := roleClaimInstance
			if scenario == "no eligible claim" {
				instance = roleClaimSecondInstance
			}
			calls := 0
			stamp := before.RenewedAt - 1000
			renewal, err := reg.RenewRoleClaims(testwait.Context(t), RoleRenewalRequest{
				SessionID: holder, ClientInstanceID: instance, Record: row, Fences: fences, RegisteredAt: before.RenewedAt + 1000,
				Restamp: func(context.Context) (int64, bool, error) { calls++; return stamp, true, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			claim := storedRoleClaim(t, reg, role)
			if scenario == "no eligible claim" {
				if calls != 0 || len(renewal.Renewed) != 0 || !reflect.DeepEqual(claim, before) {
					t.Fatalf("ineligible batch wrote: calls=%d renewal=%+v claim=%+v", calls, renewal, claim)
				}
				return
			}
			if calls != 1 || !slices.Equal(renewal.Renewed, []string{role}) || claim.RenewedAt != stamp {
				t.Fatalf("fallback calls=%d renewal=%+v claim=%+v, want actual fallback stamp %d", calls, renewal, claim, stamp)
			}
		})
	}
}

func TestARenewalRestartsAllClaimsAfterAConflict(t *testing.T) {
	t.Parallel()
	reg, raw, at, _ := clockedColdRegistry(t)
	const holder = "ses_batch_renewal"
	roles := []string{"batch-a", "batch-b"}
	for _, role := range roles {
		claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
	}
	before := make([]RoleClaim, len(roles))
	for i, role := range roles {
		claim := storedRoleClaim(t, reg, role)
		claim.unknown = map[string]json.RawMessage{"future_key": json.RawMessage(`{"kept":true}`)}
		data, err := encodeRoleClaim(claim)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Update(role, data, claim.Revision); err != nil {
			t.Fatal(err)
		}
		before[i] = storedRoleClaim(t, reg, role)
	}
	losses, stamps := 0, 0
	writes := map[string]int{}
	swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
		return &callbackRoleWrites{KeyValue: legacy, update: func(key string, data []byte, revision uint64) (uint64, error) {
			writes[key]++
			if key == roles[1] && losses < 2 {
				losses++
				standing, err := raw.Get(key)
				if err != nil {
					return 0, err
				}
				if _, err := raw.Update(key, standing.Value(), standing.Revision()); err != nil {
					return 0, err
				}
			}
			return raw.Update(key, data, revision)
		}}
	}, nil)
	stamp := at.UnixMilli()
	renewal, err := reg.RenewRoleClaims(testwait.Context(t), RoleRenewalRequest{
		SessionID: holder, ClientInstanceID: roleClaimInstance, Record: registeredRow(t, reg, holder),
		Restamp: func(context.Context) (int64, bool, error) { stamps++; stamp--; return stamp, true, nil },
	})
	if err != nil || !slices.Equal(renewal.Renewed, roles) || stamps != 3 {
		t.Fatalf("batch renewal=%+v err=%v restamps=%d, want both roles at stage three", renewal, err, stamps)
	}
	for i, role := range roles {
		claim := storedRoleClaim(t, reg, role)
		if claim.RenewedAt != stamp || writes[role] != 3 {
			t.Fatalf("%s ended at %d after %d writes, want stamp %d after three whole stages", role, claim.RenewedAt, writes[role], stamp)
		}
		want := before[i]
		want.Revision, want.RenewedAt = claim.Revision, stamp
		if !reflect.DeepEqual(claim, want) {
			t.Fatalf("%s's provenance changed: got %+v want %+v", role, claim, want)
		}
	}
}

func TestARenewalRecordsItsFinalStageFailures(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing registration", "restamp error", "nonpositive stamp", "three conflicts", "context ends", "read error", "later restamp fails"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			reg, raw, at, _ := clockedColdRegistry(t)
			const role, holder = "failed-stage", "ses_failed_stage"
			claimRoleAs(t, reg, holder, "example-host", role, roleClaimInstance)
			before := storedRoleClaim(t, reg, role)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			if scenario == "read error" {
				countRoleReads(t, reg).failGets.Store(true)
			}
			if scenario == "three conflicts" || scenario == "later restamp fails" {
				swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
					return &callbackRoleWrites{KeyValue: legacy, update: func(key string, data []byte, revision uint64) (uint64, error) {
						entry, err := raw.Get(key)
						if err != nil {
							return 0, err
						}
						if _, err := raw.Update(key, entry.Value(), entry.Revision()); err != nil {
							return 0, err
						}
						return raw.Update(key, data, revision)
					}}
				}, nil)
			}
			calls := 0
			renewal, err := reg.RenewRoleClaims(ctx, RoleRenewalRequest{
				SessionID: holder, ClientInstanceID: roleClaimInstance, Record: Interest{SessionID: holder, Topics: []string{contracts.RoleTopicPrefix + role}},
				Restamp: func(context.Context) (int64, bool, error) {
					calls++
					switch scenario {
					case "missing registration":
						return 0, false, nil
					case "restamp error":
						return 0, false, errClaimWriteFailed
					case "nonpositive stamp":
						return 0, true, nil
					case "context ends":
						cancel()
						return 0, false, ctx.Err()
					case "later restamp fails":
						if calls > 1 {
							return 0, false, errClaimWriteFailed
						}
					}
					return at.UnixMilli() + int64(calls), true, nil
				},
			})
			if err == nil || len(renewal.Renewed) != 0 || !strings.Contains(err.Error(), role) {
				t.Fatalf("failed stage renewal=%+v err=%v, want a role-specific failure and no Renewed membership", renewal, err)
			}
			if _, failed := reg.RenewalFailedWithin(role, holder, time.Minute); !failed {
				t.Fatal("a failed final stage left no grant-guard evidence")
			}
			if scenario == "three conflicts" && calls != 3 {
				t.Fatalf("made %d restamps, want three", calls)
			}
			if scenario != "read error" {
				if claim := storedRoleClaim(t, reg, role); claim.RenewedAt != before.RenewedAt {
					t.Fatalf("failed stage changed its claim's renewal: before=%+v after=%+v", before, claim)
				}
			}
		})
	}
}

func TestARenewalChecksEveryFenceBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	const holder, firstRole, secondRole = "ses_whole_fence_check", "fence-a", "fence-b"
	reg, _ := renewableRoleClaim(t, firstRole, holder, roleClaimInstance)
	claimRoleAs(t, reg, holder, "example-host", secondRole, roleClaimInstance)
	row := registeredRow(t, reg, holder)
	fences := reg.CaptureRenewalFences(holder, row)
	raw := reg.roles().Legacy()
	second := storedRoleClaim(t, reg, secondRole)
	data, err := encodeRoleClaim(second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Update(secondRole, data, second.Revision); err != nil {
		t.Fatal(err)
	}
	writes := 0
	swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *callbackRoleWrites {
		return &callbackRoleWrites{KeyValue: legacy, update: func(key string, data []byte, revision uint64) (uint64, error) {
			writes++
			return raw.Update(key, data, revision)
		}}
	}, nil)
	stamp := second.RenewedAt - 1000
	renewal, err := reg.RenewRoleClaims(testwait.Context(t), RoleRenewalRequest{
		SessionID: holder, ClientInstanceID: roleClaimInstance, Record: row, Fences: fences, RegisteredAt: stamp + 3000,
		Restamp: func(context.Context) (int64, bool, error) {
			if writes != 0 {
				return 0, false, fmt.Errorf("wrote %d roles before comparing the whole batch", writes)
			}
			return stamp, true, nil
		},
	})
	if err != nil || !slices.Equal(renewal.Renewed, []string{firstRole, secondRole}) {
		t.Fatalf("whole-fence renewal=%+v err=%v", renewal, err)
	}
	for _, role := range []string{firstRole, secondRole} {
		if claim := storedRoleClaim(t, reg, role); claim.RenewedAt != stamp {
			t.Fatalf("%s used the old receipt: %+v, want %d", role, claim, stamp)
		}
	}
}
