package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	// roleEpochHeader is the NATS header carried on a conditional delete marker
	// to record the deleted claim's holder epoch so the next claim rises above it.
	roleEpochHeader = "Envoy-Holder-Epoch"

	roleEpochWaitMin = time.Millisecond
	roleEpochWaitMax = 10 * time.Millisecond
)

// ErrRoleEpochAheadOfClock reports a claim whose clock wait for an epoch above
// the replaced record's epoch outlasted its context. It wraps
// ErrRoleClaimContended so POST /v1/roles/set answers it as contention (503
// with Retry-After: 1).
var ErrRoleEpochAheadOfClock = fmt.Errorf("%w: the role's holder epoch is ahead of this listener's clock", ErrRoleClaimContended)

// parseEpochGrantID splits grantID when it has the exact form
// `<epoch>-<32 lower-case hex>`, where `<epoch>` is decimal digits with no
// leading zero (so epoch > 0). Any other form returns (0, "", false).
func parseEpochGrantID(grantID string) (epoch uint64, randomID string, ok bool) {
	prefix, random, found := strings.Cut(grantID, "-")
	if !found || len(prefix) == 0 || prefix[0] == '0' || len(random) != 32 {
		return 0, "", false
	}
	for i := range len(prefix) {
		if prefix[i] < '0' || prefix[i] > '9' {
			return 0, "", false
		}
	}
	for i := range len(random) {
		c := random[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return 0, "", false
		}
	}
	ep, err := strconv.ParseUint(prefix, 10, 64)
	if err != nil || ep == 0 {
		return 0, "", false
	}
	return ep, random, true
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
	raw := header.Get(roleEpochHeader)
	if len(raw) == 0 || raw[0] == '0' {
		return 0
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0
		}
	}
	ep, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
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
// clearing BoundEpoch), else into BoundEpoch (leaving grant_id untouched).
func applyRaisedEpoch(claim *RoleClaim, newEpoch uint64) {
	if _, randomID, ok := parseEpochGrantID(claim.GrantID); ok {
		claim.GrantID = formatEpochGrantID(newEpoch, randomID)
		claim.BoundEpoch = 0
		return
	}
	claim.BoundEpoch = newEpoch
}

// raiseHolderEpoch reads the registry clock in microseconds until it reads
// strictly above floor, waiting on a real timer for at most 10 ms at a time
// inside ctx. It returns the raised epoch and the clock reading that produced
// it, or ctx.Err() if ctx ends before the clock passes floor.
func (r *Registry) raiseHolderEpoch(ctx context.Context, floor uint64) (uint64, time.Time, error) {
	for {
		now := r.now()
		if micro := now.UnixMicro(); micro > 0 && uint64(micro) > floor {
			return uint64(micro), now, nil
		}
		if err := ctx.Err(); err != nil {
			return 0, time.Time{}, err
		}
		wait := roleEpochWaitMax
		if nowMicro := now.UnixMicro(); nowMicro >= 0 && floor >= uint64(nowMicro) {
			diff := floor - uint64(nowMicro) + 1
			if diff < uint64(roleEpochWaitMax/time.Microsecond) {
				wait = max(time.Duration(diff)*time.Microsecond, roleEpochWaitMin)
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return 0, time.Time{}, ctx.Err()
		case <-timer.C:
		}
	}
}
