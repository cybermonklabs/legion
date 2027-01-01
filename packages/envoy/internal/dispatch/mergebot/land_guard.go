package mergebot

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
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
// bot's steps that only consider a new post or merge (a landing's next unit, the hold of a stack
// merge in doubt) make no call. Settling recorded merges and the sweep of unmerged checks do not ask
// it: a success the bot posted is taken back whatever the rules.
func (b *Bot) judgedLandingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot.Rules) && b.Writes != nil
}

// landingRulesCurrent reports whether the rules GitHub applies to repo's default branch now are the
// ones seen, the judgment a landing acts on, was judged under, and let the bot land (currentRules,
// rulesetCutOver). The landing's guard asks it after the merge call's grant is taken and before
// each merge-bot post and each merge (captureLandingGuard), so only a step that is about to write
// reads the rules. Each ask reads them again: a change after the first post of a landing (a
// cutover rolled back) stops the next post and the merge. After a read that failed, an ask before
// the retry time that failure stored takes the failure and sends no request (readRules). A read
// GitHub answers 304 costs no rate limit.
func (b *Bot) landingRulesCurrent(ctx context.Context, repo string, seen evaluated) bool {
	rules, current := b.currentRules(ctx, repo, seen)
	return current && rulesetCutOver(rules)
}

var errNoDefaultBranch = errors.New("the judged snapshot names no default branch")

// currentRules answers the rules of repo's default branch where they are the ones that seen, the
// window's judgment the bot acts on, was judged under, and false where they are not. Each call
// reads them again (readRules): the bot calls it just before it starts a staging and at each guard
// of a landing (landingRulesCurrent). A read that fails is unknown, so the bot starts and lands
// nothing; rules whose Version differs from the judged ones changed since the judgment, so the bot
// waits for the window to judge again under them. A bot with no reader of the rules (Rules nil)
// holds them never current, and a judgment that read no rules answers false.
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
	read, err := b.readRules(ctx, repo, branch)
	live := read.Checks
	switch {
	case err != nil:
		b.noticeRules(repo, "failed", func(log *slog.Logger) {
			log.Warn("dispatch: merge bot starts and lands nothing: the rules of the default branch could not be read",
				"repo", repo, "branch", branch, "error", err, "retry_at", b.rulesFailures[repo].until)
		})
		return mergewindow.BranchRules{}, false
	case !live.Read || read.Ref != branch || live.Version != judged.Version:
		b.noticeRules(repo, "changed "+judged.Version+" "+live.Version, func(log *slog.Logger) {
			log.Info("dispatch: merge bot waits for the window's next judgment: the rules of the default branch changed since it judged",
				"repo", repo, "branch", branch, "judged_version", judged.Version, "version", live.Version)
		})
		return mergewindow.BranchRules{}, false
	}
	b.noticeRules(repo, "", nil)
	return live, true
}

// rulesFailure is the bot's last read of a repository's rules that failed: its error, the time the
// bot asks again (until), and how many reads in a row failed (tries).
type rulesFailure struct {
	err   error
	until time.Time
	tries int
}

// rulesRetry is the wait after a failed read of the rules: each failure in a row waits twice as long
// as the one before, from five seconds up to a minute, as the merge window waits after a failed pass.
var rulesRetry = retry.Backoff{Base: 5 * time.Second, Cap: time.Minute}

// readRules reads the rules of repo's branch, as the merge bot's GitHub call (GitHubCaller), so
// GitHub's rate limit counts each read under the bot, the read before a staging start as each read
// of a landing's guard. After a read that fails, the bot asks again only at the retry time that
// failure stored: until then readRules answers the failure and sends no request, whichever step or
// guard of a landing asks. Each failure in a row stores a longer wait (rulesRetry), as the window's
// read of the rules does (mergewindow.Evaluator.ReadBranchRules), and a rate limit's answer sets the
// wait. A read that answers clears the failures.
func (b *Bot) readRules(ctx context.Context, repo, branch string) (mergewindow.GitHubReadinessRules, error) {
	if branch == "" {
		return mergewindow.GitHubReadinessRules{}, errNoDefaultBranch
	}
	failed := b.rulesFailures[repo]
	if failed.err != nil && b.now().Before(failed.until) {
		return mergewindow.GitHubReadinessRules{}, failed.err
	}
	rules, err := b.Rules.ReadBranchRules(githubrate.WithCaller(ctx, GitHubCaller), repo, branch)
	if err == nil {
		delete(b.rulesFailures, repo)
		return rules, nil
	}
	wait := rulesRetry.Ceiling(failed.tries + 1)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		wait = limited.Wait
	}
	if b.rulesFailures == nil {
		b.rulesFailures = map[string]rulesFailure{}
	}
	b.rulesFailures[repo] = rulesFailure{err: err, until: b.now().Add(wait), tries: failed.tries + 1}
	return mergewindow.GitHubReadinessRules{}, err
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
