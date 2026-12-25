package topology

import "github.com/sjawhar/envoy/topology"

const RaftHeadroom = 0.10

const raftHeadroomPercent = int64(RaftHeadroom * 100)

// FileStore is the bytes each hub member's file store needs: the byte limits of rows, an unbounded
// one adding nothing, and those of retired, whose streams a hub can still hold, with a tenth more for
// Raft.
func FileStore(rows []topology.Store, retired []topology.RetiredStream) int64 {
	var sum int64
	for _, row := range rows {
		if limit := row.Config().MaxBytes; limit > 0 {
			sum += limit
		}
	}
	for _, stream := range retired {
		sum += stream.MaxBytes
	}
	return sum + (sum*raftHeadroomPercent+99)/100
}
