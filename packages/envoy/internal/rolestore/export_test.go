package rolestore

import (
	"context"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
)

// OpenBucket opens one bucket as Open does, and counts no signal.
func OpenBucket(ctx context.Context, conn *nats.Conn, bucket string) (*Bucket, error) {
	return openBucket(ctx, conn, bucket, nil, slog.Default())
}

// ProjectsIn reads the private projects in list as Open does, and has judged none yet.
func ProjectsIn(list *Bucket) roleservice.Projects {
	return &projects{list: list, logger: slog.Default(), kept: map[string]judged{}}
}

// AtLeader asks as every read of the stores does.
func AtLeader[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	return atLeader(ctx, ask)
}
