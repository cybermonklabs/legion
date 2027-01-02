package rolestore

import (
	"context"
	"log/slog"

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

// Follow copies the leases as Open does, and has seen none yet.
func Follow(ctx context.Context, leases *Bucket) (all func(context.Context) (map[string][]byte, error), end func(), err error) {
	held, err := follow(ctx, leases, "", &SeenLeases{}, slog.Default())
	return held.All, held.end, err
}

// LastHolderMark reads the role's last mark on conn as holderMarks.Last does.
func LastHolderMark(ctx context.Context, conn *nats.Conn, role string) (roleservice.HolderMark, error) {
	return holderMarks{conn: conn}.Last(ctx, role)
}

// HolderMarkRefusal is what a refused write of a mark of a holder answers, as holderMarks.Write maps it.
func HolderMarkRefusal(subject string, after uint64, err error) error {
	return holderMarkRefusal(subject, after, err)
}

// MarkOf reads a delivery of the reader consumer as the mark on subject, as holderMarks.Last does.
func MarkOf(delivered *nats.Msg, consumer, subject string) (roleservice.HolderMark, error) {
	return markOf(delivered, consumer, subject)
}
