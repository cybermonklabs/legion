package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// MergeBotApp is the GitHub App Dispatch posts merge-bot from, legion-implementer: the cutover's
// ruleset takes merge-bot from this App alone (its integration_id).
const MergeBotApp int64 = 5341240

// rulesetCutOver is whether the rules GitHub applies to s's default branch, as the window's last
// complete read of them found them (mergewindow.Snapshot.Rules), make the bot the one merger:
// they require merge-bot from MergeBotApp alone and hold no merge_queue rule. Until merge-bot is
// required from that App, a merge by anyone else passes, and while a merge_queue rule applies,
// GitHub merges through its queue; so before the cutover's write, and after a rollback's, land
// mode posts no merge-bot check and merges nothing, whatever the order of the mode change and the
// write. Rules no read recorded are not cut over.
func rulesetCutOver(s mergewindow.Snapshot) bool {
	return s.Rules.Read && !s.Rules.MergeQueue && slices.Contains(s.Rules.CheckApps[mergewindow.BotCheckRunName], MergeBotApp)
}

// landingAllowed is whether land mode may post a merge-bot check or merge in repo now: the rules of
// the window read the bot last took for repo are cut over (rulesetCutOver), and the bot's writes
// post as MergeBotApp, the one App those rules take merge-bot from. A repository with no such read
// is not. The passed staging stays in flight meanwhile, and the group the bot records says why
// where the rules are the cause (WaitsRulesetNotCutOver); writes of another App are logged once
// for each App, since every merge they made would be refused, and the bot asks twice a step.
func (b *Bot) landingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	if !judged || !rulesetCutOver(seen.snapshot) || b.Writes == nil {
		return false
	}
	app := b.Writes.App()
	if app == MergeBotApp {
		delete(b.otherApp, repo)
		return true
	}
	if b.otherApp[repo] != app {
		if b.otherApp == nil {
			b.otherApp = map[string]int64{}
		}
		b.otherApp[repo] = app
		b.log().Warn("dispatch: merge bot: land mode posts and merges nothing: its writes post as another App than the one the rules take merge-bot from",
			"repo", repo, "app", app, "rules_app", MergeBotApp)
	}
	return false
}
