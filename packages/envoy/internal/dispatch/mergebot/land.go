package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errPeerReadPending = errors.New("the window is waiting for facts that decide admission")

var errLandingWaits = errors.New("the landing waits for the next step")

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

func landingHeadRefusal(member Member, pr mergewindow.PullRequest) error {
	switch {
	case pr.Number == 0:
		return unreadyf("member #%d is absent from the latest window read", member.Number)
	case pr.Head != member.Head:
		return unreadyf("member #%d head changed: %s", member.Number, headMoved(member.Head, pr.Head))
	}
	return nil
}

func landingNoAdmission(e mergewindow.Evaluation, member Member) ([]int, error) {
	if reason, ok := noAdmissionReason(e, member); ok {
		return nil, unreadyf("member #%d has no current window admission: %s", member.Number, reason)
	}
	return []int{}, unreadyf("member #%d has no current window admission", member.Number)
}

func (b *Bot) landingRefusal(s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string, now time.Time) ([]int, error) {
	if err := landingHeadRefusal(member, pr); err != nil {
		return []int{}, err
	}
	if _, _, err := b.stagedBeforeIssue(&seen, pr, member, base, now, s.TestedAt); err == errNoWindowAdmission {
		return landingNoAdmission(seen.evaluation, member)
	}
	return nil, nil
}

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string, now time.Time) (checks []GroupTargetCheck, named []int, err error) {
	if err := landingHeadRefusal(member, pr); err != nil {
		return nil, []int{}, err
	}
	r, checks, err := b.readStagedMember(ctx, s, &seen, pr, member, base, now, s.TestedAt)
	switch {
	case err == errPeerReadPending:
		return nil, nil, err
	case err == errAwaitsAdmission:
		return nil, nil, fmt.Errorf("member #%d has no current window admission yet: %w", member.Number, errLandingWaits)
	case err == errOwnMergeUnanswered:
		return nil, nil, fmt.Errorf("member #%d: %w: %w", member.Number, err, errLandingWaits)
	case err == errNoWindowAdmission:
		named, refusal := landingNoAdmission(seen.evaluation, member)
		return nil, named, refusal
	case err != nil:
		return nil, nil, &memberUnready{fact: fmt.Sprintf("member #%d issue facts are unreadable", member.Number), cause: err}
	case !r.Ready && r.Reason == LeftOutFactNotRead && r.Fact != LeftOutFactIssueResults:
		fact, others := readinessFact(r)
		return nil, others, fmt.Errorf("member #%d: %s: %w", member.Number, fact, errLandingWaits)
	case !r.Ready:
		fact, others := readinessFact(r)
		return nil, others, unreadyf("member #%d is not ready: %s", member.Number, fact)
	}
	return checks, nil, nil
}

func headMoved(tested, head string) string {
	if head == "" {
		return "its head is not read"
	}
	return fmt.Sprintf("its head moved from %s to %s", tested, head)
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
	if len(revisions) != len(issues) {
		return nil, errLandingWaits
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
			if !found || facts.GitHub == nil || !pr.Rank.Known || pr.ClaimIssueMissing || facts.IssueKey != landingIssueKey(pr.Rank) ||
				facts.HeadRef != pr.StoredHeadRef || facts.GitHub.Head != pr.Head || facts.GitHub.BaseRef != pr.BaseRef ||
				!mergewindow.SameGitHubEvidence(facts.GitHub, pr.GitHubReadiness) {
				return errLandingWaits
			}
		}
		return ctx.Err()
	}
	if err := observed(ctx); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if !seen.readinessCurrent() {
			return errLandingWaits
		}
		input, err := l.b.Stagings.StagingWindowInput(ctx, repo)
		if err != nil {
			return err
		}
		if input != seen.evaluation.InputFingerprint {
			return errLandingWaits
		}
		// The rules GitHub applies now, read again at each guard after the merge call's grant,
		// before each post and before the merge: a change since the judgment, or a read that fails,
		// stops the post or the merge until the window judges again.
		if l.b.Modes.Of(repo) == ModeLand && !l.b.landingRulesCurrent(ctx, repo, *seen) {
			return errLandingWaits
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
				return errLandingWaits
			}
		}
		if len(heads) != 0 {
			got, err := l.store.CIRecordRevisions(ctx, repo, heads)
			if err != nil {
				return err
			}
			if !maps.Equal(got, records) {
				return errLandingWaits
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
