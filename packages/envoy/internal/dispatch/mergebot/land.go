package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errPeerReadPending = errors.New("the window is waiting for facts that decide admission")

type memberUnready struct {
	fact  string
	cause error
}

func (e *memberUnready) Error() string {
	if e.cause == nil {
		return e.fact
	}
	return e.fact + ": " + e.cause.Error()
}

func (e *memberUnready) Unwrap() error { return e.cause }

func unreadyf(format string, args ...any) error {
	return &memberUnready{fact: fmt.Sprintf(format, args...)}
}

func unreadyFact(m Member, err error) (string, error) {
	var unready *memberUnready
	if errors.As(err, &unready) {
		return unready.fact, unready.cause
	}
	return fmt.Sprintf("member #%d is not ready", m.Number), err
}

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string) (checks []GroupTargetCheck, named []int, err error) {
	if pr.Head != member.Head {
		return nil, []int{}, unreadyf("member #%d head changed", member.Number)
	}
	r, checks, err := b.readStagedMember(ctx, s, &seen, pr, member, base, true)
	switch {
	case err == errPeerReadPending:
		reason := fmt.Sprintf("the merge window still reads whether #%d conflicts with another pull request", member.Number)
		if windowReadsConflict(seen.evaluation, member) {
			return nil, nil, gitHubWait(member, factConflictRead, reason, nil)
		}
		return nil, nil, memberWait(member, reason, nil)
	case err == errNoWindowAdmission, err == nil && r.Reason == LeftOutNotJudged:
		return nil, nil, noWindowVerdict(member, seen.evaluation)
	case err != nil:
		wait := memberWait(member, fmt.Sprintf("member #%d issue facts are unreadable", member.Number), err)
		wait.named = nil
		return nil, nil, wait
	case !r.Ready && r.Check != "" && !noConflictAtGitHub(pr) && pr.GitHubReadiness.MergeCommit == "" && !pr.GitHubReadiness.HeadShows(r.Check):
		return nil, nil, gitHubWait(member, factStored, fmt.Sprintf(
			"the head of #%d does not show the required check %s, and GitHub gives no test merge that could show it", member.Number, r.Check), nil)
	case !r.Ready && r.Reason == LeftOutFactNotRead:
		fact, others := readinessFact(r)
		wait := memberWait(member, fmt.Sprintf("member #%d is not ready: %s", member.Number, fact), nil)
		wait.named = others
		if !slices.Contains(factsThatDispatchJudges, r.Fact) {
			wait.fact = factStored
		}
		return nil, others, wait
	case !r.Ready:
		fact, others := readinessFact(r)
		return nil, others, unreadyf("member #%d is not ready: %s", member.Number, fact)
	}
	return checks, nil, nil
}

// windowReadsConflict is whether e waits only for the conflict worker's answer of m at its head
// (ConflictReadPending), a wait with no bound of the window's own. A read of a peer's fact
// (PeerReadUntil) ends at the window's GitHubReadBound instead.
func windowReadsConflict(e mergewindow.Evaluation, m Member) bool {
	return slices.ContainsFunc(e.Heads, func(h mergewindow.HeadVerdict) bool {
		return h.Head == m.Head && slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
			return v.Number == m.Number && v.Kind == mergewindow.NotJudged && v.ConflictReadPending
		})
	})
}

var factsThatDispatchJudges = []string{LeftOutFactDefaultBranch, LeftOutFactRank, LeftOutFactIssueResults, LeftOutFactOwnCI}

func noWindowVerdict(member Member, e mergewindow.Evaluation) *landWait {
	wait := memberWait(member, fmt.Sprintf("the merge window has no verdict of #%d at its tested head", member.Number), nil)
	wait.named = nil
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if h.Head == member.Head && v.Number == member.Number && len(v.Unread) > 0 {
				wait.reason += ", since it has not read " + strings.Join(v.Unread, ", ")
			}
		}
	}
	return wait
}

func noConflictAtGitHub(pr mergewindow.PullRequest) bool {
	return pr.GitHubReadiness.AssumingNoConflict() == pr.GitHubReadiness
}

func windowPermitsLandingWithoutAdmission(e mergewindow.Evaluation, pr mergewindow.PullRequest) bool {
	return slices.ContainsFunc(e.Heads, func(h mergewindow.HeadVerdict) bool {
		return h.Head == pr.Head && !h.Kept && slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
			return v.Number == pr.Number && (v.AwaitsOnlyItsConflictResult() || v.ConflictsOnlyWithBase() ||
				v.Kind == mergewindow.Free && !noConflictAtGitHub(pr))
		})
	})
}

func (l *landing) captureLandingGuard(ctx context.Context, seen *evaluated, rest []Member, prs map[int]mergewindow.PullRequest) (func(context.Context) error, error) {
	repo := l.s.Repo
	numbers := make([]int, len(rest))
	var issues, heads []string
	for i, member := range rest {
		numbers[i] = member.Number
		rank := prs[member.Number].Rank
		if !rank.HasIssue {
			continue
		}
		heads = append(heads, member.Head)
		if !slices.Contains(issues, rank.IssueKey) {
			issues = append(issues, rank.IssueKey)
		}
	}
	revisions, err := l.store.IssueRevisions(ctx, repo, issues)
	if err != nil {
		return nil, err
	}
	for _, member := range rest {
		if rank := prs[member.Number].Rank; rank.HasIssue {
			if _, found := revisions[rank.IssueKey]; !found {
				return nil, memberWait(member, fmt.Sprintf("Dispatch does not hold the issue of #%d", member.Number), nil)
			}
		}
	}
	records, err := l.store.CIRecordRevisions(ctx, repo, heads)
	if err != nil {
		return nil, err
	}
	observed := func(ctx context.Context) error {
		current, err := l.store.LandingObservations(ctx, repo, numbers)
		if err != nil {
			return err
		}
		for _, member := range rest {
			pr := prs[member.Number]
			facts, found := current[member.Number]
			waits := func(reason string) error {
				return memberWait(member, fmt.Sprintf(reason, member.Number), nil)
			}
			switch {
			case !found || facts.GitHub == nil:
				return gitHubWait(member, factStored, fmt.Sprintf("Dispatch holds no GitHub facts of #%d", member.Number), nil)
			case !pr.Rank.Known:
				return waits("the delivery rank of #%d is not read")
			case pr.ClaimIssueMissing:
				return waits("Dispatch does not hold the issue that #%d claims")
			case facts.IssueKey != landingIssueKey(pr.Rank) || facts.HeadRef != pr.StoredHeadRef || facts.GitHub.Head != pr.Head ||
				facts.GitHub.BaseRef != pr.BaseRef || !mergewindow.SameGitHubEvidence(facts.GitHub, pr.GitHubReadiness):
				return waits("the facts of #%d changed again after each judgment of the merge window")
			}
		}
		return ctx.Err()
	}
	if err := observed(ctx); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if !seen.readinessCurrent() {
			return windowFactsUnread()
		}
		if err := l.windowJudgedCurrent(ctx, *seen, rest); err != nil {
			return err
		}
		// The rules GitHub applies now, read again at each guard after the merge call's grant,
		// before each post and before the merge: a change since the judgment, or a read that fails,
		// stops the post or the merge until the window judges again.
		if l.b.Modes.Of(repo) == ModeLand && !l.b.landingRulesCurrent(ctx, repo, *seen) {
			return &landWait{reason: "the rules of the default branch are not read, or they are not the ones that the merge window judged with"}
		}
		if err := observed(ctx); err != nil {
			return err
		}
		if len(issues) != 0 {
			got, err := l.store.IssueRevisions(ctx, repo, issues)
			if err != nil {
				return err
			}
			if !maps.Equal(got, revisions) {
				return windowInputChanged()
			}
		}
		if len(heads) != 0 {
			got, err := l.store.CIRecordRevisions(ctx, repo, heads)
			if err != nil {
				return err
			}
			if !maps.Equal(got, records) {
				return windowInputChanged()
			}
		}
		return observed(ctx)
	}, nil
}

func landingIssueKey(rank mergewindow.DeliveryRank) string {
	if rank.HasIssue {
		return rank.IssueKey
	}
	return ""
}

// windowJudgedCurrent answers whether a landing may post or merge members on seen. Where the merge
// window began to read the facts seen judged at or after the staging's passed verdict, both in
// database time (Evaluation.InputReadAt, Staging.TestedAt), a later pass of either replica must
// record in the decision journal what seen's pass recorded of each member (windowDecidesAsSeen).
// The window judges a new input every few seconds on a busy repository, on each replica in turn,
// so the recorded input has almost always moved on by the time the landing reads it, while its
// decision of a member in flight changes only with that member's facts or with a fact of the whole
// repository: no pull request outside its group holds a member of a group in flight
// (mergewindow's window.ask). The guards compare each member's own facts, issue, CI records,
// rules and base with seen as well. An evaluation read before the verdict, or one with no read
// time (from a window of an earlier build), still needs the recorded input.
func (l *landing) windowJudgedCurrent(ctx context.Context, seen evaluated, members []Member) error {
	if at := seen.evaluation.InputReadAt; !at.IsZero() && !l.s.TestedAt.IsZero() && !at.Before(l.s.TestedAt) {
		return l.windowDecidesAsSeen(ctx, seen, members)
	}
	input, err := l.b.Stagings.StagingWindowInput(ctx, l.s.Repo)
	if err != nil {
		return err
	}
	if input != seen.evaluation.InputFingerprint {
		return windowInputChanged()
	}
	return nil
}

// windowDecidesAsSeen answers whether the decision journal records now, of each of members, the
// head, verdict and GitHub conflict result that seen's pass recorded (mergewindow.JournalDecisions).
// A later pass that decides otherwise of one, such as a pass that reads the repository as unread
// after GitHubReadBound, or one that has the conflict worker's answer, stops the landing until the
// bot holds an evaluation that decides the same.
func (l *landing) windowDecidesAsSeen(ctx context.Context, seen evaluated, members []Member) error {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	recorded, err := l.b.Stagings.WindowDecisions(ctx, l.s.Repo, numbers)
	if err != nil {
		return err
	}
	judged := mergewindow.JournalDecisions(seen.snapshot, seen.evaluation)
	for _, m := range members {
		if recorded[m.Number] != judged[m.Number] {
			return &landWait{reason: fmt.Sprintf("a later pass of the merge window decides otherwise of #%d than the judgment that the merge bot holds", m.Number)}
		}
	}
	return nil
}
