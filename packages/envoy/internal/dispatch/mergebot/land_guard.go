package mergebot

import (
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func rulesetCutOver(s mergewindow.Snapshot) bool {
	apps := s.Rules.CheckApps[checknames.MergeBotCheck]
	return s.Rules.Read && !s.Rules.MergeQueue && len(apps) == 1 && apps[0] == mergewindow.MergeBotApp
}

func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot) && b.Writes != nil
}
