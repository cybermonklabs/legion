package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// rulesetCutOver is whether the rules GitHub applies to s's default branch, as the window's last
// complete read of them found them (mergewindow.Snapshot.Rules), make the bot the one merger:
func rulesetCutOver(s mergewindow.Snapshot) bool {
	return s.Rules.Read && !s.Rules.MergeQueue && slices.Contains(s.Rules.CheckApps[checknames.MergeBotCheck], mergewindow.MergeBotApp)
}

// landingAllowed is whether land mode may post a merge-bot check or merge in repo now: the rules of
// the window read the bot last took for repo are cut over (rulesetCutOver). A repository with no
// such read is not. The passed staging stays in flight meanwhile, and the group the bot records
// says why where the rules are the cause (WaitsRulesetNotCutOver).
func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot) && b.Writes != nil
}
