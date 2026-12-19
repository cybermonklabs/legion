package mergebot

import (
	"context"
	"sync"
)

// sweep keeps the reads one record of an evaluation makes once for all the pull requests whose
// results it reads (WithSweep, Once): a read that names no pull request answers each of them alike.
type sweep struct {
	mu   sync.Mutex
	kept map[string]any
}

type sweepKey struct{}

// WithSweep is ctx carrying a new, empty keep of reads for Once: the bot gives each record of an
// evaluation one, so a read that names no pull request is made once in that record.
func WithSweep(ctx context.Context) context.Context {
	return context.WithValue(ctx, sweepKey{}, &sweep{kept: map[string]any{}})
}

// Once answers what read answered the first time key was read under ctx's keep (WithSweep), and
// calls read again only while it answers an error. With no keep in ctx it calls read each time, so
// a reader outside the bot's record, such as a route, reads as it always does.
func Once[V any](ctx context.Context, key string, read func() (V, error)) (V, error) {
	kept, _ := ctx.Value(sweepKey{}).(*sweep)
	if kept == nil {
		return read()
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if value, ok := kept.kept[key]; ok {
		return value.(V), nil
	}
	value, err := read()
	if err == nil {
		kept.kept[key] = value
	}
	return value, err
}
