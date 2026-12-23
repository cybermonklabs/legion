package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Only still-current staged heads need a new readiness decision. A moved head
// keeps the staging's existing result rule; tree checks reject inactive heads.
// In stage mode GitHub's queue still takes and lands members independently;
// those movements do not discard this staging's historical verdict.
func (b *Bot) stagingReadyAtConclusion(ctx context.Context, s Staging) (ready, judged bool) {
	_, ready, judged, _ = b.notReadyAtConclusion(ctx, s, 0)
	return ready, judged
}

// notReadyAtConclusion is whether every member of s is ready when its run, run, ends, and whether
// the latest judgement could be read at all, with the departure of each member that is not ready
// and the fact that holds it as its Test (R8). A failed read of the staging's window input is not
// ready and names no member.
func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64) (notReady []StagingLeft, ready, judged, pending bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() || seen.evaluation.InputFingerprint == "" {
		return nil, false, false, false
	}
	input, err := b.Stagings.StagingWindowInput(ctx, s.Repo)
	if err != nil {
		return nil, false, true, false
	}
	if input != seen.evaluation.InputFingerprint {
		return nil, false, false, false
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	wait := false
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
		r, err := b.readStagedMember(ctx, s.Repo, &seen, pr, member, bases)
		switch {
		case err == errPeerReadPending:
			wait = true
		case err == errNoWindowAdmission:
			leaves(pr.Rank.IssueKey, err.Error())
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves(pr.Rank.IssueKey, "issue facts unreadable")
		case !r.Ready:
			leaves(pr.Rank.IssueKey, readinessFact(r))
		}
	}
	return notReady, !wait && len(notReady) == 0, !wait || len(notReady) > 0, wait && len(notReady) == 0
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

var errNoWindowAdmission = errors.New("no merge window admission at this head")

// Read the member's own facts even when a pending window read prevents admission.
func (b *Bot) readStagedMember(ctx context.Context, repo string, seen *evaluated, pr mergewindow.PullRequest, member Member, bases map[string]string) (Readiness, error) {
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	gate := &admission
	if (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now) {
		gate = nil
	} else if !found {
		return Readiness{}, errNoWindowAdmission
	}
	s := &seen.snapshot
	if r := readyAtSnapshot(pr, gate, IssueResults{Read: true}, *s); !r.Ready {
		return r, nil
	}
	if bases == nil && pr.Rank.HasIssue {
		bases = mergewindow.BaseHeads(*s)
	}
	results, err := b.readIssue(ctx, repo, pr, member.Head, bases[pr.BaseRef])
	if err != nil {
		return Readiness{}, err
	}
	r := readyAtSnapshot(pr, gate, results, *s)
	if r.Ready && gate == nil {
		return Readiness{}, errPeerReadPending
	}
	return r, nil
}

func windowReadPending(e mergewindow.Evaluation, member Member, now func() time.Time) bool {
	for _, h := range e.Heads {
		if h.Head == member.Head {
			return slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
				return v.Number == member.Number && v.Kind == mergewindow.NotJudged &&
					(v.ConflictReadPending || !v.PeerReadUntil.IsZero() && now().Before(v.PeerReadUntil))
			})
		}
	}
	return false
}

// readIssue reads readiness for a pull request at head against the judged head of its base.
// In stage, drain and land mode the bot reads the design gate of a Legion pull request,
// whether or not the ruleset requires the Dispatch check. It logs stale heads and unreadable
// CI repositories because the group's record keeps only the reason codes.
func (b *Bot) readIssue(ctx context.Context, repo string, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
	if !pr.Rank.HasIssue {
		return IssueResults{Read: true}, nil
	}
	mode := b.Modes.Of(repo)
	if mode == ModeStage || finishesLanding(mode) {
		open, err := b.designGateReady(ctx, pr.Rank.IssueKey, repo, pr.Number, pr.StoredHeadRef)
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

// designGateReady reports whether the design gate allows this pull request. A failed
// classification or gate read is unread, not a closed gate.
func (b *Bot) designGateReady(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error) {
	if issue == "" {
		return false, nil
	}
	legion, err := b.Stagings.IsLegionPR(ctx, issue, repo, number, headBranch)
	if err != nil {
		return false, fmt.Errorf("classify %s#%d for its design gate: %w", repo, number, err)
	}
	if !legion {
		return true, nil
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design gate of %s: %w", issue, err)
	}
	return published && openPresent && open != nil && *open, nil
}
