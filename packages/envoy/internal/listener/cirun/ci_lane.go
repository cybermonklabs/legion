// Package cirun keeps what the listener records of CI: the lane that holds each workflow event, the
// identity of the stream that holds the copies, and the repairs that Dispatch read from GitHub.
package cirun

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// LaneMetric counts the deliveries of the lane's events by their result.
const LaneMetric = "envoy_webhook_ci_lane_total"

const (
	ciEventsStreamFailedLine  = "CI events stream read or create failed; retrying"
	ciEventsStreamRefusedLine = "CI events stream refused by the NATS grant; retrying"
)

// LaneRow returns the lane's row of the topology table. It is false where the table declares none.
func LaneRow() (topology.Store, bool) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store, true
		}
	}
	return topology.Store{}, false
}

// OpenEventsStream makes the lane's stream as row declares it where the hub has none, and leaves one
// that differs as it is. Where an operator makes the streams it makes none, and returns a
// *bus.StoreNotMadeError for a missing one. Anything else it waits out.
func OpenEventsStream(ctx context.Context, conn reconcile.Requester, operatorMade bool, row topology.Store, logger *logging.Logger) error {
	if operatorMade {
		conn = &operatorMadeStreams{Requester: conn, readAnswers: map[string]error{}}
	}
	var notMade *bus.StoreNotMadeError
	step := ciEventsStreamStep(logger, row.Config().Replicas)
	step.Hooks = []startup.Hook{func(err error) bool { return errors.As(err, &notMade) }}
	var unanswered []reconcile.Change
	startup.Run(step, func() (struct{}, error) {
		return struct{}{}, ensureCIEventsStream(ctx, conn, row, logger, &unanswered)
	})
	if notMade != nil {
		return notMade
	}
	return nil
}

func ciEventsStreamStep(logger *logging.Logger, declared int) startup.Step {
	stream := slog.String("stream", topology.CIEventsStream)
	failed := startup.Line{Msg: ciEventsStreamFailedLine, Attrs: []slog.Attr{stream}}
	return startup.Step{
		Logger:       logger,
		What:         []slog.Attr{stream},
		ClusterState: ciLaneClusterState,
		Copies:       slog.Int("declared_replicas", declared),
		GrantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{stream, slog.String("grant", startup.WebhookListenerGrant)}
		},
		GrantLine:   ciEventsStreamRefusedLine,
		Unreachable: failed,
		Other:       failed,
	}
}

const (
	streamCreatePrefix = "$JS.API.STREAM.CREATE."
	streamInfoPrefix   = "$JS.API.STREAM.INFO."
)

type operatorMadeStreams struct {
	reconcile.Requester
	readAnswers map[string]error
}

func (o *operatorMadeStreams) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if stream, ok := strings.CutPrefix(subject, streamCreatePrefix); ok {
		return nil, bus.MissingStore(stream, true, true, o.readAnswers[stream])
	}
	msg, err := o.Requester.RequestWithContext(ctx, subject, data)
	if stream, ok := strings.CutPrefix(subject, streamInfoPrefix); ok && err == nil {
		var answer struct {
			Error *reconcile.APIError `json:"error"`
		}
		if json.Unmarshal(msg.Data, &answer) == nil && answer.Error != nil {
			o.readAnswers[stream] = answer.Error
		}
	}
	return msg, err
}

func ciLaneClusterState(err error) (code int, ok bool) {
	var answer *reconcile.APIError
	if !errors.As(err, &answer) {
		return 0, false
	}
	return bus.ClusterStateAnswer(&nats.APIError{Code: answer.Code, ErrorCode: nats.ErrorCode(answer.ErrCode), Description: answer.Description})
}

func ensureCIEventsStream(ctx context.Context, conn reconcile.Requester, row topology.Store, logger *logging.Logger, unanswered *[]reconcile.Change) error {
	changes, differences, err := reconcile.CreateOnly(ctx, conn, row)
	stream := slog.String("stream", topology.CIEventsStream)
	made := func(change reconcile.Change) string {
		return "github ci lane: " + change.String() + " as its topology row declares it"
	}
	for _, change := range changes {
		*unanswered = slices.DeleteFunc(*unanswered, func(sent reconcile.Change) bool { return sent == change })
	}
	if err == nil {
		for _, sent := range *unanswered {
			if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
				return d.Stream == sent.Stream && d.Consumer == sent.Consumer
			}) {
				logger.Info(made(sent), stream, slog.Bool("create_answer_lost", true))
			}
		}
	}
	for _, change := range changes {
		logger.Info(made(change), stream)
	}
	if err != nil {
		var lost *reconcile.UnansweredCreate
		if errors.As(err, &lost) && !slices.Contains(*unanswered, lost.Change) {
			*unanswered = append(*unanswered, lost.Change)
		}
		return err
	}
	for _, difference := range differences {
		logger.Warn("github ci lane: "+difference.String()+"; the listener uses it as the hub holds it", stream)
	}
	return nil
}
