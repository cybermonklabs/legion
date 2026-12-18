package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// View is the bot's view of the window (mergewindow.BotView): Bot's modes and readiness rule over
// Store's records. The evaluator reads it where startup_github_loops.go builds both.
type View struct {
	Bot   *Bot
	Store ViewStore
}

// ViewStore is what the bot's view of the window reads (mergebotstore.Store).
type ViewStore interface {
	// InFlightMembers is each member of repo's stagings that have not ended, at the head the
	// staging took. A staging ends only once none of its queue entries is queued, so its members
	// also hold every entry its journal wrote that is still queued (JournalledQueueEntries).
	InFlightMembers(ctx context.Context, repo string) ([]mergewindow.HeadRef, error)
	// ExcludedHeads is, by number, each candidate head that left a staging for its own failure, a
	// conflict or a stale stack.
	ExcludedHeads(ctx context.Context, repo string, candidates []Member) (map[int][]string, error)
	// IssueRevisions is, by issue key, the revision of what an issue's results, acceptance and
	// design gate are computed from: its newest event, its newest design-gate change and the newest
	// write of its plan or of a run of one of its acceptance steps. An issue Dispatch holds no row of
	// is left out.
	IssueRevisions(ctx context.Context, issues []string) (map[string]string, error)
}

// Facts is the bot's facts of s's repository (mergewindow.BotView), nil where its mode is off:
// the members of its groups in flight, the open pull requests it excluded at their current heads,
// and each open pull request's revision of its issue's results and design gate.
func (v View) Facts(ctx context.Context, s mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	if v.Bot.Modes.Of(s.Repo) == ModeOff {
		return nil, nil
	}
	if v.Store == nil {
		return nil, errors.New("the merge bot has no store to read its view of the window from")
	}
	inFlight, err := v.Store.InFlightMembers(ctx, s.Repo)
	if err != nil {
		return nil, fmt.Errorf("read the members of the groups in flight: %w", err)
	}
	slices.SortFunc(inFlight, compareHeadRefs)
	candidates := make([]Member, 0, len(s.PullRequests))
	var issues []string
	for _, pr := range s.PullRequests {
		if pr.Head != "" {
			candidates = append(candidates, Member{Number: pr.Number, Head: pr.Head})
		}
		if pr.Rank.IssueKey != "" && !slices.Contains(issues, pr.Rank.IssueKey) {
			issues = append(issues, pr.Rank.IssueKey)
		}
	}
	excludedHeads, err := v.Store.ExcludedHeads(ctx, s.Repo, candidates)
	if err != nil {
		return nil, fmt.Errorf("read the excluded heads: %w", err)
	}
	var excluded []mergewindow.HeadRef
	for _, c := range candidates {
		if slices.Contains(excludedHeads[c.Number], c.Head) {
			excluded = append(excluded, mergewindow.HeadRef{Number: c.Number, Head: c.Head})
		}
	}
	slices.SortFunc(excluded, compareHeadRefs)
	revisions, err := v.Store.IssueRevisions(ctx, issues)
	if err != nil {
		return nil, fmt.Errorf("read the issues' revisions: %w", err)
	}
	facts := &mergewindow.BotFacts{InFlight: inFlight, Excluded: excluded, Revisions: map[int]string{}}
	for _, pr := range s.PullRequests {
		if revision, ok := revisions[pr.Rank.IssueKey]; ok {
			facts.Revisions[pr.Number] = revision
		}
	}
	return facts, nil
}

// WouldTake is whether the bot would take pr at its head (mergewindow.BotView): Ready holds there,
// with the window's own verdict of pr taken as free, and the bot did not exclude that head
// (BotFacts.Excluded). A fact Ready could not read answers unread, naming it, and so does a head
// GitHub has not answered mergeable or conflicting: it may be ready a moment later.
func (v View) WouldTake(ctx context.Context, s mergewindow.Snapshot, pr mergewindow.PullRequest) (bool, string) {
	if s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: pr.Number, Head: pr.Head}) {
		return false, ""
	}
	free := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
	r := Ready(pr, free, IssueResults{Read: true}, s.RequiredChecks, s.DefaultBranch, s.ApprovalCheck)
	if r.Ready {
		results, err := v.Bot.readIssue(ctx, s.Repo, pr, pr.Head, mergewindow.BaseHeads(s)[pr.BaseRef], s.RequiredChecks)
		if err != nil {
			v.Bot.log().Warn("dispatch: merge bot: read the issue's results for the merge window", "repo", s.Repo, "number", pr.Number,
				"issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
			return false, fmt.Sprintf("the Dispatch results of #%d's issue", pr.Number)
		}
		r = Ready(pr, free, results, s.RequiredChecks, s.DefaultBranch, s.ApprovalCheck)
	}
	switch {
	case r.Ready:
		return true, ""
	case r.Reason == LeftOutFactNotRead:
		return false, fmt.Sprintf("the %s of #%d", factWords(r.Fact), pr.Number)
	case r.Reason == LeftOutNotMergeable && pr.Mergeable == mergewindow.MergeableUnknown:
		return false, fmt.Sprintf("GitHub's mergeable answer of #%d", pr.Number)
	}
	return false, ""
}

// factWords is a LeftOutFact name as a line of the window's check run says it.
func factWords(fact string) string {
	switch fact {
	case LeftOutFactRank:
		return "delivery rank"
	case LeftOutFactIssueResults:
		return "Dispatch results of the issue"
	case LeftOutFactDefaultBranch:
		return "default branch"
	case LeftOutFactApprovalCarry:
		return "approval carry"
	case LeftOutFactApprovalCheck:
		return "approval check"
	}
	return fact
}

func compareHeadRefs(a, b mergewindow.HeadRef) int {
	return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Head, b.Head))
}
