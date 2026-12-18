package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
)

const (
	// roleEpochHeader is the NATS header carried on a conditional delete marker
	// to record the deleted claim's holder epoch so the next claim rises above it.
	roleEpochHeader = "Envoy-Holder-Epoch"

	roleEpochWaitMin = time.Millisecond
	roleEpochWaitMax = 10 * time.Millisecond
)

// ErrRoleEpochAheadOfClock reports a write of a role's claim record whose clock
// wait for an epoch above the epoch of the record it read outlasted its context:
// that epoch stayed ahead of this listener's clock, and nothing was written. Its
// text says that and nothing of ErrRoleClaimContended's, since no other write
// changed the record; errors.Is matches it to ErrRoleClaimContended too, so
// POST /v1/roles/set answers it as contention (503 with Retry-After: 1).
// SetRoleWithPrevious logs it at WARN where the claim gives up, with the floor
// epoch it waited to pass (floor_epoch) and the epoch clock's reading it stopped
// at (clock_epoch, WithEpochClock), the last raiseHolderEpoch took; a renewal's
// is its caller's to log.
var ErrRoleEpochAheadOfClock error = roleEpochAheadOfClockError{}

// roleEpochAheadOfClockError is ErrRoleEpochAheadOfClock's type: its Error is
// its own cause alone, and its Is matches ErrRoleClaimContended without carrying
// that error's text.
type roleEpochAheadOfClockError struct{}

func (roleEpochAheadOfClockError) Error() string {
	return "the epoch of the role's claim record read for this write stayed ahead of this listener's clock for longer than the write's budget, and nothing was written"
}

// Is reports target as ErrRoleClaimContended: like a claim whose every try met a
// conflict, the write wrote nothing and its client writes again.
func (roleEpochAheadOfClockError) Is(target error) bool {
	return target == ErrRoleClaimContended
}

// parseEpochGrantID splits grantID when it has the exact form
// `<epoch>-<32 lower-case hex>`, where `<epoch>` is decimal digits with no
// leading zero (so epoch > 0). Any other form returns (0, "", false).
func parseEpochGrantID(grantID string) (epoch uint64, randomID string, ok bool) {
	prefix, random, found := strings.Cut(grantID, "-")
	if !found || len(random) != 32 {
		return 0, "", false
	}
	for i := range len(random) {
		c := random[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return 0, "", false
		}
	}
	ep, ok := positiveDecimal(prefix)
	if !ok {
		return 0, "", false
	}
	return ep, random, true
}

// positiveDecimal parses s when it is decimal digits with no leading zero, so a value above 0,
// and reports whether it is and fits a uint64. strconv.ParseUint in base 10 refuses an empty
// string, a sign, an underscore and any other non-digit.
func positiveDecimal(s string) (uint64, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

// formatEpochGrantID formats a grant_id as `<epoch>-<randomID>`.
func formatEpochGrantID(epoch uint64, randomID string) string {
	return strconv.FormatUint(epoch, 10) + "-" + randomID
}

// parseHeaderEpoch reads the positive integer epoch from Envoy-Holder-Epoch in
// header, returning 0 when absent or malformed.
func parseHeaderEpoch(header nats.Header) uint64 {
	if len(header) == 0 {
		return 0
	}
	ep, ok := positiveDecimal(header.Get(roleEpochHeader))
	if !ok {
		return 0
	}
	return ep
}

// epochDeleteHeader returns the NATS header carrying Envoy-Holder-Epoch for a
// conditional delete marker, or nil when the deleted claim carried no epoch.
func epochDeleteHeader(epoch uint64) nats.Header {
	if epoch == 0 {
		return nil
	}
	return nats.Header{roleEpochHeader: []string{strconv.FormatUint(epoch, 10)}}
}

// applyRaisedEpoch writes newEpoch onto claim: into the prefix of grant_id
// where grant_id already carries an epoch (keeping the same random id and
// clearing BoundEpoch and BoundGrantID), else into BoundEpoch paired with
// BoundGrantID set to claim.GrantID (leaving grant_id untouched).
func applyRaisedEpoch(claim *RoleClaim, newEpoch uint64) {
	if _, randomID, ok := parseEpochGrantID(claim.GrantID); ok {
		claim.GrantID = formatEpochGrantID(newEpoch, randomID)
		claim.BoundEpoch = 0
		claim.BoundGrantID = ""
		return
	}
	claim.BoundEpoch = newEpoch
	claim.BoundGrantID = claim.GrantID
}

// raiseHolderEpoch reads the registry's epoch clock (WithEpochClock) in
// microseconds until it reads strictly above floor, waiting on a real timer
// (clock.Real) for at most 10 ms at a time inside ctx. It returns the raised
// epoch and the epoch clock's reading that produced it, or, if ctx ends before
// that clock passes floor, ctx.Err() with the last reading it took, the one the
// wait stopped at. The reading is the epoch's alone: a caller stamps the claim it
// writes from the registry's own clock (r.now).
func (r *Registry) raiseHolderEpoch(ctx context.Context, floor uint64) (uint64, time.Time, error) {
	for {
		now := r.epochNow()
		micro := now.UnixMicro()
		if micro > 0 && uint64(micro) > floor {
			return uint64(micro), now, nil
		}
		if err := ctx.Err(); err != nil {
			return 0, now, err
		}
		wait := roleEpochWaitMax
		if micro >= 0 && floor >= uint64(micro) {
			diff := floor - uint64(micro) + 1
			if diff < uint64(roleEpochWaitMax/time.Microsecond) {
				wait = max(time.Duration(diff)*time.Microsecond, roleEpochWaitMin)
			}
		}
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return 0, now, err
		}
	}
}
