package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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

const admissionWait = mergewindow.GitHubReadBound

func memberVerdict(e mergewindow.Evaluation, number int, head string) (mergewindow.PullRequestVerdict, bool) {
	for _, h := range e.Heads {
		if h.Head != head {
			continue
		}
		if i := slices.IndexFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool { return v.Number == number }); i >= 0 {
			return h.PullRequests[i], true
		}
	}
	return mergewindow.PullRequestVerdict{}, false
}

func awaitsAdmission(e mergewindow.Evaluation, pr mergewindow.PullRequest, member Member) bool {
	if pr.Queued && (pr.QueueHead == "" || pr.QueueHead == member.Head) {
		return false
	}
	if row, found := unadmittedRow(e, member); found && row.Refused {
		return false
	}
	v, found := memberVerdict(e, member.Number, member.Head)
	return !found || v.Kind == mergewindow.Free || v.Kind == mergewindow.NotJudged
}

func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, push StagingPush, now time.Time) (notReady []StagingLeft, ready, judged, pending bool) {
	run := push.Run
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
	wait, unanswered := false, false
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
		r, _, err := b.readStagedMember(ctx, s, &seen, pr, member, bases[pr.BaseRef], now, push.CompletedAt)
		switch {
		case err == errPeerReadPending, err == errAwaitsAdmission:
			wait = true
		case err == errOwnMergeUnanswered:
			unanswered = true
		case err == errNoWindowAdmission:
			leaves(noAdmissionFact(seen.evaluation, member))
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves("issue facts unreadable", []int{})
		case !r.Ready:
			fact, named := readinessFact(r)
			leaves(fact, named)
		}
	}
	decided := !wait && !unanswered
	return notReady, decided && len(notReady) == 0, decided || len(notReady) > 0, wait && len(notReady) == 0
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

func memberAdmission(e mergewindow.Evaluation, number int, head string) (mergewindow.Admission, bool) {
	if i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number && a.Head == head }); i >= 0 {
		return e.Admissions[i], true
	}
	if v, found := memberVerdict(e, number, head); found && v.Kind == mergewindow.Held {
		return mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Held, Reason: v.Line}, true
	}
	return mergewindow.Admission{}, false
}

var (
	errNoWindowAdmission = errors.New("no merge window admission at this head")
	errAwaitsAdmission   = errors.New("no merge window admission at this head yet")
)

func unadmittedRow(e mergewindow.Evaluation, member Member) (mergewindow.Unadmitted, bool) {
	if i := slices.IndexFunc(e.Unadmitted, func(u mergewindow.Unadmitted) bool { return u.Number == member.Number && u.Head == member.Head }); i >= 0 {
		return e.Unadmitted[i], true
	}
	return mergewindow.Unadmitted{}, false
}

func noAdmissionReason(e mergewindow.Evaluation, member Member) (string, bool) {
	if row, found := unadmittedRow(e, member); found && row.Reason != "" {
		return row.Reason, true
	}
	if v, found := memberVerdict(e, member.Number, member.Head); found && v.Kind != mergewindow.Free && v.Line != "" {
		return v.Line, true
	}
	return "", false
}

func noAdmissionFact(e mergewindow.Evaluation, member Member) (fact string, named []int) {
	if reason, ok := noAdmissionReason(e, member); ok {
		return errNoWindowAdmission.Error() + ": " + reason, nil
	}
	return errNoWindowAdmission.Error(), []int{}
}

var errOwnMergeUnanswered = errors.New("the bot's own merge of the head on its base did not answer")

func (b *Bot) readStagedMember(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, base string, now, since time.Time) (Readiness, []GroupTargetCheck, error) {
	r, peerPending, err := b.stagedBeforeIssue(seen, pr, member, base, now, since)
	if err == nil && !r.Ready && keptOutByConflictResult(r) && pr.GitHubReadiness != nil {
		r, peerPending, err = b.ownMergeReadiness(ctx, staging, seen, pr, member, base, r)
	}
	if err != nil || !r.Ready {
		return r, nil, err
	}
	results, err := b.readIssueForTester(ctx, staging.Repo, seen.snapshot.EventCIEvidence, pr, member.Head, base, staging.Tester, nil)
	if err != nil {
		return Readiness{}, nil, err
	}
	r = refusedOnMissingCIRecord(readyWithIssue(pr, results))
	if r.Ready && peerPending {
		return Readiness{}, nil, errPeerReadPending
	}
	return r, results.GroupTargets, nil
}

func keptOutByConflictResult(r Readiness) bool {
	return r.Reason == LeftOutNotMergeable || r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactMergeable
}

func answeredMergeable(pr mergewindow.PullRequest) mergewindow.PullRequest {
	answered := *pr.GitHubReadiness
	answered.Conflict, answered.MergeabilityPending = mergewindow.MergeableYes, false
	if answered.MergeChecks == nil {
		answered.MergeChecks = &mergewindow.GitHubReadinessChecks{Commit: "unanswered", Contexts: []mergewindow.GitHubCheckEvidence{}}
	}
	pr.GitHubReadiness = &answered
	return pr
}

func conflictOnlyAdmission(e mergewindow.Evaluation, s mergewindow.Snapshot, pr, answered mergewindow.PullRequest, member Member, base string) (mergewindow.Admission, bool) {
	held := mergewindow.AdmissionReadiness(s, pr, base)
	if held.Ready || held.Unread != "" && held.Fact != mergewindow.UnreadMergeability ||
		!mergewindow.AdmissionReadiness(s, answered, base).Ready {
		return mergewindow.Admission{}, false
	}
	for _, h := range e.Heads {
		if h.Head != member.Head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number != member.Number {
				continue
			}
			admission := mergewindow.Admission{Number: member.Number, Head: member.Head, Kind: v.Kind, Reason: v.Line}
			switch v.Kind {
			case mergewindow.Free, mergewindow.Held, mergewindow.WaitsForCap, mergewindow.WaitsForLayer:
				return admission, true
			case mergewindow.NotJudged:
				if held.Unread != "" && len(v.Holders) == 0 && slices.Equal(v.Unread, []string{held.Unread}) {
					admission.Kind = mergewindow.Free
					return admission, true
				}
			}
			return mergewindow.Admission{}, false
		}
	}
	return mergewindow.Admission{}, false
}

type ownMerge struct {
	base, head string
	conflicts  bool
}

func (b *Bot) ownMergeConflicts(ctx context.Context, repo string, member Member, base string) (bool, error) {
	key := fmt.Sprintf("%s#%d", repo, member.Number)
	b.ownMergesMu.Lock()
	kept, found := b.ownMerges[key]
	b.ownMergesMu.Unlock()
	if found && kept.base == base && kept.head == member.Head {
		return kept.conflicts, nil
	}
	if b.Builder == nil || b.Tokens == nil {
		return false, errors.New("the bot has no worker to merge with")
	}
	access, err := b.Tokens.StagingAccess(ctx, repo, false)
	if err != nil {
		return false, fmt.Errorf("the worker's token: %w", err)
	}
	answer, err := b.Builder.Stage(ctx, conflicts.StageRequest{Repo: repo, Token: access.Token, Proxy: access.Proxy, Base: base,
		Members: []conflicts.StageMember{{Number: member.Number, Head: member.Head}}})
	if err != nil {
		return false, err
	}
	var conflicted bool
	switch {
	case answer.Conflict != nil && answer.Conflict.Number == member.Number:
		conflicted = true
	case answer.Conflict == nil && answer.SHA != "" && len(answer.Commits) == 1 && answer.Commits[0] == answer.SHA:
	default:
		return false, fmt.Errorf("the worker answered neither a merge of #%d nor its conflict: %+v", member.Number, answer)
	}
	b.ownMergesMu.Lock()
	if b.ownMerges == nil {
		b.ownMerges = map[string]ownMerge{}
	}
	b.ownMerges[key] = ownMerge{base: base, head: member.Head, conflicts: conflicted}
	b.ownMergesMu.Unlock()
	return conflicted, nil
}

func (b *Bot) ownMergeReadiness(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, base string, r Readiness) (Readiness, bool, error) {
	conflicted, err := b.ownMergeConflicts(ctx, staging.Repo, member, base)
	if err != nil {
		b.log().Warn("dispatch: merge bot: own merge of a staged member on its base did not answer",
			"repo", staging.Repo, "number", member.Number, "head", member.Head, "base", base, "error", err)
		return Readiness{}, false, errOwnMergeUnanswered
	}
	if conflicted {
		return Readiness{Reason: LeftOutNotMergeable}, false, nil
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	peerPending := (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now)
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	s := &seen.snapshot
	answered := answeredMergeable(pr)
	if !found && !peerPending {
		a, ok := conflictOnlyAdmission(seen.evaluation, *s, pr, answered, member, base)
		if !ok && r.Reason == LeftOutFactNotRead {
			return r, false, nil
		}
		if !ok {
			return Readiness{}, false, errNoWindowAdmission
		}
		gate = &a
	}
	if r := readyBeforeIssue(answered, gate, s.DefaultBranch, base, s.Producer.DispatchApp); !r.Ready {
		return r, false, nil
	}
	return Readiness{Ready: true}, peerPending, nil
}

func (b *Bot) stagedBeforeIssue(seen *evaluated, pr mergewindow.PullRequest, member Member, base string, now, since time.Time) (Readiness, bool, error) {
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	judged := found && admission.Kind != mergewindow.NotJudged
	peerPending := !judged && windowReadPending(seen.evaluation, member, b.now)
	ended := false
	if !judged && !peerPending {
		if a, ok := peerReadEnded(seen.evaluation, member, b.now); ok {
			admission, found, ended = a, true, true
		}
	}
	if !found && !peerPending && pr.Queued && !mergewindow.QueuePlaceUnread(pr) {
		return Readiness{}, false, errNoWindowAdmission
	}
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	s := &seen.snapshot
	if r := readyBeforeIssue(pr, gate, s.DefaultBranch, base, s.Producer.DispatchApp); !r.Ready {
		if ended && r.Reason == LeftOutNotJudged && admission.Reason != "" {
			r.Fact, r.Copied = admission.Reason, true
		}
		return r, false, nil
	}
	if !found && !peerPending {
		if awaitsAdmission(seen.evaluation, pr, member) && now.Before(since.Add(admissionWait)) {
			return Readiness{}, false, errAwaitsAdmission
		}
		return Readiness{}, false, errNoWindowAdmission
	}
	return Readiness{Ready: true}, peerPending, nil
}

func windowReadPending(e mergewindow.Evaluation, member Member, now func() time.Time) bool {
	v, found := memberVerdict(e, member.Number, member.Head)
	return found && v.Kind == mergewindow.NotJudged && (v.ConflictReadPending || !v.PeerReadUntil.IsZero() && now().Before(v.PeerReadUntil))
}

func peerReadEnded(e mergewindow.Evaluation, member Member, now func() time.Time) (mergewindow.Admission, bool) {
	v, found := memberVerdict(e, member.Number, member.Head)
	if !found || v.Kind != mergewindow.NotJudged || v.ConflictReadPending || v.PeerReadUntil.IsZero() || now().Before(v.PeerReadUntil) {
		return mergewindow.Admission{}, false
	}
	return mergewindow.Admission{Number: member.Number, Head: member.Head, Kind: mergewindow.NotJudged, Reason: v.Line}, true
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
