// Package persistence stands in for ygo's durable room store.
package persistence

// VersionedPersistence is ygo's store of a room's history: a load, an append and a prune.
type VersionedPersistence interface {
	Load() error
	AppendUpdate() error
	PruneAfter() error
}
