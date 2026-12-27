package rolestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// leaderTry is how long one read waits for a stream's leader before it asks again, and how long a write
// waits for its answer.
const leaderTry = time.Second

// atLeader asks a stream's leader until it answers or ctx ends. A stream without a leader gives no
// answer at all, so one lost answer would otherwise use up the whole act. It is for reads alone: a write
// whose answer is lost may have landed.
func atLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	for {
		try, cancel := context.WithTimeout(ctx, leaderTry)
		value, err := ask(try)
		silent := err != nil && try.Err() != nil
		cancel()
		if !silent || ctx.Err() != nil {
			return value, err
		}
	}
}

// onConn sends each request on this connection, also if its client has another one by now, and names a
// right that is missing.
type onConn struct{ conn *nats.Conn }

func (c onConn) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, c.conn, subject, data)
}

// streamInfo is what the stream's leader says about it, with the leader's clock.
func streamInfo(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamInfo, error) {
	info, err := atLeader(ctx, func(ctx context.Context) (jetstream.StreamInfo, error) {
		reply, err := onConn{conn}.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, nil)
		if err != nil {
			return jetstream.StreamInfo{}, err
		}
		var answer struct {
			jetstream.StreamInfo
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return jetstream.StreamInfo{}, err
		}
		if answer.Error != nil {
			return jetstream.StreamInfo{}, answer.Error
		}
		cluster := answer.Cluster
		if cluster == nil || cluster.Leader == "" || slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
			return peer.Name == cluster.Leader
		}) {
			return jetstream.StreamInfo{}, errors.New("the server that answered does not lead it")
		}
		return answer.StreamInfo, nil
	})
	if err != nil {
		return jetstream.StreamInfo{}, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return info, nil
}
