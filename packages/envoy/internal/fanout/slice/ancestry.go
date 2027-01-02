package slice

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Losses reads the stores' loss values; *state.State is one.
type Losses interface {
	ReadLoss(ctx context.Context, store string) (native.FanoutLoss, uint64, error)
}

// ReadLogAncestry reads the log's present identity and what the log says of the one before. Take has settled the
// loss value before it asks for any entry.
func ReadLogAncestry(ctx context.Context, log *look.StreamLeader, losses Losses) (look.Ancestry, error) {
	s := &lossOf{name: native.FanoutLossStoreLog, leader: log}
	if err := s.readInfo(ctx); err != nil {
		return look.Ancestry{}, err
	}
	key, _, err := losses.ReadLoss(ctx, s.name)
	return s.under(key).Ancestry, err
}

// DecodeList reads the message of a list entry, with its number and its stored time.
func DecodeList(lists ListDecoder, m route.Message) (StoredList, error) { return decodeList(lists, m) }
