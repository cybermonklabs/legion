package kvpublish

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
)

// Once publishes value under the message id, without a condition, and takes no acknowledgement but that of stream. The
// stream stores a repeat of the id only once, and answers it with the number of the first one, for as long as its
// window for duplicates lasts.
func Once(ctx context.Context, conn *nats.Conn, stream, subject, id string, value []byte) (uint64, error) {
	if id == "" {
		return 0, fmt.Errorf("publish to %s: a message that is stored once needs a message id", subject)
	}
	return publish(ctx, conn, stream, 0, &nats.Msg{Subject: subject, Data: value, Header: nats.Header{nats.MsgIdHdr: []string{id}}})
}
