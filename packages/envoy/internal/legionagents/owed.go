package legionagents

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// OwedPrefix starts the key of every owed-wake record: a Legion wake whose project lane a
// listener could not yet name, kept beside the entries that name it so whichever listener sees
// the entry land can publish the wake.
const OwedPrefix = bus.LegionOwedWakeKeys

func owedKey(key string) error {
	if rest, ok := strings.CutPrefix(key, OwedPrefix); !ok || rest == "" {
		return invalid("owed-wake key %q does not start with %s", key, OwedPrefix)
	}
	return nil
}

// Owed reads the owed-wake record under key; an absent record answers revision 0 and no value.
func (s *Store) Owed(ctx context.Context, key string) (value []byte, revision uint64, err error) {
	if err := owedKey(key); err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	found, err := s.bucket().GetWithin(callCtx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read owed wakes %s: %w", key, err)
	}
	return found.Value(), found.Revision(), nil
}

// PutOwed writes the owed-wake record under key over revision, creating it at revision 0. A
// write another listener's write overtook answers an error bus.IsCASConflict reads.
func (s *Store) PutOwed(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := owedKey(key); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	var written uint64
	var err error
	if revision == 0 {
		written, err = s.bucket().CreateWithin(callCtx, key, value)
	} else {
		written, err = s.bucket().UpdateWithin(callCtx, key, value, revision)
	}
	if err != nil {
		return 0, fmt.Errorf("write owed wakes %s: %w", key, err)
	}
	return written, nil
}

// DeleteOwed deletes the owed-wake record under key if it is still at revision.
func (s *Store) DeleteOwed(ctx context.Context, key string, revision uint64) error {
	if err := owedKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	if _, err := s.bucket().DeleteAt(callCtx, key, revision); err != nil {
		return fmt.Errorf("delete owed wakes %s: %w", key, err)
	}
	return nil
}

// EachOwed visits every owed-wake record the bucket holds.
func (s *Store) EachOwed(ctx context.Context, visit func(key string, value []byte, revision uint64) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := kvwatch.ScanExistingKeysOn(ctx, s.bucket(), OwedPrefix+">", "list owed legion wakes", ReadTimeout, s.scanClock, s.log, func(found kvwatch.Entry) error {
		return visit(found.Key, found.Value, found.Revision)
	})
	return err
}
