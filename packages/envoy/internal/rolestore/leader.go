package rolestore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	storeLimit = 5 * time.Second
	leaderTry  = storeLimit / 4
)

func atLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(bus.ShareLeaderAsks(ctx), storeLimit)
	defer cancel()
	return bus.AskLeader(ctx, func(ctx context.Context) (T, error) { return untilAnswered(ctx, ask) })
}

func untilAnswered[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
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

func streamInfo(ctx context.Context, conn *nats.Conn, stream, subjects string) (jetstream.StreamInfo, error) {
	request, err := json.Marshal(struct {
		Subjects string `json:"subjects_filter,omitempty"`
	}{subjects})
	if err != nil {
		return jetstream.StreamInfo{}, err
	}
	info, err := atLeader(ctx, func(ctx context.Context) (jetstream.StreamInfo, error) {
		return bus.AskTwice(func() (jetstream.StreamInfo, error) {
			reply, err := onConn{conn}.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, request)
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
				eventline.APIError("streamInfo", "STREAM.INFO", answer.Error)
				return jetstream.StreamInfo{}, answer.Error
			}
			if err := bus.AnsweredByLeader(answer.Cluster, answer.Config.Replicas); err != nil {
				return jetstream.StreamInfo{}, err
			}
			if err := bus.RefuseCrossed(stream, answer.Config.Name); err != nil {
				return jetstream.StreamInfo{}, err
			}
			return answer.StreamInfo, bus.RefuseCrossed(subjects, slices.Collect(maps.Keys(answer.State.Subjects))...)
		})
	})
	if err != nil {
		return jetstream.StreamInfo{}, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return info, nil
}
