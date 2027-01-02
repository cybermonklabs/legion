package state

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const lossWriter = "fanout_loss"

// ReadSign reads the slice's note of a loss sign from the bucket leader and returns its revision.
func (s *State) ReadSign(ctx context.Context, slice int) (native.FanoutSign, uint64, error) {
	key, err := native.FanoutSignKey(slice)
	return readKey(ctx, s.entry, key, err, native.DecodeFanoutSign)
}

// WriteSign notes a loss sign under the slice's answered owner claim.
func (s *State) WriteSign(ctx context.Context, slice int, sign native.FanoutSign, owner Owner) (Answer, error) {
	key, err := native.FanoutSignKey(slice)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	body, err := sign.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	w, err := underClaim(write{key: key, body: body}, slice, owner)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	return s.write(ctx, w)
}

// DeleteSign ends the slice's note on the revision at which its reader judged it, so that a sign noted
// since stays.
func (s *State) DeleteSign(ctx context.Context, slice int, revision uint64) (Answer, error) {
	key, err := native.FanoutSignKey(slice)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	if revision == 0 {
		return Answer{Outcome: Unknown}, errors.New("state: the end of a sign requires the revision it was read at")
	}
	return s.write(ctx, write{key: key, condition: key, revision: revision, ended: true})
}

// ReadLoss reads the loss value of store, native.FanoutLossStoreLog or native.FanoutLossStoreMailboxes,
// from the bucket leader and returns its revision.
func (s *State) ReadLoss(ctx context.Context, store string) (native.FanoutLoss, uint64, error) {
	key, err := native.FanoutLossKey(store)
	return readKey(ctx, s.entry, key, err, native.DecodeFanoutLoss)
}

// WriteLoss replaces store's loss value on its read revision. Revision zero is the first write, which goes
// through bus.CreateIfAbsent: a server can list a value that it cannot read, and a create over it would
// draw a second value for one identity. The guard's errors, bus.ErrSubjectExists and
// bus.ErrUnreadableSubject among them, are returned as they are.
func (s *State) WriteLoss(ctx context.Context, store string, loss native.FanoutLoss, revision uint64) (Answer, error) {
	key, err := native.FanoutLossKey(store)
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	body, err := loss.Encode()
	if err != nil {
		return Answer{Outcome: Unknown}, err
	}
	w := write{key: key, condition: key, revision: revision, body: body}
	defer s.lock(w)()
	if revision != 0 {
		return s.writeLocked(ctx, w)
	}
	if answer, err := s.settle(ctx, w); err != nil || answer.Outcome == Stored {
		return answer, err
	}
	var answer Answer
	api := bus.JetStreamAPI{Requests: s.js.Conn(), Prefix: s.js.Options().APIPrefix}
	_, err = bus.CreateIfAbsent(ctx, api, "KV_"+s.kv.Bucket(), s.subject(key), lossWriter, func(ctx context.Context, expected uint64) (Answer, error) {
		w.revision = expected
		var err error
		answer, err = s.send(ctx, w)
		return answer, err
	})
	return answer, err
}
