package mergebot

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func rulesetCutOver(s mergewindow.Snapshot) bool {
	return s.Rules.Read && !s.Rules.MergeQueue && slices.Contains(s.Rules.CheckApps[checknames.MergeBotCheck], mergewindow.MergeBotApp)
}

func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot) && b.Writes != nil
}
