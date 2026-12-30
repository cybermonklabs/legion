package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// rulesetCutOver reports whether the rules of the default branch, as the copy of its rulesets
// gives them, let the bot land: they were read, hold no merge_queue rule, require merge-bot from
// the bot's App alone, and allow squash where they name merge methods.
func rulesetCutOver(s mergewindow.Snapshot) bool {
	apps := s.Rules.CheckApps[checknames.MergeBotCheck]
	squash := s.Rules.MergeMethods == nil || slices.Contains(s.Rules.MergeMethods, "squash")
	return s.Rules.Read && !s.Rules.MergeQueue && len(apps) == 1 && apps[0] == mergewindow.MergeBotApp && squash
}

func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot) && b.Writes != nil
}
