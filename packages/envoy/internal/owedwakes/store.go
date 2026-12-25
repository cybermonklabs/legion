// Package owedwakes persists wake obligations independently of the Legion agent registry.
package owedwakes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// ReadTimeout bounds each call on the bucket.
const ReadTimeout = 5 * time.Second

// ErrInvalidKey refuses a key that is not a pair of lowercase hexadecimal digests.
var ErrInvalidKey = errors.New("owedwakes: not a record key")

var recordKey = regexp.MustCompile(`^[0-9a-f]{32}\.[0-9a-f]{32}$`)

type Store struct {
	kv   bus.KeyValue
	log  *slog.Logger
	conn *nats.Conn
	js   nats.JetStreamContext
}

// Open opens the bucket, creating it with replicas copies where the server holds none. maxAge is how
// long a record lives past its last write.
func Open(ctx context.Context, conn *nats.Conn, replicas int, maxAge time.Duration, log *slog.Logger) (*Store, error) {
	js, err := bus.JetStreamOn(conn, nats.MaxWait(ReadTimeout))
	if err != nil {
		return nil, fmt.Errorf("open the owed-wake bucket's JetStream: %w", err)
	}
	kv, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.OwedWakeBucket,
		History:  1,
		TTL:      maxAge,
		Replicas: replicas,
		Storage:  nats.FileStorage,
	})
	if err != nil {
		return nil, fmt.Errorf("open the %s bucket: %w", bus.OwedWakeBucket, err)
	}
	store := &Store{kv: kv, log: log, conn: conn, js: js}
	if err := store.SetMaxAge(ctx, maxAge); err != nil {
		return nil, err
	}
	return store, nil
}

// SetMaxAge updates the bucket's retention without reopening it.
func (s *Store) SetMaxAge(ctx context.Context, age time.Duration) error {
	_, err := bus.SetKeyValueMaxAge(ctx, s.conn, s.js, bus.OwedWakeBucket, age)
	return err
}

func checkKey(key string) error {
	if !recordKey.MatchString(key) {
		return fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return nil
}

// Get reads the record under key; an absent record answers revision 0 and no value.
func (s *Store) Get(ctx context.Context, key string) (value []byte, revision uint64, err error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	found, err := s.kv.GetWithin(callCtx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read owed wakes %s: %w", key, err)
	}
	return found.Value(), found.Revision(), nil
}

// Put writes the record under key over revision, creating it at revision 0. A write another
// listener's write overtook answers an error bus.IsCASConflict reads.
func (s *Store) Put(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := checkKey(key); err != nil {
		return 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	var written uint64
	var err error
	if revision == 0 {
		written, err = s.kv.CreateWithin(callCtx, key, value)
	} else {
		written, err = s.kv.UpdateWithin(callCtx, key, value, revision)
	}
	if err != nil {
		return 0, fmt.Errorf("write owed wakes %s: %w", key, err)
	}
	return written, nil
}

// Delete deletes the record under key if it is still at revision.
func (s *Store) Delete(ctx context.Context, key string, revision uint64) error {
	if err := checkKey(key); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	if _, err := s.kv.DeleteAt(callCtx, key, revision); err != nil {
		return fmt.Errorf("delete owed wakes %s: %w", key, err)
	}
	return nil
}

// Each visits the records matching a key filter, or all records for ">".
func (s *Store) Each(ctx context.Context, filter string, visit func(key string, value []byte, revision uint64) error) error {
	_, err := kvwatch.ScanExistingKeysOn(ctx, s.kv, filter, "list owed legion wakes", ReadTimeout, nil, s.log, func(found kvwatch.Entry) error {
		return visit(found.Key, found.Value, found.Revision)
	})
	return err
}
