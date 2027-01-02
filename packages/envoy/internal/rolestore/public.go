package rolestore

import (
	"context"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// PrivateOn opens the list of private projects on the servers of conn. Each call of the function that it gives reads the
// whole list, and names every project that the role service takes for private. A list that is not whole is an error.
func PrivateOn(ctx context.Context, conn *nats.Conn, logger *slog.Logger) (func(context.Context) ([]string, error), error) {
	list, err := openBucket(ctx, conn, bus.PrivateProjectsBucket, nil, logger)
	if err != nil {
		return nil, err
	}
	all := &projects{list: list, logger: logger, kept: map[string]judged{}}
	return all.Private, nil
}
