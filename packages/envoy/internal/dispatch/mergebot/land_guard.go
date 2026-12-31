package mergebot

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

func rulesetCutOver(rules mergewindow.BranchRules) bool {
	apps := rules.CheckApps[checknames.MergeBotCheck]
	squash := rules.MergeMethods == nil || slices.Contains(rules.MergeMethods, "squash")
	return rules.Read && !rules.MergeQueue && len(apps) == 1 && apps[0] == mergewindow.MergeBotApp && squash
}

func (b *Bot) judgedLandingAllowed(repo string) bool {
	seen, judged := b.latest[repo]
	return judged && rulesetCutOver(seen.snapshot.Rules) && b.Writes != nil
}

func (b *Bot) landingRulesCurrent(ctx context.Context, repo string, seen evaluated) bool {
	rules, current := b.currentRules(ctx, repo, seen)
	return current && rulesetCutOver(rules)
}

var errNoDefaultBranch = errors.New("the judged snapshot names no default branch")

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

type rulesFailure struct {
	err   error
	until time.Time
	tries int
}

var rulesRetry = retry.Backoff{Base: 5 * time.Second, Cap: time.Minute}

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
