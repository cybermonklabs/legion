package store

// GraphArrivalGateNamespace and GraphArrivalGateKey identify the graph publication/arrival gate
// ("GRPA", 0). The graph arrival triggers take it exclusively. Publication takes it shared only
// for its final fleet/arrival recheck and metadata commit, never while draining or awaiting the
// graph horizon. This identity is separate from every owner, owner-gate and document lock.
const (
	GraphArrivalGateNamespace int32 = 0x47525041
	GraphArrivalGateKey       int32 = 0
)
