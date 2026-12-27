package jsstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/rolelease"
)

// PutRolesFence puts only the lease bucket's plain roles-fence and returns its own fresh
// acknowledgement sequence. A changed stream history or ended attempt supplies no order.
func (b *Bucket) PutRolesFence(ctx context.Context) (uint64, error) {
	if b.bucket != rolelease.LeaseBucket {
		return 0, errors.New("jsstore: a role order fence requires the lease bucket")
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	before, err := b.Info(ctx)
	if err != nil {
		return 0, err
	}
	sequence, err := b.putPlainRolesFence(ctx)
	if err != nil {
		return 0, err
	}
	after, err := b.Info(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: role order fence history: %w", rolelease.ErrAnswerLost, err)
	}
	if before.StreamID != after.StreamID || !before.Created.Equal(after.Created) ||
		sequence <= before.LastSequence || sequence > after.LastSequence {
		return 0, fmt.Errorf("%w: role order fence does not belong to the observed stream history", rolelease.ErrAnswerLost)
	}
	if err := b.connection.active(ctx); err != nil {
		return 0, fmt.Errorf("%w: role order fence: %w", rolelease.ErrAnswerLost, err)
	}
	return sequence, nil
}

func (b *Bucket) putPlainRolesFence(ctx context.Context) (uint64, error) {
	answer, err := b.connection.request(ctx, &nats.Msg{Subject: b.subject(rolelease.RolesFenceKey)})
	if err != nil {
		return 0, fmt.Errorf("%w: roles fence put: %w", rolelease.ErrAnswerLost, err)
	}
	ack, err := decodeAck(answer.Data)
	if err != nil {
		return 0, err
	}
	if ack.Stream != b.stream || ack.Sequence == 0 || ack.Duplicate || ack.Batch != "" || ack.Count != 0 {
		return 0, fmt.Errorf("%w: inconsistent plain roles fence acknowledgement", rolelease.ErrAnswerLost)
	}
	if err := b.connection.active(ctx); err != nil {
		return 0, fmt.Errorf("%w: roles fence put: %w", rolelease.ErrAnswerLost, err)
	}
	return ack.Sequence, nil
}

func (c *connection) active(ctx context.Context) error {
	if err := c.attempt.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.conn.IsConnected() {
		return nats.ErrConnectionClosed
	}
	return nil
}
