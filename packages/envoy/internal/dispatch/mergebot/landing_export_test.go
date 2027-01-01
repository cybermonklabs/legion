package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

// Drain is the mode of a drain whose id is id.
func Drain(id string) string { return ModeDrain + ":" + id }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member, urgent bool) string { return landMessage(s, urgent, m) }

// HasLandTrailersForTest checks the run and ordered members used to confirm a squash.
func HasLandTrailersForTest(ctx context.Context, message, run string, members ...Member) (bool, error) {
	return hasLandTrailers(ctx, message, run, false, members...)
}

// HandChainOfForTest is handChainOf: the numbers of unit and of the layers made by hand above it,
// bottom first, as the landing makes them a GitHub stack.
func HandChainOfForTest(unit []Member, prs map[int]mergewindow.PullRequest) []int {
	return handChainOf(unit, prs)
}
