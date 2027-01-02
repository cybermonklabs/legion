package rolestore

import (
	"context"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

// PublicOn says of each project whether it is public, by the list of private projects on the servers of conn and by the rules
// of the role service: rolelease.Unknown without an answer, or while the list is not whole. It answers until ctx ends.
func PublicOn(ctx context.Context, conn *nats.Conn, logger *slog.Logger) (rolelease.Public, error) {
	list, err := openBucket(ctx, conn, bus.PrivateProjectsBucket, nil, logger)
	if err != nil {
		return nil, err
	}
	all := &projects{list: list, logger: logger, kept: map[string]judged{}}
	return func(project string) rolelease.Answer { return all.Public(ctx, project) }, nil
}
