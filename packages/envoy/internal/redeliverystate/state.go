package redeliverystate

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Entry is one stored key of the sweep; a pending scan leaves Value empty.
type Entry struct {
	Key      string
	Value    []byte
	Revision uint64
}

// State applies the sweep's key and scan operations to one bucket.
type State struct{ bucket bus.KeyValue }

// New uses bucket for each operation and scan.
func New(bucket bus.KeyValue) *State { return &State{bucket: bucket} }

// Get reads the current value and revision of key.
func (s *State) Get(key string) (Entry, error) {
	entry, err := s.bucket.Get(key)
	if err != nil {
		return Entry{}, err
	}
	return Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision()}, nil
}

// Create writes key only where the bucket holds none.
func (s *State) Create(key string, value []byte) (uint64, error) { return s.bucket.Create(key, value) }

// Update replaces revision of key.
func (s *State) Update(key string, value []byte, revision uint64) (uint64, error) {
	return s.bucket.Update(key, value, revision)
}

// Put writes key whatever the bucket holds.
func (s *State) Put(key string, value []byte) (uint64, error) { return s.bucket.Put(key, value) }

// Delete marks key deleted.
func (s *State) Delete(key string) error { return s.bucket.Delete(key) }

// RefusesRead checks whether a read of key is valid.
func (s *State) RefusesRead(key string) error { return s.bucket.RefusesRead(key) }

// RefusesWrite checks whether a write of key is valid.
func (s *State) RefusesWrite(key string) error { return s.bucket.RefusesWrite(key) }

// ScanRecords visits current records and waits for the scan's watch to stop.
func (s *State) ScanRecords(keys string, log *slog.Logger, visit func(Entry) error) error {
	var stops kvwatch.ScanStops
	_, err := kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.bucket, keys, "webhook redelivery records",
		kvwatch.ScanIdleTimeout, log, redeliveryVisit(visit))
	stops.Wait()
	return err
}

// ScanPending visits matching keys without values and waits for the scan's watch to stop.
func (s *State) ScanPending(filters []string, log *slog.Logger, visit func(Entry) error) (int, error) {
	scan, err := kvwatch.ScanFilteredKeys(s.bucket, filters, "webhook redelivery index", kvwatch.ScanIdleTimeout, log,
		redeliveryVisit(visit), kvwatch.ScanMetaOnly())
	return scan.Puts, err
}

func redeliveryVisit(visit func(Entry) error) func(kvwatch.Entry) error {
	return func(entry kvwatch.Entry) error {
		return visit(Entry{Key: entry.Key, Value: entry.Value, Revision: entry.Revision})
	}
}
