package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// epochBaseTime is the starting clock reading for holder-epoch store tests.
var epochBaseTime = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// testEpochClock is a thread-safe controllable clock for a Registry's stamps and its epochs alike:
// a cold registry's now, which its epoch clock follows, or WithClock and WithEpochClock. It can also
// notify a channel once Now has been read a given number of times, so tests prove a raise waited
// on a real timer before another goroutine moves the clock past E.
type testEpochClock struct {
	nowUnixNano atomic.Int64

	mu       sync.Mutex
	watching bool
	reads    int
	target   int
	reached  chan struct{}
}

func newTestEpochClock(start time.Time) *testEpochClock {
	c := &testEpochClock{}
	c.nowUnixNano.Store(start.UnixNano())
	return c
}

func (c *testEpochClock) Now() time.Time {
	t := time.Unix(0, c.nowUnixNano.Load()).UTC()
	c.mu.Lock()
	if c.watching {
		c.reads++
		if c.reads == c.target && c.reached != nil {
			close(c.reached)
		}
	}
	c.mu.Unlock()
	return t
}

func (c *testEpochClock) Set(at time.Time) {
	c.nowUnixNano.Store(at.UnixNano())
}

func (c *testEpochClock) Advance(d time.Duration) time.Time {
	return time.Unix(0, c.nowUnixNano.Add(int64(d))).UTC()
}

// armWait returns a channel that closes once Now() has been called target times after armWait.
func (c *testEpochClock) armWait(target int) <-chan struct{} {
	ch := make(chan struct{})
	c.mu.Lock()
	c.watching = true
	c.reads = 0
	c.target = target
	c.reached = ch
	c.mu.Unlock()
	return ch
}

// epochLedger tracks the revisions and epochs observed for a single role key and asserts that
// epochs never go down and never repeat across distinct holders or raises: each raised epoch must
// rise above the highest one seen, which already rules out a repeat.
type epochLedger struct {
	lastRev   uint64
	lastEpoch uint64
	maxEpoch  uint64
}

func newEpochLedger() *epochLedger {
	return &epochLedger{}
}

func (l *epochLedger) recordRaised(t *testing.T, step string, claim RoleClaim) {
	t.Helper()
	ep := claim.HolderEpoch()
	if ep == 0 {
		t.Fatalf("%s: epoch is 0 (claim %+v), want a positive epoch", step, claim)
	}
	if ep <= l.maxEpoch {
		t.Fatalf("%s: epoch %d did not rise above previous highest %d (claim %+v)", step, ep, l.maxEpoch, claim)
	}
	if claim.Revision == 0 {
		t.Fatalf("%s: revision is 0 (claim %+v), want a stored revision", step, claim)
	}
	l.lastEpoch = ep
	l.maxEpoch = ep
	l.lastRev = claim.Revision
}

func (l *epochLedger) recordSame(t *testing.T, step string, claim RoleClaim, wrote bool) {
	t.Helper()
	ep := claim.HolderEpoch()
	if ep != l.lastEpoch || ep == 0 {
		t.Fatalf("%s: epoch = %d, want unchanged %d (claim %+v)", step, ep, l.lastEpoch, claim)
	}
	if wrote && claim.Revision <= l.lastRev {
		t.Fatalf("%s: revision = %d, want past %d after a write", step, claim.Revision, l.lastRev)
	}
	if !wrote && claim.Revision < l.lastRev {
		t.Fatalf("%s: revision went backwards from %d to %d", step, l.lastRev, claim.Revision)
	}
	l.lastRev = claim.Revision
}

func (l *epochLedger) recordNoEpoch(t *testing.T, step string, claim RoleClaim) {
	t.Helper()
	if ep := claim.HolderEpoch(); ep != 0 {
		t.Fatalf("%s: epoch = %d, want 0 for a claim carrying none (claim %+v)", step, ep, claim)
	}
	l.lastEpoch = 0
	l.lastRev = claim.Revision
}

// splitEpochGrantID verifies grantID has the exact form <decimal, no leading zero>-<32 lower hex>
// and returns the epoch prefix and 32-char random id. It reads the form on its own rather than
// through parseEpochGrantID, so a fault in that parser does not pass its own grants.
func splitEpochGrantID(t *testing.T, grantID string) (uint64, string) {
	t.Helper()
	prefix, random, ok := strings.Cut(grantID, "-")
	if !ok || prefix == "" || prefix[0] == '0' {
		t.Fatalf("grant_id %q does not have <decimal, no leading zero>-<32 lower-case hex> form", grantID)
	}
	ep, err := strconv.ParseUint(prefix, 10, 64)
	if err != nil || ep == 0 {
		t.Fatalf("grant_id %q has invalid epoch prefix %q: %v", grantID, prefix, err)
	}
	if len(random) != 32 {
		t.Fatalf("grant_id %q random part %q has length %d, want 32", grantID, random, len(random))
	}
	for i := range len(random) {
		c := random[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Fatalf("grant_id %q random part %q is not lower-case hex", grantID, random)
		}
	}
	return ep, random
}

func epochRegistry(t *testing.T, start time.Time) (*natsgo.Conn, *Registry, *testEpochClock) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, clk := secondColdRegistry(t, conn, start)
	return conn, reg, clk
}

// secondColdRegistry attaches a second cold Registry with its own clock to the buckets already
// created on conn, standing in for a second listener serving the same NATS server. Its timer clock
// is coldRegistry's, which nothing moves, so no claim's cleanup window ends under the parallel
// tests' load.
func secondColdRegistry(t *testing.T, conn *natsgo.Conn, start time.Time) (*Registry, *testEpochClock) {
	t.Helper()
	reg, _ := coldRegistry(t, conn)
	clk := newTestEpochClock(start)
	reg.now = clk.Now
	return reg, clk
}

// claimWithEpoch invokes SetRoleWithPrevious with the 3-value contract and confirms the returned
// RoleClaim matches the record stored in the bucket.
func claimWithEpoch(t *testing.T, reg *Registry, req RoleClaimRequest) RoleClaim {
	t.Helper()
	_, claim, err := reg.SetRoleWithPrevious(context.Background(), req)
	if err != nil {
		t.Fatalf("SetRoleWithPrevious(%s, %s, %q): %v", req.Role, req.SessionID, req.ClientInstanceID, err)
	}
	stored := storedRoleClaim(t, reg, req.Role)
	if !reflect.DeepEqual(claim, stored) {
		t.Fatalf("SetRoleWithPrevious returned %+v, want stored claim %+v", claim, stored)
	}
	return claim
}

// putAsTheBase writes a fresh baseRoleClaim directly into the role bucket, the way the previous
// build (e6bc1bf8) grants a role when no claim stands yet.
func putAsTheBase(t *testing.T, reg *Registry, role string, claim baseRoleClaim) {
	t.Helper()
	data, err := json.Marshal(claim)
	if err != nil {
		t.Fatalf("marshal baseRoleClaim %+v: %v", claim, err)
	}
	if _, err := reg.roles().Legacy().Put(role, data); err != nil {
		t.Fatalf("put baseRoleClaim for %s: %v", role, err)
	}
}

var baseRoleClaimKeys = JSONKeys(reflect.TypeFor[baseRoleClaim]())

// writeAsKeepingBase writes role's claim the way a previous build that keeps claim fields it does
// not know writes it: decoding into baseRoleClaim while keeping unknown keys, applying change, and
// encoding back with those unknown keys intact, conditional on the read revision.
func writeAsKeepingBase(t *testing.T, reg *Registry, role string, change func(*baseRoleClaim)) {
	t.Helper()
	kv := reg.roles().Legacy()
	entry, err := kv.Get(role)
	if err != nil {
		t.Fatalf("keeping previous build's read of %s's claim: %v", role, err)
	}
	var claim baseRoleClaim
	unknown, err := DecodeKeeping(entry.Value(), &claim, baseRoleClaimKeys)
	if err != nil {
		t.Fatalf("keeping previous build decodes %s: %v", entry.Value(), err)
	}
	change(&claim)
	data, err := EncodeKeeping(claim, unknown)
	if err != nil {
		t.Fatalf("encode keeping previous build's claim %+v: %v", claim, err)
	}
	if _, err := kv.Update(role, data, entry.Revision()); err != nil {
		t.Fatalf("keeping previous build's write of %s's claim: %v", role, err)
	}
}

// TestARoleClaimsEpochIsReadFromItsGrantIDElseItsBoundField verifies RoleClaim.HolderEpoch,
// DecodeRoleClaim, BoundEpoch JSON encoding and sameGrant without starting NATS.
func TestARoleClaimsEpochIsReadFromItsGrantIDElseItsBoundField(t *testing.T) {
	t.Parallel()
	const (
		plainID = "0123456789abcdef0123456789abcdef"
		otherID = "fedcba9876543210fedcba9876543210"
	)

	rows := []struct {
		name           string
		raw            string
		wantEpoch      uint64
		wantBound      uint64
		wantBoundGrant string
		wantFloor      uint64
		wantGrant      string
		wantHold       string
	}{
		{
			name:      "a 32-character id",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "an empty id",
			raw:       `{"holder_session_id":"ses_a","claimed_at":1000}`,
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "",
			wantHold:  "ses_a",
		},
		{
			name:      "<epoch>-<id>",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000123-%s"}`, plainID),
			wantEpoch: 1764758400000123,
			wantBound: 0,
			wantGrant: "1764758400000123-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "a leading zero",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"0176475840000123-%s"}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "0176475840000123-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "a hyphen with no digits",
			raw:       fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"-%s"}`, plainID),
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "-" + plainID,
			wantHold:  "ses_a",
		},
		{
			name:      "upper-case hexadecimal in the id",
			raw:       `{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000123-0123456789ABCDEF0123456789abcdef"}`,
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "1764758400000123-0123456789ABCDEF0123456789abcdef",
			wantHold:  "ses_a",
		},
		{
			name:           "a bound field beside a plain id with matching holder_epoch_grant_id",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456,"holder_epoch_grant_id":%q}`, plainID, plainID),
			wantEpoch:      1764758400000456,
			wantBound:      1764758400000456,
			wantBoundGrant: plainID,
			wantFloor:      1764758400000456,
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside a plain id with holder_epoch_grant_id naming another grant",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456,"holder_epoch_grant_id":%q}`, plainID, otherID),
			wantEpoch:      0,
			wantBound:      1764758400000456,
			wantBoundGrant: otherID,
			wantFloor:      1764758400000456,
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside a plain id with holder_epoch_grant_id absent",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":%q,"holder_epoch":1764758400000456}`, plainID),
			wantEpoch:      0,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantFloor:      1764758400000456,
			wantGrant:      plainID,
			wantHold:       "ses_a",
		},
		{
			name:           "a bound field beside an empty id with holder_epoch_grant_id absent",
			raw:            `{"holder_session_id":"ses_a","claimed_at":1000,"holder_epoch":1764758400000456}`,
			wantEpoch:      1764758400000456,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantFloor:      1764758400000456,
			wantGrant:      "",
			wantHold:       "ses_a",
		},
		{
			name:           "both forms at once (the id wins)",
			raw:            fmt.Sprintf(`{"holder_session_id":"ses_a","claimed_at":1000,"grant_id":"1764758400000789-%s","holder_epoch":1764758400000456}`, plainID),
			wantEpoch:      1764758400000789,
			wantBound:      1764758400000456,
			wantBoundGrant: "",
			wantFloor:      1764758400000789,
			wantGrant:      "1764758400000789-" + plainID,
			wantHold:       "ses_a",
		},
		{
			name:      "a bare session id",
			raw:       "ses_bare_legacy",
			wantEpoch: 0,
			wantBound: 0,
			wantGrant: "",
			wantHold:  "ses_bare_legacy",
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			claim, err := DecodeRoleClaim([]byte(tc.raw))
			if err != nil {
				t.Fatalf("DecodeRoleClaim(%s): %v", tc.raw, err)
			}
			if claim.HolderSessionID != tc.wantHold {
				t.Fatalf("HolderSessionID = %q, want %q", claim.HolderSessionID, tc.wantHold)
			}
			if claim.GrantID != tc.wantGrant {
				t.Fatalf("GrantID = %q, want %q", claim.GrantID, tc.wantGrant)
			}
			if claim.BoundEpoch != tc.wantBound {
				t.Fatalf("BoundEpoch = %d, want %d", claim.BoundEpoch, tc.wantBound)
			}
			if claim.BoundGrantID != tc.wantBoundGrant {
				t.Fatalf("BoundGrantID = %q, want %q", claim.BoundGrantID, tc.wantBoundGrant)
			}
			if got := claim.HolderEpoch(); got != tc.wantEpoch {
				t.Fatalf("HolderEpoch() = %d, want %d (claim %+v)", got, tc.wantEpoch, claim)
			}
			wantFloor := tc.wantFloor
			if wantFloor == 0 {
				wantFloor = max(tc.wantEpoch, tc.wantBound)
			}
			if got := claim.epochFloor(); got != wantFloor {
				t.Fatalf("epochFloor() = %d, want %d (claim %+v)", got, wantFloor, claim)
			}
		})
	}

	// Additional exact-form rejections: zero epoch, upper-case hex, wrong random-id length.
	for _, bad := range []string{
		"0-" + plainID,
		"1764758400000123-" + strings.ToUpper(plainID),
		"1764758400000123-0123456789abcdef",
		"1764758400000123-" + plainID + "0",
	} {
		claim := RoleClaim{HolderSessionID: "ses_a", GrantID: bad}
		if got := claim.HolderEpoch(); got != 0 {
			t.Fatalf("HolderEpoch() for malformed grant_id %q = %d, want 0", bad, got)
		}
	}

	// BoundEpoch and BoundGrantID omit holder_epoch and holder_epoch_grant_id in JSON when zero
	// and emit them when set.
	noBound, err := json.Marshal(RoleClaim{HolderSessionID: "ses_a", ClaimedAt: 1000, GrantID: "1764758400000123-" + plainID})
	if err != nil {
		t.Fatalf("marshal without BoundEpoch: %v", err)
	}
	if strings.Contains(string(noBound), "holder_epoch") {
		t.Fatalf("marshaled claim without BoundEpoch contains holder_epoch: %s", noBound)
	}
	withBound, err := json.Marshal(RoleClaim{HolderSessionID: "ses_a", ClaimedAt: 1000, GrantID: plainID, BoundEpoch: 1764758400000456, BoundGrantID: plainID})
	if err != nil {
		t.Fatalf("marshal with BoundEpoch: %v", err)
	}
	if !strings.Contains(string(withBound), `"holder_epoch":1764758400000456`) || !strings.Contains(string(withBound), fmt.Sprintf(`"holder_epoch_grant_id":%q`, plainID)) {
		t.Fatalf("marshaled claim with BoundEpoch = %s, want holder_epoch and holder_epoch_grant_id fields", withBound)
	}

	// sameGrant compares the random id when both carry an epoch prefix.
	a := RoleClaim{GrantID: "1764758400000100-" + plainID, ClaimedAt: 1000}
	b := RoleClaim{GrantID: "1764758400000200-" + plainID, ClaimedAt: 1000}
	c := RoleClaim{GrantID: "1764758400000100-fedcba9876543210fedcba9876543210", ClaimedAt: 1000}
	if !b.sameGrant(a) {
		t.Fatalf("sameGrant(%q, %q) = false, want true when random id matches after adoption raise", b.GrantID, a.GrantID)
	}
	if c.sameGrant(a) {
		t.Fatalf("sameGrant(%q, %q) = true, want false when random ids differ", c.GrantID, a.GrantID)
	}
}

// TestARoleClaimsEpochRisesOnlyWhenItsHolderChanges verifies that a change of holder raises
// the epoch, while registrations, reads, hand-back marks and re-claims by the holding process
// keep it, and epochs never go down or repeat along the revisions of the key.
func TestARoleClaimsEpochRisesOnlyWhenItsHolderChanges(t *testing.T) {
	t.Parallel()
	const (
		role    = "legion-controller"
		holderA = "ses_epoch_holder_a"
		holderB = "ses_epoch_holder_b"
	)

	t.Run("a grant carries an epoch in grant_id", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		claim := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ep, _ := splitEpochGrantID(t, claim.GrantID)
		if want := uint64(clk.Now().UnixMicro()); ep != want || claim.HolderEpoch() != want {
			t.Fatalf("grant epoch = %d (HolderEpoch %d), want clock reading %d", ep, claim.HolderEpoch(), want)
		}
		if claim.BoundEpoch != 0 {
			t.Fatalf("grant wrote BoundEpoch = %d, want 0 (epoch lives in grant_id)", claim.BoundEpoch)
		}
		ledger.recordRaised(t, "grant", claim)

		// Soft refusal and revision-mismatch refusal both carry the standing claim's HolderEpoch.
		_, _, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
			SessionID:        holderB,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
			Soft:             true,
		})
		var held *ErrRoleHeld
		if !errors.As(err, &held) || held.Holder != holderA || held.HolderEpoch != claim.HolderEpoch() {
			t.Fatalf("soft claim refusal = %v, want *ErrRoleHeld naming %s at epoch %d", err, holderA, claim.HolderEpoch())
		}

		wrongRev := uint64(0)
		_, _, err = reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
			SessionID:        holderB,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
			IfClaimRevision:  &wrongRev,
		})
		var mismatch *ErrRoleClaimRevisionMismatch
		if !errors.As(err, &mismatch) || mismatch.Holder != holderA || mismatch.Actual != claim.Revision || mismatch.HolderEpoch != claim.HolderEpoch() {
			t.Fatalf("conditional claim refusal = %v, want *ErrRoleClaimRevisionMismatch naming %s at rev %d epoch %d",
				err, holderA, claim.Revision, claim.HolderEpoch())
		}
	})

	t.Run("20 registrations", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "initial grant", initial)

		for i := 1; i <= 20; i++ {
			clk.Advance(5 * time.Second)
			renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance)
			if err != nil || len(renewal.Renewed) != 1 {
				t.Fatalf("registration %d: renewed %+v, err %v; want %s renewed", i, renewal, err, role)
			}
			stood := storedRoleClaim(t, reg, role)
			if stood.GrantID != initial.GrantID || stood.BoundEpoch != 0 {
				t.Fatalf("registration %d: claim = %+v, want unchanged grant_id %q and BoundEpoch 0", i, stood, initial.GrantID)
			}
			ledger.recordSame(t, fmt.Sprintf("registration %d", i), stood, true)
		}
	})

	t.Run("20 reads", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "initial grant", initial)

		for i := 1; i <= 20; i++ {
			clk.Advance(time.Second)
			direct, err := reg.RoleClaim(context.Background(), role)
			if err != nil {
				t.Fatalf("direct read %d: %v", i, err)
			}
			if !reflect.DeepEqual(direct, initial) {
				t.Fatalf("direct read %d = %+v, want %+v", i, direct, initial)
			}
			ledger.recordSame(t, fmt.Sprintf("direct read %d", i), direct, false)

			leader, err := reg.RoleClaimFromLeader(context.Background(), role)
			if err != nil {
				t.Fatalf("leader read %d: %v", i, err)
			}
			if !reflect.DeepEqual(leader, initial) {
				t.Fatalf("leader read %d = %+v, want %+v", i, leader, initial)
			}
			ledger.recordSame(t, fmt.Sprintf("leader read %d", i), leader, false)
		}
	})

	t.Run("a hand-back mark", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "initial grant", initial)

		clk.Advance(10 * time.Second)
		if _, err := reg.Remove(context.Background(), holderA, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{}, nil); err != nil {
			t.Fatalf("hand-back mark: %v", err)
		}
		marked := storedRoleClaim(t, reg, role)
		if !marked.HandedBack || marked.GrantID != initial.GrantID || marked.BoundEpoch != 0 {
			t.Fatalf("after hand-back mark: %+v, want HandedBack=true, grant_id %q, BoundEpoch 0", marked, initial.GrantID)
		}
		ledger.recordSame(t, "hand-back mark", marked, true)
	})

	t.Run("the holding process claims again: same epoch, new id", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ep1, id1 := splitEpochGrantID(t, initial.GrantID)
		ledger.recordRaised(t, "initial grant", initial)

		clk.Advance(10 * time.Second)
		again := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ep2, id2 := splitEpochGrantID(t, again.GrantID)
		if ep2 != ep1 || id2 == id1 || again.BoundEpoch != 0 {
			t.Fatalf("re-claim by holding process wrote grant_id %q (bound %d), want same epoch %d with new random id (not %q)",
				again.GrantID, again.BoundEpoch, ep1, id1)
		}
		ledger.recordSame(t, "re-claim by holding process", again, true)
	})

	t.Run("another process of its session", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "first process grant", initial)

		clk.Advance(10 * time.Second)
		second := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		ep2, _ := splitEpochGrantID(t, second.GrantID)
		if want := uint64(clk.Now().UnixMicro()); ep2 != want || second.BoundEpoch != 0 {
			t.Fatalf("second process grant wrote epoch %d (bound %d), want %d", ep2, second.BoundEpoch, want)
		}
		ledger.recordRaised(t, "second process grant", second)
	})

	t.Run("another session", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "holderA grant", initial)

		// Clock is above E: grant takes the clock's reading without waiting.
		clk.Advance(10 * time.Second)
		taken := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderB,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		ep2, _ := splitEpochGrantID(t, taken.GrantID)
		if want := uint64(clk.Now().UnixMicro()); ep2 != want || taken.BoundEpoch != 0 {
			t.Fatalf("another session grant wrote epoch %d (bound %d), want clock reading %d", ep2, taken.BoundEpoch, want)
		}
		ledger.recordRaised(t, "holderB grant", taken)
	})

	t.Run("a claim that names no process, twice", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		_, first, err := reg.SetRole(holderA, "example-host", role, false)
		if err != nil {
			t.Fatalf("first processless SetRole: %v", err)
		}
		if stored := storedRoleClaim(t, reg, role); !reflect.DeepEqual(first, stored) {
			t.Fatalf("SetRole returned %+v, want stored %+v", first, stored)
		}
		ledger.recordRaised(t, "first processless grant", first)

		clk.Advance(time.Second)
		_, second, err := reg.SetRole(holderA, "example-host", role, false)
		if err != nil {
			t.Fatalf("second processless SetRole: %v", err)
		}
		if stored := storedRoleClaim(t, reg, role); !reflect.DeepEqual(second, stored) {
			t.Fatalf("second SetRole returned %+v, want stored %+v", second, stored)
		}
		ledger.recordRaised(t, "second processless grant", second)

		// Claiming with a process over a standing processless claim also raises.
		clk.Advance(time.Second)
		named := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "example-host",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "named claim over processless claim", named)
	})

	t.Run("an adoption", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID: holderA,
			MachineID: "example-host",
			Role:      role,
		})
		_, id1 := splitEpochGrantID(t, initial.GrantID)
		ledger.recordRaised(t, "processless grant", initial)

		clk.Advance(10 * time.Second)
		renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance)
		if err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("adoption renewal = %+v, %v; want %s adopted", renewal, err, role)
		}
		adopted := storedRoleClaim(t, reg, role)
		ep2, id2 := splitEpochGrantID(t, adopted.GrantID)
		if id2 != id1 {
			t.Fatalf("adoption changed random id from %q to %q", id1, id2)
		}
		if want := uint64(clk.Now().UnixMicro()); ep2 != want || adopted.BoundEpoch != 0 {
			t.Fatalf("adoption wrote epoch %d (bound %d), want %d in grant_id alone", ep2, adopted.BoundEpoch, want)
		}
		if adopted.ClientInstanceID != roleClaimInstance || adopted.ClaimedAt != initial.ClaimedAt {
			t.Fatalf("adopted claim = %+v, want process %q and ClaimedAt %d", adopted, roleClaimInstance, initial.ClaimedAt)
		}
		ledger.recordRaised(t, "adoption", adopted)
	})

	t.Run("an adoption whose wait outlasts its context", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		// Clock stays at epochBaseTime (equal to E), so adoption cannot raise before ctx ends.
		initial := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID: holderA,
			MachineID: "example-host",
			Role:      role,
		})
		ledger.recordRaised(t, "processless grant", initial)

		row := registeredRow(t, reg, holderA)
		// The renewal's context ends on a fake the row moves once the adoption waits on its clock
		// behind E, so the end of that context, and nothing the parallel tests' load does, ends it.
		budget := clocktest.New(epochBaseTime)
		ctx, cancel := budget.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		behindReads := clk.armWait(4)
		type renewed struct {
			renewal RoleRenewal
			err     error
		}
		done := make(chan renewed, 1)
		go func() {
			renewal, err := reg.RenewRoleClaims(ctx, holderA, roleClaimInstance, row, 0, nil, HolderStatement{})
			done <- renewed{renewal: renewal, err: err}
		}()
		select {
		case res := <-done:
			t.Fatalf("adoption finished before its context ended while the clock was at E: %+v, %v", res.renewal, res.err)
		case <-behindReads:
		case <-testwait.Context(t).Done():
			t.Fatal("timed out waiting for the adoption to wait on the clock behind E")
		}
		budget.Advance(60 * time.Millisecond)

		res := testwait.Receive(t, "adoption after its context ended", done)
		renewal, err := res.renewal, res.err
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("adoption with clock stuck at E answered %+v, %v; want the end of its context once its wait outlasted it", renewal, err)
		}
		if len(renewal.Renewed) != 0 {
			t.Fatalf("adoption renewed %v after wait outlasted context, want none", renewal.Renewed)
		}

		stood := storedRoleClaim(t, reg, role)
		if !reflect.DeepEqual(stood, initial) {
			t.Fatalf("after failed adoption wait, stored claim = %+v, want untouched %+v", stood, initial)
		}
		ledger.recordSame(t, "failed adoption wait", stood, false)

		if failure, ok := reg.RenewalFailedWithin(role, holderA, time.Minute); !ok || failure.Err == nil {
			t.Fatalf("RenewalFailedWithin(%s, %s) = (%+v, %t), want a recorded renewal failure", role, holderA, failure, ok)
		}
	})
}

// TestARoleClaimsEpochRisesPastAReleaseAndAReap verifies that release and reap markers carry
// Envoy-Holder-Epoch, that a raced grant retries over a marker and computes a new epoch above it,
// that a claim waits when the clock is at or below E (and rolls back on timeout), and that under
// a marker with no epoch header two clocks within the clock condition still rise monotonically.
func TestARoleClaimsEpochRisesPastAReleaseAndAReap(t *testing.T) {
	t.Parallel()
	const (
		role    = "legion-controller"
		holderA = "ses_release_epoch_a"
		holderB = "ses_release_epoch_b"
	)
	lane := contracts.RoleTopicPrefix + role

	for _, tc := range []struct {
		name string
		free func(t *testing.T, reg *Registry, clk *testEpochClock)
	}{
		{
			name: "release",
			free: func(t *testing.T, reg *Registry, _ *testEpochClock) {
				t.Helper()
				if _, err := reg.Remove(context.Background(), holderA, []string{lane}, releasedByItsProcess, nil); err != nil {
					t.Fatalf("release %s: %v", role, err)
				}
			},
		},
		{
			name: "reap",
			free: func(t *testing.T, reg *Registry, clk *testEpochClock) {
				t.Helper()
				clk.Advance(2 * time.Minute)
				sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, time.Minute)
				if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
					t.Fatalf("ReapRoleClaims = (%+v, %v), want {Reaped: 1}", sweep, err)
				}
			},
		},
	} {
		t.Run(tc.name+": the marker's header carries the deleted claim's epoch, and the next claim is above it", func(t *testing.T) {
			t.Parallel()
			conn, reg1, clk1 := epochRegistry(t, epochBaseTime)
			ledger := newEpochLedger()

			c1 := claimWithEpoch(t, reg1, RoleClaimRequest{
				SessionID:        holderA,
				MachineID:        "host-1",
				ClientInstanceID: roleClaimInstance,
				Role:             role,
			})
			e1 := c1.HolderEpoch()
			ledger.recordRaised(t, "grant before "+tc.name, c1)

			tc.free(t, reg1, clk1)
			assertClaimFreed(t, reg1, role)

			marker, err := reg1.roles().ReadFromLeader(context.Background(), role)
			if err != nil {
				t.Fatalf("ReadFromLeader(%s) after %s: %v", role, tc.name, err)
			}
			if marker.Kind != bus.LeaderMarker || marker.Revision <= c1.Revision {
				t.Fatalf("marker after %s = %+v, want LeaderMarker past rev %d", tc.name, marker, c1.Revision)
			}
			if got := marker.Header.Get(roleEpochHeader); got != strconv.FormatUint(e1, 10) {
				t.Fatalf("%s marker header %s = %q, want %d", tc.name, roleEpochHeader, got, e1)
			}

			// Start the next claim on a listener whose clock is still at e1; prove it reads the marker's
			// epoch and waits until the clock moves past e1.
			reg2, clk2 := secondColdRegistry(t, conn, epochBaseTime)
			waiting := clk2.armWait(4)
			type result struct {
				claim RoleClaim
				err   error
			}
			done := make(chan result, 1)
			go func() {
				_, cl, err := reg2.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
					SessionID:        holderB,
					MachineID:        "host-2",
					ClientInstanceID: roleClaimSecondInstance,
					Role:             role,
				})
				done <- result{claim: cl, err: err}
			}()

			select {
			case res := <-done:
				t.Fatalf("next claim finished before clock passed %s marker epoch %d: claim=%+v err=%v", tc.name, e1, res.claim, res.err)
			case <-waiting:
			case <-testwait.Context(t).Done():
				t.Fatalf("timed out waiting for next claim to enter clock wait over %s marker", tc.name)
			}

			nextAt := epochBaseTime.Add(25 * time.Microsecond)
			clk2.Set(nextAt)
			res := testwait.Receive(t, "next claim after "+tc.name, done)
			if res.err != nil {
				t.Fatalf("next claim after %s: %v", tc.name, res.err)
			}
			if want := uint64(nextAt.UnixMicro()); res.claim.HolderEpoch() != want {
				t.Fatalf("next claim epoch = %d, want %d (above %s marker %d)", res.claim.HolderEpoch(), want, tc.name, e1)
			}
			ledger.recordRaised(t, "grant after "+tc.name, res.claim)
		})
	}

	t.Run("a claim that read no message, raced by another listener's grant and release before its write: the write is refused, and the claim reads the marker and gives an epoch above it", func(t *testing.T) {
		t.Parallel()
		conn, reg1, clk1 := epochRegistry(t, epochBaseTime)
		reg2, clk2 := secondColdRegistry(t, conn, epochBaseTime.Add(5*time.Second))
		ledger := newEpochLedger()

		var (
			tries      atomic.Int32
			racedEpoch atomic.Uint64
			racedClaim RoleClaim
			racedErr   error
		)
		raced := make(chan (<-chan struct{}), 1)

		type result struct {
			claim RoleClaim
			err   error
		}
		done := make(chan result, 1)
		go func() {
			_, cl, err := reg1.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID:        holderA,
				MachineID:        "host-1",
				ClientInstanceID: roleClaimInstance,
				Role:             role,
				BeforeTry: func(_ context.Context, read RoleClaim) error {
					if tries.Add(1) == 1 {
						if read.Revision != 0 {
							t.Errorf("try 1 read revision %d, want 0 (no message)", read.Revision)
						}
						// Another listener grants at clk2 (5s ahead) and immediately releases,
						// leaving a delete marker carrying Envoy-Holder-Epoch above clk1.
						_, cOther, err := reg2.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
							SessionID:        holderB,
							MachineID:        "host-2",
							ClientInstanceID: roleClaimSecondInstance,
							Role:             role,
						})
						if err != nil {
							racedErr = err
							t.Errorf("raced listener grant: %v", err)
							closed := make(chan struct{})
							close(closed)
							raced <- closed
							return err
						}
						racedClaim = cOther
						racedEpoch.Store(cOther.HolderEpoch())
						if _, err := reg2.Remove(context.Background(), holderB, []string{lane}, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, nil); err != nil {
							t.Errorf("raced listener release: %v", err)
						}
						// Arm after try 1's hook so calls #2..#4 prove try 2 entered the clock wait
						// over the marker regardless of whether raise runs before or after BeforeTry.
						raced <- clk1.armWait(4)
					}
					return nil
				},
			})
			done <- result{claim: cl, err: err}
		}()

		waiting := testwait.Receive(t, "racing grant and release", raced)
		if racedErr != nil {
			t.Fatalf("raced listener grant failed: %v", racedErr)
		}
		select {
		case res := <-done:
			t.Fatalf("raced claim finished before clock passed marker epoch %d: claim=%+v err=%v", racedEpoch.Load(), res.claim, res.err)
		case <-waiting:
		case <-testwait.Context(t).Done():
			t.Fatal("timed out waiting for retried claim to wait on marker epoch")
		}

		above := clk2.Now().Add(100 * time.Microsecond)
		clk1.Set(above)

		res := testwait.Receive(t, "raced claim completion", done)
		if res.err != nil {
			t.Fatalf("raced claim failed: %v", res.err)
		}
		if got := tries.Load(); got < 2 {
			t.Fatalf("claim made %d tries, want at least 2 (first write refused, second over marker)", got)
		}
		if want := uint64(above.UnixMicro()); res.claim.HolderEpoch() != want {
			t.Fatalf("raced claim epoch = %d, want %d (above marker %d)", res.claim.HolderEpoch(), want, racedEpoch.Load())
		}
		ledger.recordRaised(t, "raced listener grant", racedClaim)
		ledger.recordRaised(t, "retried grant over marker", res.claim)
	})

	t.Run("a claim over a record whose epoch is ahead of the clock waits, and its epoch is the first reading above it", func(t *testing.T) {
		t.Parallel()
		aheadAt := epochBaseTime.Add(5 * time.Second)
		conn, reg1, _ := epochRegistry(t, aheadAt)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg1, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		e1 := c1.HolderEpoch()
		ledger.recordRaised(t, "ahead grant", c1)

		// Second listener starts 5s behind e1.
		reg2, clk2 := secondColdRegistry(t, conn, epochBaseTime)
		behindReads := clk2.armWait(4)

		type result struct {
			claim RoleClaim
			err   error
		}
		done := make(chan result, 1)
		go func() {
			_, cl, err := reg2.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID:        holderB,
				MachineID:        "host-2",
				ClientInstanceID: roleClaimSecondInstance,
				Role:             role,
			})
			done <- result{claim: cl, err: err}
		}()

		select {
		case res := <-done:
			t.Fatalf("claim finished while clock was behind E (%d): %+v, %v", e1, res.claim, res.err)
		case <-behindReads:
		case <-testwait.Context(t).Done():
			t.Fatal("timed out waiting for claim to poll behind clock")
		}

		// Move clock to exactly E: still not above E, so it must keep waiting.
		equalReads := clk2.armWait(3)
		clk2.Set(aheadAt)
		select {
		case res := <-done:
			t.Fatalf("claim finished while clock equaled E (%d): %+v, %v", e1, res.claim, res.err)
		case <-equalReads:
		case <-testwait.Context(t).Done():
			t.Fatal("timed out waiting for claim to keep waiting at clock == E")
		}

		// First reading strictly above E: claim takes exactly this reading.
		firstAbove := aheadAt.Add(7 * time.Microsecond)
		clk2.Set(firstAbove)

		res := testwait.Receive(t, "claim after clock passes E", done)
		if res.err != nil {
			t.Fatalf("claim after clock passes E: %v", res.err)
		}
		if want := uint64(firstAbove.UnixMicro()); res.claim.HolderEpoch() != want {
			t.Fatalf("claim epoch = %d, want first reading above E (%d)", res.claim.HolderEpoch(), want)
		}
		ledger.recordRaised(t, "grant after waiting for clock", res.claim)
	})

	t.Run("a claim whose wait outlasts its context writes nothing and rolls its topic back", func(t *testing.T) {
		t.Parallel()
		aheadAt := epochBaseTime.Add(5 * time.Second)
		conn, reg1, _ := epochRegistry(t, aheadAt)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg1, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "ahead grant", c1)

		reg2, clk2 := secondColdRegistry(t, conn, epochBaseTime)
		if _, err := reg2.Upsert(Interest{SessionID: holderB, MachineID: "host-2"}, []string{releaseKeptTopic}); err != nil {
			t.Fatalf("seed %s's interest: %v", holderB, err)
		}

		// The claim's budget ends on a fake the row moves once the claim waits on its clock behind E.
		// That context reports no deadline, so the rollback after it runs in claimCleanupWindow on
		// reg2's timer clock, which nothing moves (claimCleanupContext).
		budget := clocktest.New(epochBaseTime)
		ctx, cancel := budget.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		behindReads := clk2.armWait(4)
		done := make(chan error, 1)
		go func() {
			_, _, err := reg2.SetRoleWithPrevious(ctx, RoleClaimRequest{
				SessionID:        holderB,
				MachineID:        "host-2",
				ClientInstanceID: roleClaimSecondInstance,
				Role:             role,
			})
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("claim finished before its budget ended while the clock was behind E: %v", err)
		case <-behindReads:
		case <-testwait.Context(t).Done():
			t.Fatal("timed out waiting for claim to poll behind clock")
		}
		budget.Advance(1500 * time.Millisecond)

		err := testwait.Receive(t, "claim after its budget ended", done)
		if !errors.Is(err, ErrRoleEpochAheadOfClock) {
			t.Fatalf("timed-out wait error = %v, want ErrRoleEpochAheadOfClock", err)
		}
		if !errors.Is(err, ErrRoleClaimContended) {
			t.Fatalf("errors.Is must match ErrRoleEpochAheadOfClock (%v) to ErrRoleClaimContended", err)
		}

		stood := storedRoleClaim(t, reg2, role)
		if !reflect.DeepEqual(stood, c1) {
			t.Fatalf("after timed-out wait, stored claim = %+v, want untouched %+v", stood, c1)
		}
		ledger.recordSame(t, "after timed-out wait", stood, false)

		if holdsTopic(t, reg2, holderB, role) {
			t.Fatalf("refused claimant %s still holds role topic %s after rollback", holderB, lane)
		}
		assertInterestTopicsForSession(t, reg2, holderB, releaseKeptTopic)
	})

	t.Run("a previous build's delete (no header) and a purged marker: two listeners whose clocks differ by less than the time between the grants give a higher epoch from the clock alone", func(t *testing.T) {
		const (
			skew = 50 * time.Millisecond
			gap  = 200 * time.Millisecond
		)
		for _, kind := range []struct {
			name   string
			remove func(t *testing.T, reg *Registry, r string, rev uint64)
		}{
			{
				name: "previous build's delete (no header)",
				remove: func(t *testing.T, reg *Registry, r string, rev uint64) {
					t.Helper()
					if err := reg.roles().Delete(r, natsgo.LastRevision(rev)); err != nil {
						t.Fatalf("plain Delete(%s): %v", r, err)
					}
				},
			},
			{
				name: "purged marker",
				remove: func(t *testing.T, reg *Registry, r string, _ uint64) {
					t.Helper()
					if err := reg.roles().Purge(r); err != nil {
						t.Fatalf("Purge(%s): %v", r, err)
					}
				},
			},
		} {
			t.Run(kind.name, func(t *testing.T) {
				t.Parallel()
				conn, reg1, clk1 := epochRegistry(t, epochBaseTime)
				// reg2's clock trails reg1's by skew (< gap).
				reg2, clk2 := secondColdRegistry(t, conn, epochBaseTime.Add(-skew))
				ledger := newEpochLedger()

				c1 := claimWithEpoch(t, reg1, RoleClaimRequest{
					SessionID:        holderA,
					MachineID:        "host-1",
					ClientInstanceID: roleClaimInstance,
					Role:             role,
				})
				e1 := c1.HolderEpoch()
				ledger.recordRaised(t, "first listener grant", c1)

				kind.remove(t, reg1, role, c1.Revision)
				marker, err := reg1.roles().ReadFromLeader(context.Background(), role)
				if err != nil {
					t.Fatalf("ReadFromLeader(%s): %v", role, err)
				}
				if marker.Kind != bus.LeaderMarker || marker.Header.Get(roleEpochHeader) != "" {
					t.Fatalf("marker = %+v, want LeaderMarker carrying no %s header", marker, roleEpochHeader)
				}

				clk1.Advance(gap)
				clk2.Advance(gap)
				c2 := claimWithEpoch(t, reg2, RoleClaimRequest{
					SessionID:        holderB,
					MachineID:        "host-2",
					ClientInstanceID: roleClaimSecondInstance,
					Role:             role,
				})
				if want := uint64(epochBaseTime.Add(gap - skew).UnixMicro()); c2.HolderEpoch() != want || c2.HolderEpoch() <= e1 {
					t.Fatalf("second listener grant epoch = %d, want %d (> %d from clock alone)", c2.HolderEpoch(), want, e1)
				}
				ledger.recordRaised(t, "second listener grant", c2)
			})
		}
	})
}

// TestARoleClaimsEpochRisesPastARestoreAndANewRoleBucket verifies that RaiseHolderEpochs raises
// every restored standing claim above the highest pre-restore epoch, that reads and claims after
// the raise preserve and build on it, and that a newly created empty bucket gives epochs from
// the clock alone with no wait.
func TestARoleClaimsEpochRisesPastARestoreAndANewRoleBucket(t *testing.T) {
	t.Parallel()
	// recreateRoleBucket deletes envoy_roles and opens a fresh cold Registry (which recreates the
	// empty role bucket on conn) with clock clk.
	recreateRoleBucket := func(t *testing.T, conn *natsgo.Conn, clk *testEpochClock) *Registry {
		t.Helper()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
			t.Fatalf("DeleteKeyValue(%s): %v", bus.RoleClaimBucket, err)
		}
		reg, _ := coldRegistry(t, conn)
		reg.now = clk.Now
		return reg
	}

	t.Run("50 roles, records put back, raise operation, each epoch above the highest before, and each role's next claim above its raise", func(t *testing.T) {
		t.Parallel()
		const count = 50
		conn, reg, clk := epochRegistry(t, epochBaseTime)

		type snap struct {
			role     string
			raw      []byte
			randomID string
			holder   string
		}
		backups := make([]snap, count)
		ledgers := make(map[string]*epochLedger, count)

		// Initial grants: snapshot these as the earlier backup copy.
		for i := range count {
			role := fmt.Sprintf("restore-role-%02d", i)
			holder := fmt.Sprintf("ses_restore_a_%02d", i)
			clk.Advance(10 * time.Microsecond)
			cl := claimWithEpoch(t, reg, RoleClaimRequest{
				SessionID:        holder,
				MachineID:        "host-1",
				ClientInstanceID: roleClaimInstance,
				Role:             role,
			})
			_, randID := splitEpochGrantID(t, cl.GrantID)
			entry, err := reg.roles().Legacy().Get(role)
			if err != nil {
				t.Fatalf("snapshot %s: %v", role, err)
			}
			backups[i] = snap{role: role, raw: append([]byte(nil), entry.Value()...), randomID: randID, holder: holder}
			l := newEpochLedger()
			l.recordRaised(t, "initial grant "+role, cl)
			ledgers[role] = l
		}

		// Later grants before the restore raise every role further; track the highest epoch before restore.
		clk.Advance(time.Second)
		var highestBefore uint64
		for i := range count {
			role := backups[i].role
			clk.Advance(10 * time.Microsecond)
			cl := claimWithEpoch(t, reg, RoleClaimRequest{
				SessionID:        fmt.Sprintf("ses_restore_b_%02d", i),
				MachineID:        "host-1",
				ClientInstanceID: roleClaimSecondInstance,
				Role:             role,
			})
			ledgers[role].recordRaised(t, "pre-restore takeover "+role, cl)
			if ep := cl.HolderEpoch(); ep > highestBefore {
				highestBefore = ep
			}
		}

		// Restore: recreate the bucket and put the earlier backup records back, then advance clock
		// past the highest pre-restore epoch (the clock condition on a restore).
		clk.Advance(time.Second)
		restored := recreateRoleBucket(t, conn, clk)
		for _, b := range backups {
			if _, err := restored.roles().Legacy().Put(b.role, b.raw); err != nil {
				t.Fatalf("restore %s: %v", b.role, err)
			}
			before := storedRoleClaim(t, restored, b.role)
			if before.HolderEpoch() >= highestBefore {
				t.Fatalf("control: restored %s already has epoch %d >= %d before raise", b.role, before.HolderEpoch(), highestBefore)
			}
		}

		res, err := restored.RaiseHolderEpochs(context.Background())
		if err != nil {
			t.Fatalf("RaiseHolderEpochs: %v", err)
		}
		if want := (HolderEpochRaise{Raised: count}); !reflect.DeepEqual(res, want) {
			t.Fatalf("RaiseHolderEpochs = %+v, want %+v", res, want)
		}

		for _, b := range backups {
			after := storedRoleClaim(t, restored, b.role)
			if after.HolderSessionID != b.holder {
				t.Fatalf("raised %s holder = %q, want restored holder %q", b.role, after.HolderSessionID, b.holder)
			}
			ep, randID := splitEpochGrantID(t, after.GrantID)
			if randID != b.randomID || after.BoundEpoch != 0 {
				t.Fatalf("raised %s grant_id = %q (bound %d), want same random id %q and BoundEpoch 0",
					b.role, after.GrantID, after.BoundEpoch, b.randomID)
			}
			if ep <= highestBefore {
				t.Fatalf("raised %s epoch = %d, want strictly above highest before restore %d", b.role, ep, highestBefore)
			}
			ledgers[b.role].recordRaised(t, "raised "+b.role, after)

			clk.Advance(10 * time.Microsecond)
			claimed := claimWithEpoch(t, restored, RoleClaimRequest{
				SessionID:        "ses_after_" + b.role,
				MachineID:        "host-1",
				ClientInstanceID: roleClaimInstance,
				Role:             b.role,
			})
			ledgers[b.role].recordRaised(t, "claim after raise "+b.role, claimed)
		}
	})

	t.Run("a role read and claimed after the raise", func(t *testing.T) {
		t.Parallel()
		const role = "restore-read-claim"
		conn, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        "ses_before_a",
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "initial grant", c1)
		entry, err := reg.roles().Legacy().Get(role)
		if err != nil {
			t.Fatalf("snapshot %s: %v", role, err)
		}
		backup := append([]byte(nil), entry.Value()...)

		clk.Advance(time.Second)
		c2 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        "ses_before_b",
			MachineID:        "host-1",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		highestBefore := c2.HolderEpoch()
		ledger.recordRaised(t, "pre-restore takeover", c2)

		clk.Advance(time.Second)
		restored := recreateRoleBucket(t, conn, clk)
		if _, err := restored.roles().Legacy().Put(role, backup); err != nil {
			t.Fatalf("restore %s: %v", role, err)
		}

		res, err := restored.RaiseHolderEpochs(context.Background())
		if err != nil || !reflect.DeepEqual(res, HolderEpochRaise{Raised: 1}) {
			t.Fatalf("RaiseHolderEpochs = (%+v, %v), want {Raised: 1}", res, err)
		}

		direct, err := restored.RoleClaim(context.Background(), role)
		if err != nil {
			t.Fatalf("RoleClaim after raise: %v", err)
		}
		leader, err := restored.RoleClaimFromLeader(context.Background(), role)
		if err != nil {
			t.Fatalf("RoleClaimFromLeader after raise: %v", err)
		}
		if !reflect.DeepEqual(direct, leader) || direct.HolderEpoch() <= highestBefore {
			t.Fatalf("reads after raise: direct=%+v leader=%+v, want identical claim above %d", direct, leader, highestBefore)
		}
		ledger.recordRaised(t, "raised claim read", direct)

		clk.Advance(time.Millisecond)
		claimed := claimWithEpoch(t, restored, RoleClaimRequest{
			SessionID:        "ses_after_c",
			MachineID:        "host-1",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "claim after raise", claimed)
	})

	t.Run("the bucket made again empty, each claim above the highest before", func(t *testing.T) {
		t.Parallel()
		conn, reg, clk := epochRegistry(t, epochBaseTime)
		const count = 5
		roles := make([]string, count)
		ledgers := make(map[string]*epochLedger, count)
		var highestBefore uint64
		for i := range count {
			role := fmt.Sprintf("recreated-role-%02d", i)
			roles[i] = role
			clk.Advance(10 * time.Microsecond)
			cl := claimWithEpoch(t, reg, RoleClaimRequest{
				SessionID:        fmt.Sprintf("ses_old_%02d", i),
				MachineID:        "host-1",
				ClientInstanceID: roleClaimInstance,
				Role:             role,
			})
			l := newEpochLedger()
			l.recordRaised(t, "pre-recreate grant "+role, cl)
			ledgers[role] = l
			if ep := cl.HolderEpoch(); ep > highestBefore {
				highestBefore = ep
			}
		}

		// New empty bucket: clock stands fixed past highestBefore; E is 0 so each grant takes the
		// clock reading immediately with no wait.
		freshAt := clk.Advance(time.Second)
		fresh := recreateRoleBucket(t, conn, clk)
		for i, role := range roles {
			entry, err := fresh.roles().ReadFromLeader(context.Background(), role)
			if err != nil || entry.Kind != bus.LeaderAbsent || entry.Revision != 0 {
				t.Fatalf("fresh bucket ReadFromLeader(%s) = (%+v, %v), want LeaderAbsent at rev 0", role, entry, err)
			}
			cl := claimWithEpoch(t, fresh, RoleClaimRequest{
				SessionID:        fmt.Sprintf("ses_new_%02d", i),
				MachineID:        "host-1",
				ClientInstanceID: roleClaimSecondInstance,
				Role:             role,
			})
			if want := uint64(freshAt.UnixMicro()); cl.HolderEpoch() != want || cl.HolderEpoch() <= highestBefore {
				t.Fatalf("new bucket grant for %s gave epoch %d, want clock reading %d (> %d) with no wait",
					role, cl.HolderEpoch(), want, highestBefore)
			}
			ledgers[role].recordRaised(t, "new bucket grant "+role, cl)
		}
	})
}

// TestARoleClaimsEpochSurvivesThePreviousBuildsWrites exercises every interaction between this
// build and the previous build (e6bc1bf8, using writeAsTheBase and baseRoleClaim).
func TestARoleClaimsEpochSurvivesThePreviousBuildsWrites(t *testing.T) {
	t.Parallel()
	const (
		role    = "legion-controller"
		holderA = "ses_interop_a"
		holderB = "ses_interop_b"
		beat    = 20 * time.Second
	)

	t.Run("a claim this build granted keeps its epoch through the previous build's renewal and mark", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "head grant", c1)

		clk.Advance(beat)
		writeAsTheBase(t, reg, role, func(claim *baseRoleClaim) {
			claim.RenewedAt = clk.Now().UnixMilli()
		})
		c2 := storedRoleClaim(t, reg, role)
		if c2.GrantID != c1.GrantID || c2.RenewedAt != clk.Now().UnixMilli() {
			t.Fatalf("after previous build renewal: %+v, want grant_id %q and RenewedAt %d", c2, c1.GrantID, clk.Now().UnixMilli())
		}
		ledger.recordSame(t, "previous build renewal", c2, true)

		clk.Advance(beat)
		writeAsTheBase(t, reg, role, func(claim *baseRoleClaim) {
			claim.HandedBack = true
		})
		c3 := storedRoleClaim(t, reg, role)
		if !c3.HandedBack || c3.GrantID != c1.GrantID {
			t.Fatalf("after previous build mark: %+v, want HandedBack=true and grant_id %q", c3, c1.GrantID)
		}
		ledger.recordSame(t, "previous build mark", c3, true)
	})

	t.Run("a claim the previous build granted carries none, this build's renewal binds one and its next keeps it, the previous build's renewal drops it, this build's next renewal binds a higher one", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		registerSessionWithLane(t, reg, holderA, role)
		ledger := newEpochLedger()

		plainID := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Now().UnixMilli(),
			GrantID:          plainID,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		c1 := storedRoleClaim(t, reg, role)
		if c1.GrantID != plainID || c1.BoundEpoch != 0 {
			t.Fatalf("previous build grant = %+v, want plain grant_id %q and BoundEpoch 0", c1, plainID)
		}
		ledger.recordNoEpoch(t, "previous build grant", c1)

		t1 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("this build's binding renewal: %+v, %v", renewal, err)
		}
		c2 := storedRoleClaim(t, reg, role)
		if c2.GrantID != plainID || c2.BoundEpoch != uint64(t1.UnixMicro()) {
			t.Fatalf("after binding renewal: %+v, want unchanged grant_id %q and BoundEpoch %d", c2, plainID, t1.UnixMicro())
		}
		ledger.recordRaised(t, "this build binds epoch", c2)

		// This build's next renewal of the same claim keeps the epoch it bound: a renewal raises
		// none, and a bound epoch is this grant's.
		clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("this build's next renewal: %+v, %v", renewal, err)
		}
		kept := storedRoleClaim(t, reg, role)
		if kept.GrantID != plainID || kept.BoundEpoch != c2.BoundEpoch {
			t.Fatalf("after this build's next renewal: %+v, want grant_id %q and the bound epoch %d kept", kept, plainID, c2.BoundEpoch)
		}
		ledger.recordSame(t, "this build's next renewal keeps the bound epoch", kept, true)

		t2 := clk.Advance(beat)
		writeAsTheBase(t, reg, role, func(claim *baseRoleClaim) {
			claim.RenewedAt = t2.UnixMilli()
		})
		c3 := storedRoleClaim(t, reg, role)
		if c3.GrantID != plainID || c3.BoundEpoch != 0 {
			t.Fatalf("after previous build renewal: %+v, want grant_id %q and dropped BoundEpoch 0", c3, plainID)
		}
		ledger.recordNoEpoch(t, "previous build drops bound epoch", c3)

		t3 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("this build's second binding renewal: %+v, %v", renewal, err)
		}
		c4 := storedRoleClaim(t, reg, role)
		if c4.GrantID != plainID || c4.BoundEpoch != uint64(t3.UnixMicro()) {
			t.Fatalf("after second binding renewal: %+v, want grant_id %q and BoundEpoch %d", c4, plainID, t3.UnixMicro())
		}
		ledger.recordRaised(t, "this build binds higher epoch", c4)
	})

	t.Run("the previous build's grant to the same holder", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "head grant", c1)

		// Previous build grants the same holder a fresh record with a plain 32-hex id.
		t1 := clk.Advance(beat)
		plainID := id.New()
		writeAsTheBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderA,
				ClaimedAt:        t1.UnixMilli(),
				GrantID:          plainID,
				ClientInstanceID: roleClaimInstance,
				RenewedAt:        t1.UnixMilli(),
			}
		})
		c2 := storedRoleClaim(t, reg, role)
		if c2.GrantID != plainID {
			t.Fatalf("previous build grant = %+v, want plain grant_id %q", c2, plainID)
		}
		ledger.recordNoEpoch(t, "previous build grant to same holder", c2)

		// This build's next renewal binds a higher epoch than c1's.
		t2 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("binding renewal after previous build grant: %+v, %v", renewal, err)
		}
		c3 := storedRoleClaim(t, reg, role)
		if c3.GrantID != plainID || c3.BoundEpoch != uint64(t2.UnixMicro()) {
			t.Fatalf("after binding renewal: %+v, want grant_id %q and BoundEpoch %d", c3, plainID, t2.UnixMicro())
		}
		ledger.recordRaised(t, "renewal binds higher epoch", c3)
	})

	t.Run("the previous build's delete, then this build's claim", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "head grant", c1)

		// Previous build deletes with today's Delete (no Envoy-Holder-Epoch header).
		if err := reg.roles().Delete(role, natsgo.LastRevision(c1.Revision)); err != nil {
			t.Fatalf("previous build delete: %v", err)
		}
		marker, err := reg.roles().ReadFromLeader(context.Background(), role)
		if err != nil || marker.Kind != bus.LeaderMarker || marker.Header.Get(roleEpochHeader) != "" {
			t.Fatalf("marker after previous build delete = (%+v, %v), want LeaderMarker without %s", marker, err, roleEpochHeader)
		}

		t1 := clk.Advance(10 * time.Millisecond)
		c2 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderB,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		if want := uint64(t1.UnixMicro()); c2.HolderEpoch() != want {
			t.Fatalf("this build's claim after previous build delete gave epoch %d, want %d", c2.HolderEpoch(), want)
		}
		ledger.recordRaised(t, "head claim after previous build delete", c2)
	})

	t.Run("the previous build's adoption of a processless claim this build granted keeps the epoch", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		ledger := newEpochLedger()

		c1 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID: holderA,
			MachineID: "host-1",
			Role:      role,
		})
		ledger.recordRaised(t, "head processless grant", c1)

		// Rollout gap a: the previous build adopts by writing ClientInstanceID and keeping GrantID verbatim.
		t1 := clk.Advance(beat)
		writeAsTheBase(t, reg, role, func(claim *baseRoleClaim) {
			claim.ClientInstanceID = roleClaimInstance
			claim.RenewedAt = t1.UnixMilli()
		})
		c2 := storedRoleClaim(t, reg, role)
		if c2.ClientInstanceID != roleClaimInstance || c2.GrantID != c1.GrantID {
			t.Fatalf("after previous build adoption: %+v, want process %q and preserved grant_id %q", c2, roleClaimInstance, c1.GrantID)
		}
		ledger.recordSame(t, "previous build adoption keeps epoch", c2, true)
	})

	t.Run("this build's claim by the standing holder over a claim the previous build granted gets a raise", func(t *testing.T) {
		t.Parallel()
		_, reg, clk := epochRegistry(t, epochBaseTime)
		registerSessionWithLane(t, reg, holderA, role)
		ledger := newEpochLedger()

		plainID := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Now().UnixMilli(),
			GrantID:          plainID,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		c1 := storedRoleClaim(t, reg, role)
		ledger.recordNoEpoch(t, "previous build grant", c1)

		t1 := clk.Advance(beat)
		c2 := claimWithEpoch(t, reg, RoleClaimRequest{
			SessionID:        holderA,
			MachineID:        "host-1",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ep, randID := splitEpochGrantID(t, c2.GrantID)
		if ep != uint64(t1.UnixMicro()) || randID == plainID || c2.BoundEpoch != 0 {
			t.Fatalf("claim by standing holder over epochless record wrote %+v, want raised epoch %d in grant_id and BoundEpoch 0",
				c2, t1.UnixMicro())
		}
		ledger.recordRaised(t, "standing holder claim over previous build grant", c2)
	})

	t.Run("a previous build that keeps unknown keys keeps a bound epoch on renewal, does not repeat it on a new grant, and the next renewal rises above it", func(t *testing.T) {
		t.Parallel()
		conn, reg, clk := epochRegistry(t, epochBaseTime)
		registerSessionWithLane(t, reg, holderA, role)
		registerSessionWithLane(t, reg, holderB, role)
		ledger := newEpochLedger()

		plainID1 := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Now().UnixMilli(),
			GrantID:          plainID1,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		c1 := storedRoleClaim(t, reg, role)
		ledger.recordNoEpoch(t, "keeping build initial grant", c1)

		// This build renews holderA's claim, binding epoch E to plainID1.
		t1 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("this build's binding renewal: %+v, %v", renewal, err)
		}
		c2 := storedRoleClaim(t, reg, role)
		boundE := uint64(t1.UnixMicro())
		if c2.GrantID != plainID1 || c2.BoundEpoch != boundE || c2.BoundGrantID != plainID1 {
			t.Fatalf("after binding renewal: %+v, want grant_id %q, BoundEpoch %d and BoundGrantID %q", c2, plainID1, boundE, plainID1)
		}
		ledger.recordRaised(t, "this build binds epoch E", c2)

		// The keeping build renews holderA's claim (same grant_id, unknown keys kept):
		// this build reads E unchanged.
		t2 := clk.Advance(beat)
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			claim.RenewedAt = t2.UnixMilli()
		})
		c3 := storedRoleClaim(t, reg, role)
		if c3.GrantID != plainID1 || c3.RenewedAt != t2.UnixMilli() {
			t.Fatalf("after keeping build renewal: %+v, want grant_id %q and RenewedAt %d", c3, plainID1, t2.UnixMilli())
		}
		ledger.recordSame(t, "keeping build renewal preserves epoch E", c3, true)

		// The keeping build grants the role to holderB with a new plain grant_id,
		// carrying the unknown keys (holder_epoch and holder_epoch_grant_id) over.
		t3 := clk.Advance(beat)
		plainID2 := id.New()
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderB,
				ClaimedAt:        t3.UnixMilli(),
				GrantID:          plainID2,
				ClientInstanceID: roleClaimSecondInstance,
				RenewedAt:        t3.UnixMilli(),
			}
		})
		c4 := storedRoleClaim(t, reg, role)
		if c4.HolderSessionID != holderB || c4.GrantID != plainID2 || c4.BoundEpoch != boundE || c4.BoundGrantID != plainID1 {
			t.Fatalf("after keeping build grant to holderB: %+v, want holder %s, grant_id %q, copied BoundEpoch %d and BoundGrantID %q",
				c4, holderB, plainID2, boundE, plainID1)
		}
		ledger.recordNoEpoch(t, "keeping build grant to another session", c4)

		// This build's next renewal of holderB must bind an epoch strictly above E even
		// when the renewing listener's clock starts behind E (proving the floor counts
		// the copied holder_epoch, not only HolderEpoch() which is 0).
		reg2, clk2 := secondColdRegistry(t, conn, t1.Add(-5*time.Millisecond))
		waiting := clk2.armWait(4)
		type renewRes struct {
			res RoleRenewal
			err error
		}
		done := make(chan renewRes, 1)
		go func() {
			res, err := renewRoleClaims(t, reg2, holderB, roleClaimSecondInstance)
			done <- renewRes{res, err}
		}()
		select {
		case <-waiting:
		case res := <-done:
			t.Fatalf("renewal finished without waiting for clock to pass copied floor %d: %+v, %v", boundE, res.res, res.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("timed out waiting for renewal to poll clock behind copied floor %d", boundE)
		}
		afterE := t1.Add(time.Microsecond)
		clk2.Set(afterE)
		res := testwait.Receive(t, "renewal after clock moved past copied floor", done)
		if res.err != nil || len(res.res.Renewed) != 1 {
			t.Fatalf("renewal after clock passed copied floor: %+v, %v", res.res, res.err)
		}
		c5 := storedRoleClaim(t, reg, role)
		if c5.GrantID != plainID2 || c5.BoundEpoch != uint64(afterE.UnixMicro()) || c5.BoundGrantID != plainID2 {
			t.Fatalf("after binding renewal of holderB: %+v, want grant_id %q, BoundEpoch %d and BoundGrantID %q", c5, plainID2, afterE.UnixMicro(), plainID2)
		}
		ledger.recordRaised(t, "this build binds epoch above E to holderB", c5)
	})

	t.Run("a grant and a restore raise over a claim carrying a copied holder_epoch rise above it", func(t *testing.T) {
		t.Parallel()
		conn, reg, clk := epochRegistry(t, epochBaseTime)
		registerSessionWithLane(t, reg, holderA, role)

		plainID1 := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Now().UnixMilli(),
			GrantID:          plainID1,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		t1 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("binding renewal: %+v, %v", renewal, err)
		}
		boundE := uint64(t1.UnixMicro())

		// Keeping build grants over the bound claim, copying holder_epoch E onto plainID2.
		plainID2 := id.New()
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderB,
				ClaimedAt:        clk.Advance(beat).UnixMilli(),
				GrantID:          plainID2,
				ClientInstanceID: roleClaimSecondInstance,
				RenewedAt:        clk.Now().UnixMilli(),
			}
		})

		// RaiseHolderEpochs on a registry whose clock is behind E must wait past E.
		raiser, raiseClk := secondColdRegistry(t, conn, t1.Add(-5*time.Millisecond))
		raiseWaiting := raiseClk.armWait(4)
		raiseDone := make(chan struct {
			res HolderEpochRaise
			err error
		}, 1)
		go func() {
			res, err := raiser.RaiseHolderEpochs(context.Background())
			raiseDone <- struct {
				res HolderEpochRaise
				err error
			}{res, err}
		}()
		select {
		case <-raiseWaiting:
		case got := <-raiseDone:
			t.Fatalf("RaiseHolderEpochs finished without waiting past copied floor %d: %+v, %v", boundE, got.res, got.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("timed out waiting for RaiseHolderEpochs to poll clock behind %d", boundE)
		}
		raisedAt := t1.Add(time.Microsecond)
		raiseClk.Set(raisedAt)
		raise := testwait.Receive(t, "RaiseHolderEpochs after clock passed copied floor", raiseDone)
		if raise.err != nil || !reflect.DeepEqual(raise.res, HolderEpochRaise{Raised: 1}) {
			t.Fatalf("RaiseHolderEpochs = (%+v, %v), want {Raised: 1}", raise.res, raise.err)
		}
		raised := storedRoleClaim(t, reg, role)
		raisedE := uint64(raisedAt.UnixMicro())
		if raised.HolderEpoch() != raisedE || raised.GrantID != plainID2 || raised.BoundGrantID != plainID2 {
			t.Fatalf("after RaiseHolderEpochs: %+v, want HolderEpoch %d and BoundGrantID %q on grant_id %q", raised, raisedE, plainID2, plainID2)
		}

		// Keeping build grants again onto plainID3, copying raisedE onto a new grant.
		plainID3 := id.New()
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderA,
				ClaimedAt:        clk.Advance(beat).UnixMilli(),
				GrantID:          plainID3,
				ClientInstanceID: roleClaimInstance,
				RenewedAt:        clk.Now().UnixMilli(),
			}
		})
		if stood := storedRoleClaim(t, reg, role); stood.HolderEpoch() != 0 || stood.BoundEpoch != raisedE {
			t.Fatalf("after second keeping grant: %+v, want HolderEpoch 0 and copied BoundEpoch %d", stood, raisedE)
		}

		// A grant by this build on a registry whose clock is behind raisedE must wait past raisedE.
		granter, grantClk := secondColdRegistry(t, conn, raisedAt.Add(-5*time.Millisecond))
		grantWaiting := grantClk.armWait(4)
		grantDone := make(chan struct {
			claim RoleClaim
			err   error
		}, 1)
		go func() {
			_, cl, err := granter.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID:        holderB,
				MachineID:        "host-2",
				ClientInstanceID: roleClaimSecondInstance,
				Role:             role,
			})
			grantDone <- struct {
				claim RoleClaim
				err   error
			}{cl, err}
		}()
		select {
		case <-grantWaiting:
		case got := <-grantDone:
			t.Fatalf("SetRoleWithPrevious finished without waiting past copied floor %d: %+v, %v", raisedE, got.claim, got.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("timed out waiting for SetRoleWithPrevious to poll clock behind %d", raisedE)
		}
		grantAt := raisedAt.Add(time.Microsecond)
		grantClk.Set(grantAt)
		grant := testwait.Receive(t, "SetRoleWithPrevious after clock passed raised floor", grantDone)
		if grant.err != nil {
			t.Fatalf("SetRoleWithPrevious: %v", grant.err)
		}
		if grant.claim.HolderEpoch() != uint64(grantAt.UnixMicro()) || grant.claim.BoundEpoch != 0 || grant.claim.BoundGrantID != "" {
			t.Fatalf("SetRoleWithPrevious wrote %+v, want epoch %d in grant_id with BoundEpoch 0 and BoundGrantID empty", grant.claim, grantAt.UnixMicro())
		}
	})

	t.Run("this build's release and reap of a keeping build's grant keep the copied holder_epoch on the delete marker so the next grant rises above it", func(t *testing.T) {
		t.Parallel()
		conn, reg, clk := epochRegistry(t, epochBaseTime)
		registerSessionWithLane(t, reg, holderA, role)
		registerSessionWithLane(t, reg, holderB, role)

		plainID1 := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Now().UnixMilli(),
			GrantID:          plainID1,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		t1 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("binding renewal: %+v, %v", renewal, err)
		}
		boundE := uint64(t1.UnixMicro())

		// Keeping build grants over the bound claim to holderB with a new plain grant_id,
		// copying holder_epoch E and holder_epoch_grant_id plainID1 over.
		plainID2 := id.New()
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderB,
				ClaimedAt:        clk.Advance(beat).UnixMilli(),
				GrantID:          plainID2,
				ClientInstanceID: roleClaimSecondInstance,
				RenewedAt:        clk.Now().UnixMilli(),
			}
		})
		if stood := storedRoleClaim(t, reg, role); stood.HolderEpoch() != 0 || stood.BoundEpoch != boundE {
			t.Fatalf("after keeping grant: %+v, want HolderEpoch 0 and copied BoundEpoch %d", stood, boundE)
		}

		// This build's release of holderB's claim must leave Envoy-Holder-Epoch == E on the marker.
		if _, err := reg.Remove(context.Background(), holderB, []string{contracts.RoleTopicPrefix + role}, RoleReleaseAuthority{ClientInstanceID: roleClaimSecondInstance}, nil); err != nil {
			t.Fatalf("release holderB's claim: %v", err)
		}
		marker, err := reg.roles().ReadFromLeader(context.Background(), role)
		if err != nil || marker.Kind != bus.LeaderMarker || marker.Header.Get(roleEpochHeader) != strconv.FormatUint(boundE, 10) {
			t.Fatalf("marker after release = (%+v, %v), want LeaderMarker with %s=%d", marker, err, roleEpochHeader, boundE)
		}

		// The next grant on a registry whose clock is behind E must wait past E and rise above E.
		granter, grantClk := secondColdRegistry(t, conn, t1.Add(-5*time.Millisecond))
		waiting := grantClk.armWait(4)
		done := make(chan struct {
			claim RoleClaim
			err   error
		}, 1)
		go func() {
			_, cl, err := granter.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
				SessionID:        holderA,
				MachineID:        "host-2",
				ClientInstanceID: roleClaimInstance,
				Role:             role,
			})
			done <- struct {
				claim RoleClaim
				err   error
			}{cl, err}
		}()
		select {
		case <-waiting:
		case got := <-done:
			t.Fatalf("grant after release finished without waiting past marker floor %d: %+v, %v", boundE, got.claim, got.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("timed out waiting for grant to poll clock behind marker floor %d", boundE)
		}
		afterE := t1.Add(time.Microsecond)
		grantClk.Set(afterE)
		got := testwait.Receive(t, "grant after release past marker floor", done)
		if got.err != nil {
			t.Fatalf("grant after release: %v", got.err)
		}
		if got.claim.HolderEpoch() != uint64(afterE.UnixMicro()) {
			t.Fatalf("grant after release wrote epoch %d, want %d (> %d)", got.claim.HolderEpoch(), afterE.UnixMicro(), boundE)
		}

		// Also verify the reaper's releaseReadExpiredRoleClaim preserves a copied holder_epoch on its marker.
		plainID3 := id.New()
		putAsTheBase(t, reg, role, baseRoleClaim{
			HolderSessionID:  holderA,
			ClaimedAt:        clk.Advance(beat).UnixMilli(),
			GrantID:          plainID3,
			ClientInstanceID: roleClaimInstance,
			RenewedAt:        clk.Now().UnixMilli(),
		})
		t2 := clk.Advance(beat)
		if renewal, err := renewRoleClaims(t, reg, holderA, roleClaimInstance); err != nil || len(renewal.Renewed) != 1 {
			t.Fatalf("second binding renewal: %+v, %v", renewal, err)
		}
		boundE2 := uint64(t2.UnixMicro())
		plainID4 := id.New()
		writeAsKeepingBase(t, reg, role, func(claim *baseRoleClaim) {
			*claim = baseRoleClaim{
				HolderSessionID:  holderB,
				ClaimedAt:        clk.Advance(beat).UnixMilli(),
				GrantID:          plainID4,
				ClientInstanceID: roleClaimSecondInstance,
				RenewedAt:        clk.Now().UnixMilli(),
			}
		})
		expired := storedRoleClaim(t, reg, role)
		outcome, err := reg.releaseReadExpiredRoleClaim(context.Background(), role, expired, 0)
		if err != nil || outcome != ExpiredRoleClaimReleased {
			t.Fatalf("releaseReadExpiredRoleClaim = (%v, %v), want ExpiredRoleClaimReleased", outcome, err)
		}
		reapMarker, err := reg.roles().ReadFromLeader(context.Background(), role)
		if err != nil || reapMarker.Kind != bus.LeaderMarker || reapMarker.Header.Get(roleEpochHeader) != strconv.FormatUint(boundE2, 10) {
			t.Fatalf("marker after reap = (%+v, %v), want LeaderMarker with %s=%d", reapMarker, err, roleEpochHeader, boundE2)
		}
	})
}

// TestTwoClaimsAtOnceNeverShareAnEpoch runs two registries against a three-server NATS cluster
// with a three-replica role bucket, synchronising both claims through a barrier in BeforeTry at
// one clock reading so both read the exact same standing record.
func TestTwoClaimsAtOnceNeverShareAnEpoch(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	clk := newTestEpochClock(epochBaseTime)

	openMember := func(member int) *Registry {
		t.Helper()
		conn := bustest.Connect(t, cluster.Servers[member].URL())
		t.Cleanup(conn.Close)
		reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(3), WithClock(clk.Now), WithEpochClock(clk.Now))
		if err != nil {
			t.Fatalf("Open on member %d: %v", member, err)
		}
		if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("WaitForCacheReady on member %d: %v", member, err)
		}
		return reg
	}

	regA := openMember(0)
	regB := openMember(1)

	// Sequential: the rows share regA, regB and clk, the clock both registries read.
	t.Run("two outright claims at one clock reading land at distinct revisions with two different epochs", func(t *testing.T) {
		const (
			role    = "concurrent-outright"
			seed    = "ses_concurrent_seed"
			holderA = "ses_concurrent_a"
			holderB = "ses_concurrent_b"
		)
		ledger := newEpochLedger()
		seeded := claimWithEpoch(t, regA, RoleClaimRequest{
			SessionID:        seed,
			MachineID:        "host-a",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "seeded claim", seeded)

		t1 := clk.Advance(time.Second)
		e1 := uint64(t1.UnixMicro())

		var (
			arrived    atomic.Int32
			release    = make(chan struct{})
			armed      = make(chan (<-chan struct{}), 1)
			retryReads = make(chan RoleClaim, 2)
		)
		type outcome struct {
			name  string
			claim RoleClaim
			tries int32
			err   error
		}
		run := func(name string, reg *Registry, session, machine, instance string) <-chan outcome {
			ch := make(chan outcome, 1)
			go func() {
				var tries atomic.Int32
				_, cl, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
					SessionID:        session,
					MachineID:        machine,
					ClientInstanceID: instance,
					Role:             role,
					BeforeTry: func(_ context.Context, read RoleClaim) error {
						n := tries.Add(1)
						if n == 1 {
							if read.Revision != seeded.Revision || read.HolderEpoch() != seeded.HolderEpoch() {
								t.Errorf("%s try 1 read rev %d epoch %d, want seeded rev %d epoch %d",
									name, read.Revision, read.HolderEpoch(), seeded.Revision, seeded.HolderEpoch())
							}
							if arrived.Add(1) == 2 {
								armed <- clk.armWait(8)
								close(release)
							}
							<-release
							return nil
						}
						retryReads <- read
						return nil
					},
				})
				ch <- outcome{name: name, claim: cl, tries: tries.Load(), err: err}
			}()
			return ch
		}

		chA := run("A", regA, holderA, "host-a", roleClaimInstance)
		chB := run("B", regB, holderB, "host-b", roleClaimSecondInstance)

		// The loser of the CAS at seeded.Revision reads the winner's claim again and waits because
		// the shared clock is still at e1. The clock moves once it has been read 8 times past the
		// barrier; armWait counts every read of the one clock both registries share, stamps
		// included, so this row does not show that the loser waited: the row of a claim over a
		// record whose epoch is ahead of the clock does.
		waiting := testwait.Receive(t, "both claims arriving at the barrier", armed)
		testwait.Receive(t, "eight reads of the shared clock past the barrier", waiting)
		t2 := t1.Add(100 * time.Microsecond)
		clk.Set(t2)
		e2 := uint64(t2.UnixMicro())

		resA := testwait.Receive(t, "claim A", chA)
		resB := testwait.Receive(t, "claim B", chB)
		if resA.err != nil || resB.err != nil {
			t.Fatalf("concurrent outright claims failed: A=%v, B=%v", resA.err, resB.err)
		}

		first, second := resA, resB
		if first.claim.Revision > second.claim.Revision {
			first, second = second, first
		}
		if len(retryReads) == 0 {
			t.Fatalf("second claim (%s) never re-read the winner's claim before its second try", second.name)
		}
		retriedRead := <-retryReads
		if retriedRead.Revision != first.claim.Revision || retriedRead.HolderEpoch() != e1 {
			t.Fatalf("re-read record = %+v, want winner at rev %d epoch %d", retriedRead, first.claim.Revision, e1)
		}
		if first.claim.Revision <= seeded.Revision || second.claim.Revision <= first.claim.Revision {
			t.Fatalf("landed revisions = (%d, %d) over seeded %d, want strictly ordered distinct revisions",
				first.claim.Revision, second.claim.Revision, seeded.Revision)
		}
		if second.tries < 2 {
			t.Fatalf("second claim (%s) made %d tries, want at least 2 after CAS conflict", second.name, second.tries)
		}
		if first.claim.HolderEpoch() != e1 || second.claim.HolderEpoch() != e2 {
			t.Fatalf("epochs = (%d, %d), want (%d, %d)", first.claim.HolderEpoch(), second.claim.HolderEpoch(), e1, e2)
		}
		if first.claim.HolderEpoch() == second.claim.HolderEpoch() {
			t.Fatalf("two concurrent claims shared epoch %d", first.claim.HolderEpoch())
		}
		ledger.recordRaised(t, "first landed claim", first.claim)
		ledger.recordRaised(t, "second landed claim", second.claim)
	})

	// Sequential: the rows share regA, regB and clk, the clock both registries read.
	t.Run("two soft claims at one clock reading: one lands and the other is refused with the winner's epoch", func(t *testing.T) {
		const (
			role    = "concurrent-soft"
			seed    = "ses_soft_seed"
			holderA = "ses_soft_a"
			holderB = "ses_soft_b"
		)
		ledger := newEpochLedger()
		clk.Advance(time.Second)
		seeded := claimWithEpoch(t, regA, RoleClaimRequest{
			SessionID:        seed,
			MachineID:        "host-a",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
		})
		ledger.recordRaised(t, "seeded soft claim", seeded)

		t1 := clk.Advance(time.Second)
		e1 := uint64(t1.UnixMicro())

		var (
			arrived atomic.Int32
			release = make(chan struct{})
		)
		type outcome struct {
			session string
			claim   RoleClaim
			err     error
		}
		run := func(reg *Registry, session, machine, instance string) <-chan outcome {
			ch := make(chan outcome, 1)
			go func() {
				_, cl, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
					SessionID:        session,
					MachineID:        machine,
					ClientInstanceID: instance,
					Role:             role,
					Soft:             true,
					Supersedable:     []string{seed},
					BeforeTry: func(_ context.Context, read RoleClaim) error {
						if read.Revision != seeded.Revision {
							t.Errorf("%s read rev %d, want seeded rev %d", session, read.Revision, seeded.Revision)
						}
						if arrived.Add(1) == 2 {
							close(release)
						}
						<-release
						return nil
					},
				})
				ch <- outcome{session: session, claim: cl, err: err}
			}()
			return ch
		}

		chA := run(regA, holderA, "host-a", roleClaimInstance)
		chB := run(regB, holderB, "host-b", roleClaimSecondInstance)

		resA := testwait.Receive(t, "soft claim A", chA)
		resB := testwait.Receive(t, "soft claim B", chB)
		if (resA.err == nil) == (resB.err == nil) {
			t.Fatalf("expected exactly one soft winner and one refusal; got A=(%+v, %v) B=(%+v, %v)",
				resA.claim, resA.err, resB.claim, resB.err)
		}
		winner, loser := resA, resB
		if winner.err != nil {
			winner, loser = loser, winner
		}
		if winner.claim.Revision <= seeded.Revision || winner.claim.HolderEpoch() != e1 {
			t.Fatalf("winner = %+v, want rev > %d and epoch %d", winner.claim, seeded.Revision, e1)
		}
		var held *ErrRoleHeld
		if !errors.As(loser.err, &held) {
			t.Fatalf("loser error = %v, want *ErrRoleHeld", loser.err)
		}
		if held.Role != role || held.Holder != winner.session || held.HolderEpoch != winner.claim.HolderEpoch() {
			t.Fatalf("loser ErrRoleHeld = %+v, want role %q holder %q epoch %d",
				held, role, winner.session, winner.claim.HolderEpoch())
		}
		stood, err := regA.RoleClaimFromLeader(context.Background(), role)
		if err != nil || !reflect.DeepEqual(stood, winner.claim) {
			t.Fatalf("leader claim = (%+v, %v), want winner %+v", stood, err, winner.claim)
		}
		ledger.recordRaised(t, "soft winner", winner.claim)
	})

	// Sequential: the rows share regA, regB and clk, the clock both registries read.
	t.Run("a soft claim that loses its write to a claim of its own session and process is answered with the claim that landed", func(t *testing.T) {
		const (
			role   = "concurrent-own"
			seed   = "ses_own_seed"
			holder = "ses_own_holder"
		)
		clk.Advance(time.Second)
		seeded := claimWithEpoch(t, regA, RoleClaimRequest{
			SessionID:        seed,
			MachineID:        "host-a",
			ClientInstanceID: roleClaimSecondInstance,
			Role:             role,
		})
		clk.Advance(time.Second)

		var landed RoleClaim
		var landErr error
		_, answered, err := regA.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
			SessionID:        holder,
			MachineID:        "host-a",
			ClientInstanceID: roleClaimInstance,
			Role:             role,
			Soft:             true,
			Supersedable:     []string{seed},
			BeforeTry: func(_ context.Context, read RoleClaim) error {
				// The same session and process claims through the other member after this claim
				// raised its own epoch, on a clock a millisecond later, so the record that lands
				// and the record this claim built carry two different epochs.
				clk.Advance(time.Millisecond)
				_, landed, landErr = regB.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
					SessionID:        holder,
					MachineID:        "host-b",
					ClientInstanceID: roleClaimInstance,
					Role:             role,
				})
				return nil
			},
		})
		stood, readErr := regA.RoleClaimFromLeader(context.Background(), role)
		if landErr != nil || readErr != nil || landed.Revision <= seeded.Revision || !reflect.DeepEqual(stood, landed) {
			t.Fatalf("UNKNOWN: the claim of %s's own process landed (%+v, %v), and the leader holds (%+v, %v); want that claim standing above revision %d",
				holder, landed, landErr, stood, readErr, seeded.Revision)
		}
		if err != nil || !reflect.DeepEqual(answered, stood) {
			t.Fatalf("the soft claim that lost its write to %s's own process answered (%+v, %v) with epoch %d, want the claim that landed %+v with epoch %d",
				holder, answered, err, answered.HolderEpoch(), stood, stood.HolderEpoch())
		}
	})
}

// TestAStatedEpochAsksItsHolderTestBeforeItWeighsTheEpoch verifies that a stated holder epoch asks
// its statement's holder test before it compares the epoch with the claim's, so a stated epoch
// below the claim's and one above it cost the same one test over a claim whose holder the test
// hides, and neither is superseded: E-1 and E+1, each under a test that hides the holder, ask it
// exactly once, about the claim's holder. E-1 under a test that shows the holder is superseded. A
// nil test, which a request under no hold makes, shows every holder: E-1 is superseded and E+1 is
// not. A claim that names no holder asks nothing.
func TestAStatedEpochAsksItsHolderTestBeforeItWeighsTheEpoch(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-stated-epoch-holder-test", "ses_other"
	const epoch = uint64(1_766_000_000_000_000)
	claim := RoleClaim{HolderSessionID: holder, GrantID: formatEpochGrantID(epoch, id.New()), Revision: 1}
	if claim.HolderEpoch() != epoch {
		t.Fatalf("UNKNOWN: the claim carries epoch %d, not %d, so the test weighs nothing", claim.HolderEpoch(), epoch)
	}
	statement := func(stated uint64, shown HolderShown) roleEpochStatement {
		return NewHolderStatement(HolderEpochs{role: stated}, shown).of(role)
	}
	// counting is a holder test that answers shows, and counts the times it is asked.
	counting := func(shows bool) (HolderShown, *atomic.Int32) {
		var asked atomic.Int32
		return func(_ context.Context, holderSessionID string) bool {
			asked.Add(1)
			if holderSessionID != holder {
				t.Errorf("the holder test was asked about %q, want the claim's holder %q", holderSessionID, holder)
			}
			return shows
		}, &asked
	}

	for _, row := range []struct {
		name   string
		stated uint64
	}{{"E-1", epoch - 1}, {"E+1", epoch + 1}} {
		shown, asked := counting(false)
		if statement(row.stated, shown).supersededBy(t.Context(), claim) {
			t.Errorf("%s under a holder test that hides %s is superseded, want not: a claim whose holder the test hides supersedes nothing", row.name, holder)
		}
		if n := asked.Load(); n != 1 {
			t.Errorf("%s asked its holder test %d times, want once, before it weighed the epoch", row.name, n)
		}
	}
	shown, asked := counting(true)
	if superseded := statement(epoch-1, shown).supersededBy(t.Context(), claim); !superseded || asked.Load() != 1 {
		t.Errorf("E-1 under a holder test that shows %s is superseded %t after %d tests, want superseded after one", holder, superseded, asked.Load())
	}
	if !statement(epoch-1, nil).supersededBy(t.Context(), claim) {
		t.Error("E-1 with no holder test is not superseded, want superseded: no test shows every holder")
	}
	if statement(epoch+1, nil).supersededBy(t.Context(), claim) {
		t.Error("E+1 with no holder test is superseded, want not")
	}
	shown, asked = counting(true)
	if statement(epoch-1, shown).supersededBy(t.Context(), RoleClaim{GrantID: claim.GrantID, Revision: 1}) || asked.Load() != 0 {
		t.Errorf("E-1 over a claim that names no holder asked its holder test %d times, want none and no supersession", asked.Load())
	}
}

// A release asks its caller's rule (RoleReleaseAuthority.Rule) once for each role it states an
// epoch for, where it weighs that role's claim (RoleReleaseAuthority.statementOf). Where the rule
// cannot be read, the release neither frees nor marks that claim and fails with an error wrapping
// the rule's, on each path a release reaches a claim by (claimReleasePaths) and on a hand-back,
// which would otherwise mark the claim. The same rule over a role stated with no epoch is not
// asked, and the release frees the claim. Control: a release that weighs a role whose rule cannot
// be read with no statement frees the stated claim and fails nothing.
func TestAReleaseWhoseRuleCannotBeReadLeavesAStatedRoleStanding(t *testing.T) {
	t.Parallel()
	const role, holder = "release-rule-unread", "ses_release_rule_unread"
	errRuleUnread := errors.New("the caller's rule could not be read")
	unread := func(string) (bool, error) { return false, errRuleUnread }
	// stating is authority stating the epoch of role's claim under the rule that cannot be read,
	// beside that claim.
	stating := func(t *testing.T, reg *Registry, authority RoleReleaseAuthority) (RoleReleaseAuthority, RoleClaim) {
		t.Helper()
		seeded := storedRoleClaim(t, reg, role)
		if seeded.HolderEpoch() == 0 {
			t.Fatalf("UNKNOWN: %s's claim %+v carries no epoch, so no statement weighs it and the row tests nothing", role, seeded)
		}
		authority.Stated = NewHolderStatement(HolderEpochs{role: seeded.HolderEpoch()}, nil)
		authority.Rule = unread
		return authority, seeded
	}
	for _, path := range claimReleasePaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			t.Run("a stated role is neither freed nor marked, and the release fails", func(t *testing.T) {
				t.Parallel()
				reg, _ := claimForRelease(t, path, role, holder, roleClaimInstance)
				authority, seeded := stating(t, reg, releasedByItsProcess)

				_, err := reg.Remove(context.Background(), holder, path.topics(role), authority, nil)

				if !errors.Is(err, errRuleUnread) {
					t.Fatalf("%s stating %s's epoch under a rule that cannot be read answered %v, want an error wrapping %v", path.name, role, err, errRuleUnread)
				}
				if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, seeded) {
					t.Fatalf("after %s the claim is %+v, want it as it stood, %+v: a stated role whose rule cannot be read is neither freed nor marked", path.name, stood, seeded)
				}
			})
			t.Run("a role stated with no epoch is freed under the same rule", func(t *testing.T) {
				t.Parallel()
				reg, _ := claimForRelease(t, path, role, holder, roleClaimInstance)
				authority := releasedByItsProcess
				authority.Rule = unread

				if _, err := reg.Remove(context.Background(), holder, path.topics(role), authority, nil); err != nil {
					t.Fatalf("%s stating no epoch under a rule that cannot be read answered %v, want the claim freed and no error", path.name, err)
				}
				assertClaimFreed(t, reg, role)
			})
		})
	}
	t.Run("a hand-back of a stated role marks nothing, and fails", func(t *testing.T) {
		t.Parallel()
		path := claimReleasePaths[0]
		reg, _ := claimForRelease(t, path, role, holder, roleClaimInstance)
		authority, seeded := stating(t, reg, RoleReleaseAuthority{})

		_, err := reg.Remove(context.Background(), holder, path.topics(role), authority, nil)

		if !errors.Is(err, errRuleUnread) {
			t.Fatalf("the hand-back stating %s's epoch under a rule that cannot be read answered %v, want an error wrapping %v", role, err, errRuleUnread)
		}
		if stood := storedRoleClaim(t, reg, role); !reflect.DeepEqual(stood, seeded) {
			t.Fatalf("after the hand-back the claim is %+v, want it as it stood, %+v, unmarked", stood, seeded)
		}
	})
}

func TestAReleaseBoundsTheStatedRoleInAnUnreadRuleDiagnostic(t *testing.T) {
	t.Parallel()
	role := "PRIV." + strings.Repeat("lead", 1024)
	cause := errors.New("the private-project list cannot be read")
	_, err := (RoleReleaseAuthority{
		Stated: NewHolderStatement(HolderEpochs{role: 1}, nil),
		Rule:   func(string) (bool, error) { return false, cause },
	}).statementOf(role)
	if !errors.Is(err, cause) {
		t.Fatalf("the diagnostic lost its rule's cause: %v", err)
	}
	if text := err.Error(); len(text) > 256 || !strings.Contains(text, "PRIV.") {
		t.Errorf("the role diagnostic has %d bytes and text %q, want bounded context identifying the role's project", len(text), text)
	}
}
