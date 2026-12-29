package mergebot

import "context"

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member) string { return landMessage(s, m) }

// HasLandTrailersForTest checks the run and ordered members used to confirm a squash.
func HasLandTrailersForTest(ctx context.Context, message, run string, members ...Member) (bool, error) {
	return hasLandTrailers(ctx, message, run, false, members...)
}
