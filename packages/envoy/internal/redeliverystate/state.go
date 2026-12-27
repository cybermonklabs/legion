package redeliverystate

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

type Entry struct {
	Key string
	Value []byte
	Revision uint64
}

type State struct { bucket bus.KeyValue }

func New(bucket bus.KeyValue) *State { return &State{bucket: bucket} }

func (s *State) Get(key string) (Entry, error) {
	entry, err := s.bucket.Get(key)
	if err != nil { return Entry{}, err }
	return Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision()}, nil
}

func (s *State) Create(key string, value []byte) (uint64, error) { return s.bucket.Create(key, value) }
func (s *State) Update(key string, value []byte, revision uint64) (uint64, error) { return s.bucket.Update(key, value, revision) }
func (s *State) Put(key string, value []byte) (uint64, error) { return s.bucket.Put(key, value) }
func (s *State) Delete(key string) error { return s.bucket.Delete(key) }
func (s *State) RefusesRead(key string) error { return s.bucket.RefusesRead(key) }
func (s *State) RefusesWrite(key string) error { return s.bucket.RefusesWrite(key) }

func (s *State) ScanRecords(keys string, log *slog.Logger, visit func(Entry) error) error {
	var stops kvwatch.ScanStops
	_, err := kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.bucket, keys, "webhook redelivery records",
		kvwatch.ScanIdleTimeout, log, redeliveryVisit(visit))
	stops.Wait()
	return err
}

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
