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

type roleEpochAheadOfClockError struct{}

func (roleEpochAheadOfClockError) Error() string {
	return "the epoch of the role's claim record read for this write stayed ahead of this listener's clock for longer than the write's budget, and nothing was written"
}

// Is reports target as ErrRoleClaimContended: like a claim whose every try met a
// conflict, the write wrote nothing and its client writes again.
func (roleEpochAheadOfClockError) Is(target error) bool {
	return target == ErrRoleClaimContended
}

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

func positiveDecimal(s string) (uint64, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

func formatEpochGrantID(epoch uint64, randomID string) string {
	return strconv.FormatUint(epoch, 10) + "-" + randomID
}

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

func epochDeleteHeader(epoch uint64) nats.Header {
	if epoch == 0 {
		return nil
	}
	return nats.Header{roleEpochHeader: []string{strconv.FormatUint(epoch, 10)}}
}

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
