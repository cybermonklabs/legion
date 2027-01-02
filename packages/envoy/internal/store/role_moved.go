package store

import (
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
)

// MovedRoleClaim is the value of a claim record that carries claim over from the role service, under the epoch that
// the holder has there. The record gets a grant of its own.
func MovedRoleClaim(claim RoleClaim, epoch uint64) ([]byte, error) {
	if claim.HolderSessionID == "" || epoch == 0 {
		return nil, fmt.Errorf("%w: a claim that moves needs a holder and an epoch", ErrMalformedRoleClaim)
	}
	claim.GrantID, claim.BoundEpoch, claim.BoundGrantID = formatEpochGrantID(epoch, id.New()), 0, ""
	return encodeRoleClaim(claim)
}

// ReleasedRoleHeader is the header of the mark that a role was released, with the last epoch of its holder. The mark
// has no value.
func ReleasedRoleHeader(epoch uint64) nats.Header {
	header := epochDeleteHeader(epoch)
	if header == nil {
		header = nats.Header{}
	}
	header.Set("KV-Operation", "DEL")
	return header
}

// ReleasedRoleEpoch reads the epoch of ReleasedRoleHeader, and is 0 where the mark names none.
func ReleasedRoleEpoch(header nats.Header) uint64 { return parseHeaderEpoch(header) }
