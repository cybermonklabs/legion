package rolestore

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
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

// ChangeGroupAt is ChangeGroup by another clock.
func ChangeGroupAt(ctx context.Context, conn *nats.Conn, now func() time.Time, key string, change GroupChange) (GroupWrite, error) {
	return groupWriter{conn, now}.change(ctx, key, change)
}

// Follow copies the leases as Open does, and has seen none yet.
func Follow(ctx context.Context, leases *Bucket) (all func(context.Context) (map[string][]byte, error), end func(), err error) {
	held, err := follow(ctx, leases, NewSeen(time.Now), slog.Default())
	return held.All, held.end, err
}
