package state

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ReadBehind reads a session's standing behind mark from the bucket leader and returns its revision. An
// ended mark answers nats.ErrKeyNotFound, as a session that never had one does.
func (s *State) ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error) {
	key, err := native.FanoutBehindKey(slice, session)
	return readKey(ctx, s, key, err, native.DecodeFanoutBehind)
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
