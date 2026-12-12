package store

// GraphArrivalGateNamespace and GraphArrivalGateKey identify the graph arrival gate ("GRPA", 0).
// The graph arrival triggers of migration 20261210183001 take it exclusively, as a
// transaction-level advisory lock, so an arriving insert holds it until its transaction ends.
// This identity is separate from every owner, owner-gate and document lock.
const (
	GraphArrivalGateNamespace int32 = 0x47525041
	GraphArrivalGateKey       int32 = 0
)
