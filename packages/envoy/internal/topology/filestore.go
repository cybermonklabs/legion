package topology

import "github.com/cybermonklabs/legion/packages/envoy/topology"

const RaftHeadroom = 0.10

const raftHeadroomPercent = int64(RaftHeadroom * 100)

func FileStore(rows []topology.Store) int64 {
	var sum int64
	for _, row := range rows {
		if limit := row.Config().MaxBytes; limit > 0 {
			sum += limit
		}
	}
	return sum + (sum*raftHeadroomPercent+99)/100
}
