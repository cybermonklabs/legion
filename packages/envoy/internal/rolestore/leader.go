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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const (
	leaderTry  = time.Second
	storeLimit = 5 * time.Second
)

func atLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	limit, _ := ctx.Deadline()
	for {
		try, end := context.WithTimeout(ctx, leaderTry)
		deadline, _ := try.Deadline()
		value, err := ask(try)
		end()
		silent := err != nil && !time.Now().Before(deadline)
		if !silent || !deadline.Before(limit) {
			return value, err
		}
	}
}

type onConn struct{ conn *nats.Conn }

func (c onConn) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, c.conn, subject, data)
}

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
		if cluster == nil || cluster.Leader == "" || answer.Config.Replicas > 1 && cluster.LeaderSince == nil || slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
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
