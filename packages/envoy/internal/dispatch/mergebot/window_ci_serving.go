package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowCIServingKey struct{}

// WindowCIServing is the serving mode of the CI evidence the merge window read a pull request's head with.
type WindowCIServing struct {
	Repo  string
	Event bool
}

func withWindowCIServing(ctx context.Context, repo string, pull mergewindow.PullRequest) context.Context {
	return context.WithValue(ctx, windowCIServingKey{}, WindowCIServing{Repo: repo, Event: pull.EventCIEvidence})
}

// WindowCIServingOf is the serving mode ctx carries from the merge bot's read of a pull request, and
// false where ctx carries none.
func WindowCIServingOf(ctx context.Context) (WindowCIServing, bool) {
	serving, ok := ctx.Value(windowCIServingKey{}).(WindowCIServing)
	return serving, ok
}
