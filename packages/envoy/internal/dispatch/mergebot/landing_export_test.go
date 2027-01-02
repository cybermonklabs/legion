package mergebot

import (
	"context"
	"time"
)

func RestartForTest(b *Bot) {
	b.swept, b.sweep, b.landingClocks, b.stagingClaims, b.startHolds, b.compareAfter, b.comparedLast = nil, nil, nil, nil, nil, nil, nil
	b.sweepMissed = nil
}

// StagingClaimForTest makes at the claim of repo's staging step that b wrote last, for a test that moves
// b's own claim back in time.
func StagingClaimForTest(b *Bot, repo string, at time.Time) {
	if b.stagingClaims == nil {
		b.stagingClaims = map[string]time.Time{}
	}
	b.stagingClaims[repo] = at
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
