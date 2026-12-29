package marks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	answersWithin = 5 * time.Second
	triesWhenLate = 2
)

func within[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, answersWithin)
	defer cancel()
	return call(ctx)
}

type line struct {
	mu     sync.Mutex
	open   int
	isLate bool
}

func (l *line) enters() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.isLate && l.open >= triesWhenLate {
		return false
	}
	l.open++
	return true
}

func (l *line) leaves(isLate bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open--
	l.isLate = isLate
}

func through[T any](ctx context.Context, l *line, call func(context.Context) (T, error)) (answer T, err error) {
	if !l.enters() {
		return answer, fmt.Errorf("not asked, since the last call of its kind got no answer: %w", context.DeadlineExceeded)
	}
	return within(ctx, func(ctx context.Context) (T, error) {
		answer, err := call(ctx)
		l.leaves(err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded))
		return answer, err
	})
}

// calls are what one class of work reads and writes. Each class has lines of its own, so a call that hangs in one
// class keeps no other class from asking.
type calls struct {
	slice   Slice
	records Records
	store   Store
}

func boundedCalls(slice Slice, records Records, store Store) calls {
	return calls{&boundedSlice{Slice: slice}, &boundedRecords{records: records}, &boundedStore{store: store}}
}

type boundedSlice struct {
	Slice
	logEnd, firstHeld, lastOfList, stored, write line
}

func (b *boundedSlice) LogEnd(ctx context.Context) (Position, error) {
	return through(ctx, &b.logEnd, b.Slice.LogEnd)
}

func (b *boundedSlice) FirstHeld(ctx context.Context) (marks.Copy, error) {
	return through(ctx, &b.firstHeld, b.Slice.FirstHeld)
}

func (b *boundedSlice) LastOfList(ctx context.Context, session string) (List, error) {
	return through(ctx, &b.lastOfList, func(ctx context.Context) (List, error) { return b.Slice.LastOfList(ctx, session) })
}

func (b *boundedSlice) Stored(ctx context.Context, key string) (markstore.Value, error) {
	return through(ctx, &b.stored, func(ctx context.Context) (markstore.Value, error) { return b.Slice.Stored(ctx, key) })
}

func (b *boundedSlice) Write(ctx context.Context, key string, data []byte, revision uint64) error {
	_, err := through(ctx, &b.write, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, b.Slice.Write(ctx, key, data, revision)
	})
	return err
}

type boundedRecords struct {
	records       Records
	record, moves line
}

func (b *boundedRecords) Record(ctx context.Context, session string) (Record, error) {
	return through(ctx, &b.record, func(ctx context.Context) (Record, error) { return b.records.Record(ctx, session) })
}

func (b *boundedRecords) IsServedByListener(ctx context.Context, session string) (bool, error) {
	return through(ctx, &b.moves, func(ctx context.Context) (bool, error) { return b.records.IsServedByListener(ctx, session) })
}

type boundedStore struct {
	store     Store
	read, end line
}

func (b *boundedStore) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	return through(ctx, &b.read, func(ctx context.Context) (markstore.Reading, error) { return b.store.Read(ctx, owner, session) })
}

func (b *boundedStore) End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	return through(ctx, &b.end, func(ctx context.Context) (uint64, error) { return b.store.End(ctx, at, reason, when) })
}
