package rolestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	storeLimit       = 5 * time.Second
	unavailableAfter = 500 * time.Millisecond
	leaderTry        = unavailableAfter + bus.LeaderAskLimit + 250*time.Millisecond
)

var errAnswered = errors.New("the hub has answered")

// Silent says whether err, of a question to a store, holds no word of the hub at all (bus.ErrUnanswered), or only
// its word that JetStream has no meta leader (error 10008). Every other error is a sign, also one that this package
// does not know and that of a program without any connection. So is a silence that came after an answer: no
// responders, a refusal, a server that is not the stream's leader, or the answer to another question.
func Silent(err error) bool {
	if errors.Is(err, errAnswered) || errors.Is(err, bus.ErrStreamAnswered) {
		return false
	}
	if code, answered := bus.APIErrorCode(err); answered {
		return code == int(nats.JSErrCodeJetStreamNotAvailable)
	}
	return errors.Is(err, bus.ErrUnanswered)
}

func atLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(bus.ShareLeaderAsks(ctx), storeLimit)
	defer cancel()
	var answer error
	noting := func(ctx context.Context) (T, error) {
		value, err := ask(ctx)
		if err != nil && !bus.BucketMissing(err) && !Silent(err) {
			answer = err
		}
		return value, err
	}
	value, err := bus.AskLeader(ctx, func(ctx context.Context) (T, error) { return untilAnswered(ctx, noting) })
	switch {
	case answer != nil && Silent(err):
		err = fmt.Errorf("%w, though %w: %w", err, errAnswered, answer)
	case answer == nil && !Silent(err) && errors.Is(err, context.DeadlineExceeded):
		err = fmt.Errorf("the time ended between two questions, and %w: %w", bus.ErrUnanswered, err)
	}
	return value, err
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

func streamInfo(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamInfo, error) {
	info, err := askStreamInfo(ctx, conn, stream)
	eventline.APIError("streamInfo", "STREAM.INFO", err)
	return info, err
}

func askStreamInfo(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamInfo, error) {
	info, err := atLeader(ctx, func(ctx context.Context) (jetstream.StreamInfo, error) {
		return bus.AskTwice(func() (jetstream.StreamInfo, error) {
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
			if err := bus.RefuseOtherStream(stream, answer.Config.Name); err != nil {
				return jetstream.StreamInfo{}, err
			}
			return answer.StreamInfo, bus.AnsweredByLeader(answer.Cluster, answer.Config.Replicas)
		})
	})
	if err != nil {
		return jetstream.StreamInfo{}, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return info, nil
}
