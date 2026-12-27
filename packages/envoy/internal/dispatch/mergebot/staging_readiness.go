package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Only still-current staged heads need a new readiness decision. A moved head
// keeps the staging's existing result rule; tree checks reject inactive heads.
// In stage mode GitHub's queue still takes and lands members independently;
// those movements do not discard this staging's historical verdict.
func (b *Bot) stagingReadyAtConclusion(ctx context.Context, s Staging) (ready, judged bool) {
	_, ready, judged = b.notReadyAtConclusion(ctx, s, 0)
	return ready, judged
}

// notReadyAtConclusion is whether every member of s is ready when its run, run, ends, and whether
// the latest judgement could be read at all, with the departure of each member that is not ready
// and the fact that holds it as its Test (R8). A failed read of the staging's window input is not
// ready and names no member.
func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64) (notReady []StagingLeft, ready, judged bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() || seen.evaluation.InputFingerprint == "" {
		return nil, false, false
	}
	input, err := b.Stagings.StagingWindowInput(ctx, s.Repo)
	if err != nil {
		return nil, false, true
	}
	if input != seen.evaluation.InputFingerprint {
		return nil, false, false
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	for _, member := range s.Members {
		leaves := func(issue, fact string) {
			left := stagingLeft(s, member, LeftNotReady, run, fact)
			if issue != "" {
				left.IssueKey = issue
			}
			notReady = append(notReady, left)
		}
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			leaves("", "absent from the merge window's read")
			continue
		}
		pr := seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			leaves(pr.Rank.IssueKey, "head not read")
			continue
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
		if !found {
			leaves(pr.Rank.IssueKey, "no merge window admission at this head")
			continue
		}
		if r := Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.RequiredChecks, seen.snapshot.Rules.CheckApps, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck); !r.Ready {
			leaves(pr.Rank.IssueKey, readinessFact(r))
			continue
		}
		results, err := b.readIssue(ctx, s.Repo, pr, member.Head, bases[pr.BaseRef], seen.snapshot.RequiredChecks)
		if err != nil {
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves(pr.Rank.IssueKey, "issue facts unreadable")
			continue
		}
		if r := Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.Rules.CheckApps, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck); !r.Ready {
			leaves(pr.Rank.IssueKey, readinessFact(r))
		}
	}
	return notReady, len(notReady) == 0, true
}

func readinessFact(r Readiness) string {
	switch {
	case r.Check != "":
		return string(r.Reason) + ": " + r.Check
	case r.Fact != "":
		return string(r.Reason) + ": " + r.Fact
	}
	return string(r.Reason)
}

// memberAdmission is the window's admission of number at head. A head the window holds can be
// missing from its admission list, with the hold recorded only as that head's verdict, so a held
// member reads as a Held admission rather than as no admission.
func memberAdmission(e mergewindow.Evaluation, number int, head string) (mergewindow.Admission, bool) {
	if i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number && a.Head == head }); i >= 0 {
		return e.Admissions[i], true
	}
	for _, h := range e.Heads {
		if h.Head != head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == number && v.Kind == mergewindow.Held {
				return mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Held, Reason: v.Line}, true
			}
		}
	}
	return mergewindow.Admission{}, false
}

// readIssue reads what Ready needs of pr's Dispatch issue at head, against base, the judged head
// of its base branch. In stage, drain and land mode it reads the issue's design gate first while
// required, the base ruleset's required checks, does not name Legion verification: that check
// carries the gate once the ruleset requires it, and the bot then holds no gate of its own. Print
// mode reads no design gate. A gate read that fails answers its error, as a failed results read
// does. Where the results name a stale head or a check whose `ci_repo` Dispatch cannot read, it
// logs them, since the group's record keeps codes alone (LeftOutReason).
func (b *Bot) readIssue(ctx context.Context, repo string, pr mergewindow.PullRequest, head, base string, required []string) (IssueResults, error) {
	if !pr.Rank.HasIssue {
		return IssueResults{Read: true}, nil
	}
	if mode := b.Modes.Of(repo); (mode == ModeStage || finishesLanding(mode)) && !slices.Contains(required, checknames.LegionVerificationCheck) {
		open, err := b.designGateReady(ctx, pr.Rank.IssueKey)
		if err != nil {
			return IssueResults{}, err
		}
		if !open {
			return IssueResults{DesignGateNotOpen: true}, nil
		}
	}
	if b.Results == nil {
		return IssueResults{}, errors.New("the bot has no issue results reader")
	}
	results, err := b.Results(githubrate.WithCaller(ctx, GitHubCaller), pr.Rank.IssueKey, head, repo, base, pr.Number, SnapshotChecksOf(pr))
	if err == nil && (results.StaleHead != nil || len(results.UnreadableCIRepo) > 0) {
		attrs := []any{"repo", repo, "number", pr.Number, "issue", pr.Rank.IssueKey, "head", head}
		if results.StaleHead != nil {
			attrs = append(attrs, "stored_head", results.StaleHead.Stored, "asked_head", results.StaleHead.Asked)
		}
		for _, check := range results.UnreadableCIRepo {
			attrs = append(attrs, "unreadable_ci_repo", check.Check+"="+check.Value)
		}
		b.log().Warn("dispatch: merge bot: the issue's results fail checks no result can pass", attrs...)
	}
	return results, err
}

// designGateReady is whether issue's design gate reads open in the verdict its Legion daemon
// published. No publication, a publication from a daemon older than the verdict, and an unknown
// verdict are not open. A read that fails answers its error and no verdict: a gate not read is no
// closed gate, and the window must not take it for the bot's refusal of the pull request.
func (b *Bot) designGateReady(ctx context.Context, issue string) (bool, error) {
	if issue == "" {
		return false, nil
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design gate of %s: %w", issue, err)
	}
	return published && openPresent && open != nil && *open, nil
}
