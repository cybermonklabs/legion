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

func departureIssue(member Member, head string, rank mergewindow.DeliveryRank) string {
	if claimMatchesStagedHead(member, head, rank) {
		return landingIssueKey(rank)
	}
	return member.Rank.IssueKey
}

func claimMatchesStagedHead(member Member, head string, rank mergewindow.DeliveryRank) bool {
	return head != "" && head == member.Head && rank.Known
}

func (b *Bot) evaluatedDepartureIssue(repo string, member Member, head string) string {
	for _, pr := range b.latest[repo].snapshot.PullRequests {
		if pr.Number == member.Number && pr.Head == head {
			return departureIssue(member, head, pr.Rank)
		}
	}
	return member.Rank.IssueKey
}

func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64) (notReady []StagingLeft, ready, judged, pending bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() ||
		seen.evaluation.InputFingerprint == "" || !seen.readinessCurrent() {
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
		var pr mergewindow.PullRequest
		leaves := func(fact string, named []int) {
			left := stagingLeft(s, member, LeftNotReady, run, fact, named)
			left.IssueKey = departureIssue(member, pr.Head, pr.Rank)
			notReady = append(notReady, left)
		}
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(candidate mergewindow.PullRequest) bool { return candidate.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			leaves("absent from the merge window's read", []int{})
			continue
		}
		pr = seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			leaves("head not read", []int{})
			continue
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		r, _, err := b.readStagedMember(ctx, s, &seen, pr, member, bases[pr.BaseRef])
		switch {
		case err == errPeerReadPending:
			wait = true
		case err == errNoWindowAdmission:
			leaves(err.Error(), []int{})
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves("issue facts unreadable", []int{})
		case !r.Ready && r.awaitsStack && b.Modes.Of(s.Repo) == ModeLand:
		case !r.Ready:
			fact, named := readinessFact(r)
			leaves(fact, named)
		}
	}
	return notReady, !wait && len(notReady) == 0, !wait || len(notReady) > 0, wait && len(notReady) == 0
}

func readinessFact(r Readiness) (fact string, named []int) {
	switch {
	case r.Check != "":
		fact = string(r.Reason) + ": " + r.Check
	case r.Fact != "":
		fact = string(r.Reason) + ": " + r.Fact
	default:
		fact = string(r.Reason)
	}
	if r.Copied {
		return fact, nil
	}
	return fact, []int{}
}

func memberAdmission(s mergewindow.Snapshot, e mergewindow.Evaluation, pr mergewindow.PullRequest, member Member, base string) (mergewindow.Admission, bool) {
	number, head := member.Number, member.Head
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
	if pr.Number != number || pr.Head != head {
		return mergewindow.Admission{}, false
	}
	return awaitingStackAdmission(s, e, pr, base)
}

func awaitsGitHubStack(s mergewindow.Snapshot, pr mergewindow.PullRequest, base string) bool {
	producer := CheckProducer()
	producer.DispatchApp = s.Producer.DispatchApp
	return mergewindow.GitHubAdmission(pr, base, producer, mergewindow.RequireHeadCIOK).AwaitsGitHubStack
}

func awaitingStackAdmission(s mergewindow.Snapshot, e mergewindow.Evaluation, pr mergewindow.PullRequest, base string) (mergewindow.Admission, bool) {
	if !awaitsGitHubStack(s, pr, base) {
		return mergewindow.Admission{}, false
	}
	for _, h := range e.Heads {
		if h.Head != pr.Head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == pr.Number && v.Kind == mergewindow.NotJudged {
				return mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.NotJudged, Reason: v.Line}, true
			}
		}
	}
	return mergewindow.Admission{}, false
}

func windowAdmissions(s mergewindow.Snapshot, e mergewindow.Evaluation) []mergewindow.Admission {
	admissions := slices.Clip(e.Admissions)
	bases := mergewindow.BaseHeads(s)
	for _, pr := range s.PullRequests {
		if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == pr.Number }) {
			continue
		}
		if a, awaits := awaitingStackAdmission(s, e, pr, bases[pr.BaseRef]); awaits {
			admissions = append(admissions, a)
		}
	}
	return admissions
}

func headVerdicts(s mergewindow.Snapshot, e mergewindow.Evaluation) map[int]mergewindow.PullRequestVerdict {
	heads := make(map[int]string, len(s.PullRequests))
	for _, p := range s.PullRequests {
		heads[p.Number] = p.Head
	}
	verdicts := map[int]mergewindow.PullRequestVerdict{}
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if heads[v.Number] == h.Head {
				verdicts[v.Number] = v
			}
		}
	}
	return verdicts
}

func heldOnlyFor(verdicts map[int]mergewindow.PullRequestVerdict, number int, awaiting []int) bool {
	v := verdicts[number]
	if v.Kind != mergewindow.Held || len(v.Holders) == 0 {
		return false
	}
	for _, h := range v.Holders {
		holder, judged := verdicts[h.Number]
		if !judged || holder.Kind != mergewindow.NotJudged || len(holder.Unread) == 0 {
			return false
		}
		for _, fact := range holder.Unread {
			if !slices.Contains(awaiting, holder.UnreadOf(fact)) {
				return false
			}
		}
	}
	return true
}

func heldForItsChain(s mergewindow.Snapshot, e mergewindow.Evaluation) []mergewindow.PullRequest {
	verdicts := headVerdicts(s, e)
	trunks := mergewindow.Trunks(s)
	bases := mergewindow.BaseHeads(s)
	var awaiting []int
	for _, p := range s.PullRequests {
		if awaitsGitHubStack(s, p, bases[p.BaseRef]) {
			awaiting = append(awaiting, p.Number)
		}
	}
	var held []mergewindow.PullRequest
	for _, pr := range s.PullRequests {
		if verdicts[pr.Number].Kind != mergewindow.Held {
			continue
		}
		above := slices.DeleteFunc(slices.Clone(awaiting), func(n int) bool {
			return n == pr.Number || !slices.Contains(trunks[n].Run, pr.Number)
		})
		if len(above) > 0 && heldOnlyFor(verdicts, pr.Number, above) {
			held = append(held, pr)
		}
	}
	return held
}

var errNoWindowAdmission = errors.New("no merge window admission at this head")

func (b *Bot) readStagedMember(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, base string) (Readiness, []GroupTargetCheck, error) {
	admission, found := memberAdmission(seen.snapshot, seen.evaluation, pr, member, base)
	peerPending := (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now)
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	s := &seen.snapshot
	before := readyBeforeIssue(pr, gate, s.DefaultBranch, base, s.Producer.DispatchApp)
	if !before.Ready && !before.awaitsStack {
		return before, nil, nil
	}
	if !found && !peerPending {
		return Readiness{}, nil, errNoWindowAdmission
	}
	results, err := b.readIssueForTester(ctx, staging.Repo, s.EventCIEvidence, pr, member.Head, base, staging.Tester, nil)
	if err != nil {
		return Readiness{}, nil, err
	}
	r := refusedOnMissingCIRecord(readyWithIssue(pr, results))
	if r.Ready && peerPending {
		return Readiness{}, nil, errPeerReadPending
	}
	if r.Ready && !before.Ready {
		return before, results.GroupTargets, nil
	}
	return r, results.GroupTargets, nil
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

func (b *Bot) readIssue(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
	tester, err := b.newStagingTester()
	if err != nil {
		return IssueResults{}, err
	}
	return b.readIssueForTester(ctx, repo, event, pr, head, base, tester, nil)
}

func (b *Bot) readIssueForTester(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base, tester string, kept *OwnCI) (IssueResults, error) {
	results, err := b.readIssueResults(ctx, repo, event, pr, head, base)
	if err != nil {
		return results, err
	}
	if tester == TesterBuild && len(results.GroupTargets) > 0 {
		results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(id string) bool {
			return slices.ContainsFunc(results.GroupTargets, func(check GroupTargetCheck) bool { return check.ID == id })
		})
	}
	results.CI = b.ownCIFor(ctx, repo, pr, head, results, kept)
	return results, nil
}

func (b *Bot) ownCIFor(ctx context.Context, repo string, pr mergewindow.PullRequest, head string, results IssueResults, kept *OwnCI) *OwnCI {
	if b.OwnCI == nil || !issueReadiness(pr.Rank.HasIssue, results).Ready {
		return nil
	}
	if kept != nil {
		return kept
	}
	return b.readOwnCI(ctx, repo, pr, head)
}

// readOwnCI reads the fact on the pull request's own ci at head, whatever its issue's readiness.
func (b *Bot) readOwnCI(ctx context.Context, repo string, pr mergewindow.PullRequest, head string) *OwnCI {
	return new(b.OwnCI(githubrate.WithCaller(ctx, GitHubCaller), repo, pr.Number, head, pr.BaseRef))
}

func (b *Bot) readIssueResults(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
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
	ctx = withWindowCIServing(githubrate.WithCaller(ctx, GitHubCaller), event)
	if pr.ChecksHead == head && len(pr.FailedChecks) > 0 {
		ctx = WithWindowCheckFailures(ctx, repo, head, pr.FailedChecks)
	}
	results, err := b.Results(ctx, pr.Rank.IssueKey, head, repo, base, pr.Number)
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
	taskForm, ready, err := b.Stagings.TaskDesignReady(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design readiness of %s: %w", issue, err)
	}
	if taskForm {
		return ready, nil
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design gate of %s: %w", issue, err)
	}
	return published && openPresent && open != nil && *open, nil
}
