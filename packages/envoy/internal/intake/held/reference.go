package held

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
)

// NamesObject reads one sender's key from the bucket's leader, including the
// revision of a delete marker. The reclaim guards its subsequent fence with that
// revision; an absent key alone has revision zero. It never reads the fence key or an
// invalid sender token. An invalid token is logged at ERROR and cannot authorize reclaim.
func (s *Store) NamesObject(ctx context.Context, key, object string) (bool, uint64, error) {
	if _, valid := s.readable(key); !valid {
		return false, 0, fmt.Errorf("intake held: not a held record key: %q", key)
	}
	entry, err := s.kv.ReadFromLeader(ctx, key)
	if err != nil {
		return false, 0, err
	}
	if entry.Kind != bus.LeaderPut {
		return false, entry.Revision, nil
	}
	r, err := decode(entry.Value)
	if err != nil {
		return false, 0, fmt.Errorf("intake held: decode %s: %w", key, err)
	}
	if Key(r.Delivery.Route, r.Delivery.SenderID) != key {
		return false, 0, fmt.Errorf("intake held: record identity does not match %s", key)
	}
	return r.Delivery.Object == object, entry.Revision, nil
}
