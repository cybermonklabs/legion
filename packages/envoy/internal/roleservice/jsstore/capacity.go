package jsstore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Capacity reads one store's free room at its stream leader. It captures the stream's identity
// and creation time for the life of attempt, and refuses a reading of another history.
type Capacity struct {
	connection *connection
	stream     string
	streamID   string
	created    time.Time
}

// NewCapacity binds an existing stream's capacity reads for the life of attempt. conn must use
// NoReconnect and ReconnectBufSize(-1). It creates no stream and reserves no room.
func NewCapacity(attempt context.Context, conn *nats.Conn, stream string) (*Capacity, error) {
	captured, err := capture(attempt, conn)
	if err != nil {
		return nil, err
	}
	if err := literal(stream); err != nil {
		return nil, err
	}
	capacity := &Capacity{connection: captured, stream: stream}
	page, err := capacity.page(attempt)
	if err != nil {
		return nil, err
	}
	capacity.streamID, capacity.created = page.Config.Metadata[bus.StreamIDMetadataKey], page.Created
	if capacity.streamID == "" || capacity.created.IsZero() {
		return nil, fmt.Errorf("jsstore: stream %s has no %s metadata or created time", stream, bus.StreamIDMetadataKey)
	}
	return capacity, nil
}

func (c *Capacity) page(ctx context.Context) (streamPage, error) {
	ctx, done, err := c.connection.begin(ctx)
	if err != nil {
		return streamPage{}, err
	}
	defer done()
	page, err := c.connection.info(ctx, c.stream, "", 0)
	if err != nil {
		return streamPage{}, err
	}
	if err := c.connection.attempt.Err(); err != nil {
		return streamPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return streamPage{}, err
	}
	return page, nil
}

// FreeRoom returns the store's byte limit less its stored bytes, from one leader state read that
// also carries the identity this attempt captured. A store with no finite limit, a reading that
// omits either number, and a reading of another stream history are each unknown room, never free
// room: the caller keeps whatever hold it has.
func (c *Capacity) FreeRoom(ctx context.Context) (int64, error) {
	page, err := c.page(ctx)
	if err != nil {
		return 0, err
	}
	if id := page.Config.Metadata[bus.StreamIDMetadataKey]; id != c.streamID || !page.Created.Equal(c.created) {
		return 0, fmt.Errorf("jsstore: stream %s identity or creation changed from %s to %s during this attempt", c.stream, c.streamID, id)
	}
	if page.Config.MaxBytes == nil || page.State.Bytes == nil {
		return 0, fmt.Errorf("jsstore: stream %s state omits its byte limit or byte count", c.stream)
	}
	limit, stored := *page.Config.MaxBytes, *page.State.Bytes
	if limit <= 0 {
		return 0, fmt.Errorf("jsstore: stream %s states no finite byte limit", c.stream)
	}
	if stored > math.MaxInt64 {
		return 0, errors.New("jsstore: stream " + c.stream + " states more stored bytes than a signed count holds")
	}
	return limit - int64(stored), nil
}
