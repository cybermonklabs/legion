package state

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ReadBehind reads a session's standing behind mark from the bucket leader and returns its revision. An
// ended mark answers nats.ErrKeyNotFound, as a session that never had one does, and one that the leader lists and does
// not return bus.ErrUnreadableSubject.
func (s *State) ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error) {
	key, err := native.FanoutBehindKey(slice, session)
	return readKey(ctx, s.listed, key, err, native.DecodeFanoutBehind)
}

// Behind names the sessions of slice for which the bucket leader lists a mark, also one that has ended.
func (s *State) Behind(ctx context.Context, slice int) ([]string, error) {
	prefix := "behind." + strconv.Itoa(slice) + "."
	sessions, err := s.kv.StoredKeys(ctx, prefix+">", 0)
	for i, key := range sessions {
		sessions[i] = strings.TrimPrefix(key, prefix)
	}
	return sessions, err
}

// WriteBehind stores a session's behind mark under the slice's answered owner claim.
func (s *State) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner Owner) (Answer, error) {
	body, err := mark.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, fmt.Errorf("%w: %w", ErrFormRefused, err)
	}
	return s.writeMark(ctx, slice, session, write{body: body}, owner)
}

// EndBehind ends a session's behind mark under the slice's answered owner claim, with a delete marker that
// lives one hour. The mark's own revision is no condition: a former owner's late end would meet it and
// take away a mark on which the new owner relies.
func (s *State) EndBehind(ctx context.Context, slice int, session string, owner Owner) (Answer, error) {
	return s.writeMark(ctx, slice, session, write{ended: true, life: endedMarkLife}, owner)
}

func (s *State) writeMark(ctx context.Context, slice int, session string, w write, owner Owner) (Answer, error) {
	key, err := native.FanoutBehindKey(slice, session)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	w.key, w.mark = key, true
	w, err = underClaim(w, slice, owner)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	return s.writeStanding(ctx, w)
}
