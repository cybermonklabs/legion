package rolestore

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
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

// FollowAfter is Follow in a process that has seen the lease older of key, and whose copy still has it.
func FollowAfter(ctx context.Context, leases *Bucket, key string, older []byte, revision uint64) (all func(context.Context) (map[string][]byte, error), end func(), err error) {
	seen := NewSeen(time.Now)
	if err := seen.ask(key)(revision, older); err != nil {
		return nil, nil, err
	}
	leases.memory = seen
	held, err := follow(ctx, leases, seen, slog.Default())
	if err != nil {
		return nil, nil, err
	}
	held.Apply(kvwatch.Entry{Key: key, Value: older, Revision: revision, Op: kvwatch.OpPut}, kvwatch.Read{})
	return held.All, held.end, nil
}

type passing struct {
	*heldLeases
	over func(value []byte) bool
}

func (p passing) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if !p.over(entry.Value) {
		p.heldLeases.Apply(entry, read)
	}
}

// FollowPassing is Follow with a watch that does not bring the values that over names, as a server does that passes
// over a record it cannot load.
func FollowPassing(ctx context.Context, leases *Bucket, over func(value []byte) bool) (all func(context.Context) (map[string][]byte, error), end func(), err error) {
	seen := NewSeen(time.Now)
	leases.memory = seen
	held, err := follow(ctx, leases, seen, slog.Default())
	if err != nil {
		return nil, nil, err
	}
	held.end()
	held.watcher = kvwatch.New("role leases", leases.kv, passing{held, over})
	return held.All, held.end, held.watcher.Rewatch(ctx, leases.conn)
}
