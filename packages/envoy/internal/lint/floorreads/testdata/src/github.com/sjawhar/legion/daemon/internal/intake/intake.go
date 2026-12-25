package intake

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func readAbove(ctx context.Context, stream jetstream.Stream, after uint64, filter string) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, after+1, jetstream.WithGetMsgSubject(filter)) // allowed read
}

func sequenceAt(since time.Time) ([]byte, error) {
	return json.Marshal(struct {
		StartTime time.Time `json:"start_time"` // allowed read
		NoHeader  bool      `json:"no_hdr"`
	}{since.UTC(), true})
}

func consume(ctx context.Context, stream jetstream.Stream, after uint64, filter string) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, after+1, jetstream.WithGetMsgSubject(filter)) // want `jetstream.WithGetMsgSubject names a stored-message read by subject`
}

type reader struct {
	stream jetstream.Stream
}

func (r *reader) readAbove(ctx context.Context, after uint64, filter string) (*jetstream.RawStreamMsg, error) {
	return r.stream.GetMsg(ctx, after+1, jetstream.WithGetMsgSubject(filter)) // want `jetstream.WithGetMsgSubject names a stored-message read by subject`
}

func messageAt(ctx context.Context, stream jetstream.Stream, seq uint64) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, seq)
}
