package native

import (
	"fmt"
	"math/bits"
)

const PresenceMaxBytes = 22200

const PositionMaxBytes = 2576

const TransferMaxBytes = TransferActivatedMaxBytes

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
