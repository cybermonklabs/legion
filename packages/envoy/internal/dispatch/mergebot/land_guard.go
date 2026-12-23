package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const MergeBotApp int64 = 5341240

func rulesetCutOver(s mergewindow.Snapshot) bool {
	return s.Rules.Read && !s.Rules.MergeQueue && slices.Contains(s.Rules.CheckApps[checknames.MergeBotCheck], MergeBotApp)
}

func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot) && b.Writes != nil
}
