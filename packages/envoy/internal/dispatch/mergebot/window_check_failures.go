package mergebot

import (
	"context"
	"strings"
)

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
