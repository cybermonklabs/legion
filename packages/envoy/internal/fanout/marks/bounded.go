package marks

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// answersWithin is the deadline of each call that waits for a server. A call that gets no answer holds up its own mark
// and one worker until then.
const answersWithin = 5 * time.Second

// within makes call with that deadline.
func within[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, answersWithin)
	defer cancel()
	return call(ctx)
}

type boundedSlice struct{ Slice }

func (b boundedSlice) LogEnd(ctx context.Context) (Position, error) {
	return within(ctx, b.Slice.LogEnd)
}

func (b boundedSlice) FirstHeld(ctx context.Context) (marks.Copy, error) {
	return within(ctx, b.Slice.FirstHeld)
}

func (b boundedSlice) LastOfList(ctx context.Context, session string) (List, error) {
	return within(ctx, func(ctx context.Context) (List, error) { return b.Slice.LastOfList(ctx, session) })
}

func (b boundedSlice) Stored(ctx context.Context, key string) (markstore.Value, error) {
	return within(ctx, func(ctx context.Context) (markstore.Value, error) { return b.Slice.Stored(ctx, key) })
}

func (b boundedSlice) Write(ctx context.Context, key string, data []byte, revision uint64) error {
	_, err := within(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, b.Slice.Write(ctx, key, data, revision)
	})
	return err
}

type boundedRecords struct{ records Records }

func (b boundedRecords) Record(ctx context.Context, session string) (Record, error) {
	return within(ctx, func(ctx context.Context) (Record, error) { return b.records.Record(ctx, session) })
}

func (b boundedRecords) IsServedByListener(ctx context.Context, session string) (bool, error) {
	return within(ctx, func(ctx context.Context) (bool, error) { return b.records.IsServedByListener(ctx, session) })
}

type boundedStore struct{ store Store }

func (b boundedStore) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	return within(ctx, func(ctx context.Context) (markstore.Reading, error) { return b.store.Read(ctx, owner, session) })
}

func (b boundedStore) End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	return within(ctx, func(ctx context.Context) (uint64, error) { return b.store.End(ctx, at, reason, when) })
}
