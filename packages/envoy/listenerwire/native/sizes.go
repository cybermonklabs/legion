package native

import (
	"fmt"
	"math/bits"
)

const PresenceMaxBytes = 22200

const PositionMaxBytes = 2559

const TransferMaxBytes = TransferActivatedMaxBytes

// MaxHolderGeneration is the largest holder generation, 2^26 - 1. Each generation holds 2^24
// counts for a role, so every lease count stays below 2^50, beneath a microsecond clock reading.
const MaxHolderGeneration = 1<<26 - 1

const presenceRoomFactor = 10

func PresenceBucketBytes(liveSessions, connectionsPerSession uint64) (uint64, error) {
	product := uint64(presenceRoomFactor)
	for _, factor := range []uint64{liveSessions, connectionsPerSession, PresenceMaxBytes} {
		high, low := bits.Mul64(product, factor)
		if high != 0 {
			return 0, fmt.Errorf("native: the presence bucket for %d live sessions of %d connections each is past 2^64 - 1 bytes", liveSessions, connectionsPerSession)
		}
		product = low
	}
	return product, nil
}
