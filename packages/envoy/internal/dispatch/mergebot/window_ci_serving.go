package mergebot

import (
	"context"
	"strings"
	"sync"
	"time"
)

type windowCIServingKey struct{}

func withWindowCIServing(ctx context.Context, event bool) context.Context {
	return context.WithValue(ctx, windowCIServingKey{}, event)
}

// WindowCIServingOf is whether the merge bot's read of a pull request that ctx carries read its head
// in the event serving mode, and ok false where ctx carries no such read.
func WindowCIServingOf(ctx context.Context) (event, ok bool) {
	event, ok = ctx.Value(windowCIServingKey{}).(bool)
	return event, ok
}

type windowReceiptReadStartKey struct{}

type windowReceiptReadStart struct {
	once  sync.Once
	start time.Time
}

// WindowReceiptReadStart uses the first database clock reading for the results
// read of one merge-bot judgement. Each issue still reads its own checked
// snapshot. Outside that judgement, a results read keeps its own start.
func WindowReceiptReadStart(ctx context.Context, started time.Time) time.Time {
	read, _ := ctx.Value(windowReceiptReadStartKey{}).(*windowReceiptReadStart)
	if read == nil || started.IsZero() {
		return started
	}
	read.once.Do(func() { read.start = started })
	return read.start
}

type windowCheckFailuresKey struct{}

type windowCheckFailures struct {
	repo, head string
	names      []string
}

// WithWindowCheckFailures carries the failures the window read from its current CI view.
func WithWindowCheckFailures(ctx context.Context, repo, head string, names []string) context.Context {
	return context.WithValue(ctx, windowCheckFailuresKey{}, windowCheckFailures{repo, head, names})
}

// WindowCheckFailuresAt reads those failures only at the matching repository and head.
func WindowCheckFailuresAt(ctx context.Context, repo, head string) []string {
	failures, _ := ctx.Value(windowCheckFailuresKey{}).(windowCheckFailures)
	if failures.head != head || !strings.EqualFold(failures.repo, repo) {
		return nil
	}
	return failures.names
}
