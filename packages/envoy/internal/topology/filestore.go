package topology

import "github.com/sjawhar/envoy/topology"

// RaftHeadroom is the share of the stores' byte limits that a hub member's file store holds beyond
// them: room for each stream's raft log and snapshots, which nats-server keeps on the same file
// store beside the stored messages, and which no byte limit bounds.
const RaftHeadroom = 0.10

// raftHeadroomPercent is RaftHeadroom in hundredths, an exact integer: a headroom of more than two
// decimal places does not compile here.
const raftHeadroomPercent = int64(RaftHeadroom * 100)

// FileStore is the file store, in bytes, that each member of a hub holding rows needs: the sum of
// the byte limits of the rows that have one (the MaxBytes of topology.Store.Config), times
// 1 + RaftHeadroom, rounded up to a whole byte, ⌈sum × (1 + RaftHeadroom)⌉. It is computed in
// integers, so no rounding of a binary fraction adds a byte. A row with no byte limit, such as an
// unbounded bucket of topology.Declared, adds nothing, since nats-server reserves no room for it.
// nats-server places each copy of a stream on a member with room for its whole byte limit, and a
// hub of three members holds a copy of each store of three copies on every member, so each member
// needs the whole sum.
func FileStore(rows []topology.Store) int64 {
	var sum int64
	for _, row := range rows {
		if limit := row.Config().MaxBytes; limit > 0 {
			sum += limit
		}
	}
	return sum + (sum*raftHeadroomPercent+99)/100
}
