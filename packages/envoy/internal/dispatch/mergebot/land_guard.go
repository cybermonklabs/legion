package mergebot

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// rulesetCutOver reports whether rules, the rules of the default branch, let the bot land: they
// were read, hold no merge_queue rule, require merge-bot from the bot's App alone, and allow squash
// where they name merge methods.
func rulesetCutOver(rules mergewindow.BranchRules) bool {
	apps := rules.CheckApps[checknames.MergeBotCheck]
	squash := rules.MergeMethods == nil || slices.Contains(rules.MergeMethods, "squash")
	return rules.Read && !rules.MergeQueue && len(apps) == 1 && apps[0] == mergewindow.MergeBotApp && squash
}

// judgedLandingAllowed reports whether the window's last judgment of repo let the bot land: the rules
// it judged under let the bot land (rulesetCutOver) and the bot can write. It reads nothing, so the
// bot's steps that only consider a landing (the sweep of unmerged checks, the hold of a stack merge
// in doubt, the choice to try a passed staging) make no call.
func (b *Bot) judgedLandingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot.Rules) && b.Writes != nil
}

// landingRulesCurrent reports whether the rules GitHub applies to repo's default branch now are the
// ones seen, the judgment a landing acts on, was judged under, and let the bot land (currentRules,
// rulesetCutOver). The landing's guard asks it after the merge call's grant is taken and before
// each merge-bot post and each merge (captureLandingGuard), so only a step that is about to write
// reads the rules. Each ask reads them again: a change after the first post of a landing (a
// cutover rolled back) stops the next post and the merge. A read GitHub answers 304 costs no rate
// limit.
func (b *Bot) landingRulesCurrent(ctx context.Context, repo string, seen evaluated) bool {
	b.forgetRules(repo)
	rules, current := b.currentRules(ctx, repo, seen)
	return current && rulesetCutOver(rules)
}

// stepRules is the bot's read of the rules of one repository's default branch during one step.
type stepRules struct {
	rules mergewindow.GitHubReadinessRules
	err   error
}

var errNoDefaultBranch = errors.New("the judged snapshot names no default branch")

// currentRules answers the rules of repo's default branch where they are the ones that seen, the
// window's judgment the bot acts on, was judged under, and false where they are not. Before it
// starts a staging, the bot reads them again (Rules), once per step, and before each write of a
// landing (landingRulesCurrent): a read that fails is unknown, so the bot starts and lands nothing;
// rules whose Version differs from the judged ones changed since the judgment, so the bot waits for
// the window to judge again under them. A bot with no reader of the rules (Rules nil) holds them
// never current, and a judgment that read no rules answers false.
func (b *Bot) currentRules(ctx context.Context, repo string, seen evaluated) (mergewindow.BranchRules, bool) {
	judged := seen.snapshot.Rules
	if !judged.Read {
		b.noticeRules(repo, "unread "+strconv.FormatUint(seen.sequence, 10), func(log *slog.Logger) {
			log.Info("dispatch: merge bot starts and lands nothing: the window judged without the rules of the default branch",
				"repo", repo)
		})
		return mergewindow.BranchRules{}, false
	}
	if b.Rules == nil {
		b.noticeRules(repo, "no reader", func(log *slog.Logger) {
			log.Warn("dispatch: merge bot starts and lands nothing: it has no reader of the rules of the default branch",
				"repo", repo)
		})
		return mergewindow.BranchRules{}, false
	}
	branch := seen.snapshot.DefaultBranch
	read := b.stepRead(ctx, repo, branch)
	live := read.rules.Checks
	switch {
	case read.err != nil:
		b.noticeRules(repo, "failed", func(log *slog.Logger) {
			log.Warn("dispatch: merge bot starts and lands nothing: the rules of the default branch could not be read",
				"repo", repo, "branch", branch, "error", read.err)
		})
		return mergewindow.BranchRules{}, false
	case !live.Read || read.rules.Ref != branch || live.Version != judged.Version:
		b.noticeRules(repo, "changed "+judged.Version+" "+live.Version, func(log *slog.Logger) {
			log.Info("dispatch: merge bot waits for the window's next judgment: the rules of the default branch changed since it judged",
				"repo", repo, "branch", branch, "judged_version", judged.Version, "version", live.Version)
		})
		return mergewindow.BranchRules{}, false
	}
	b.noticeRules(repo, "", nil)
	return live, true
}

// stepRead reads the rules of repo's branch once per step (forgetRules starts a step).
func (b *Bot) stepRead(ctx context.Context, repo, branch string) *stepRules {
	if read, held := b.rulesRead[repo]; held {
		return read
	}
	read := &stepRules{err: errNoDefaultBranch}
	if branch != "" {
		read.rules, read.err = b.Rules.ReadBranchRules(ctx, repo, branch)
	}
	if b.rulesRead == nil {
		b.rulesRead = map[string]*stepRules{}
	}
	b.rulesRead[repo] = read
	return read
}

// noticeRules logs why the bot does not act on repo's rules, once for each reason in a row: a
// reason that holds for many steps logs once, and an empty reason (the rules are current) clears it.
func (b *Bot) noticeRules(repo, reason string, emit func(*slog.Logger)) {
	if b.rulesNoticed[repo] == reason {
		return
	}
	if b.rulesNoticed == nil {
		b.rulesNoticed = map[string]string{}
	}
	b.rulesNoticed[repo] = reason
	if emit != nil {
		emit(b.log())
	}
}

// forgetRules drops the step's read of repo's rules, so the next check reads them again.
func (b *Bot) forgetRules(repo string) {
	delete(b.rulesRead, repo)
}
