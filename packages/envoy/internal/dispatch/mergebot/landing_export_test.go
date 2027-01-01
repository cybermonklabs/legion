package mergebot

import "context"

func RestartForTest(b *Bot) {
	b.swept, b.sweep, b.landingClocks, b.startHolds, b.compareAfter, b.comparedLast = nil, nil, nil, nil, nil, nil
}

// SweptForTest marks the start sweep of repo as done.
func SweptForTest(b *Bot, repo string) { b.swept = map[string]bool{repo: true} }

// WarnInactiveLandingsForTest is one step's warning about the landings that a mode leaves open.
func WarnInactiveLandingsForTest(ctx context.Context, b *Bot) { b.warnInactiveLandings(ctx, b.now()) }

// Drain is the mode of a drain whose id is id.
func Drain(id string) string { return ModeDrain + ":" + id }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member, urgent bool) string { return landMessage(s, urgent, m) }

// HasLandTrailersForTest checks the run and ordered members used to confirm a squash.
func HasLandTrailersForTest(ctx context.Context, message, run string, members ...Member) (bool, error) {
	return hasLandTrailers(ctx, message, run, false, members...)
}
