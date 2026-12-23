package mergebot

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type View struct {
	Bot   *Bot
	Store ViewStore
	Takes *TakeCache
}

type TakeCache struct {
	mu      sync.Mutex
	answers map[takeKey]takeAnswer
}

type takeKey struct {
	repo   string
	number int
}

type takeAnswer struct {
	digest [sha256.Size]byte
	take   bool
}

func (v View) takeDigest(s mergewindow.Snapshot, pr mergewindow.PullRequest) (digest [sha256.Size]byte, ok bool) {
	if s.Bot == nil {
		return digest, false
	}
	encoded, err := json.Marshal(struct {
		Mode          string
		PullRequest   mergewindow.PullRequest
		Base          string
		Required      []string
		DefaultBranch string
		ApprovalCheck mergewindow.ApprovalCheck
		Revision      string
	}{v.Bot.Modes.Of(s.Repo), pr, mergewindow.BaseHeads(s)[pr.BaseRef], s.RequiredChecks, s.DefaultBranch, s.ApprovalCheck, s.Bot.Revisions[pr.Number]})
	if err != nil {
		return digest, false
	}
	return sha256.Sum256(encoded), true
}

func (c *TakeCache) answer(key takeKey, digest [sha256.Size]byte) (take, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, found := c.answers[key]
	return kept.take, found && kept.digest == digest
}

func (c *TakeCache) keep(key takeKey, digest [sha256.Size]byte, take bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[takeKey]takeAnswer{}
	}
	c.answers[key] = takeAnswer{digest: digest, take: take}
}

type ViewStore interface {
	InFlightMembers(ctx context.Context, repo string) ([]mergewindow.HeadRef, error)
	ExcludedHeads(ctx context.Context, repo string, candidates []Member) (map[int][]string, error)
	IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error)
}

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
	revisions, err := v.Store.IssueRevisions(ctx, s.Repo, issues)
	if err != nil {
		return nil, fmt.Errorf("read the issues' revisions: %w", err)
	}
	facts := &mergewindow.BotFacts{InFlight: inFlight, Excluded: excluded, Revisions: map[int]string{}}
	for _, pr := range s.PullRequests {
		if revision, ok := revisions[pr.Rank.IssueKey]; ok {
			facts.Revisions[pr.Number] = revision
		}
	}
	if v.Takes != nil {
		v.Takes.forgetClosed(s)
	}
	return facts, nil
}

func (c *TakeCache) forgetClosed(s mergewindow.Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.answers {
		if key.repo == s.Repo && !slices.ContainsFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == key.number }) {
			delete(c.answers, key)
		}
	}
}

func (v View) WouldTake(ctx context.Context, s mergewindow.Snapshot, pr mergewindow.PullRequest) (bool, string) {
	if s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: pr.Number, Head: pr.Head}) {
		return false, ""
	}
	free := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
	r := Ready(pr, free, IssueResults{Read: true}, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck)
	if !r.Ready {
		return takeOf(r, pr)
	}
	key := takeKey{repo: s.Repo, number: pr.Number}
	digest, cached := v.takeDigest(s, pr)
	cached = cached && v.Takes != nil
	if cached {
		if take, held := v.Takes.answer(key, digest); held {
			return take, ""
		}
	}
	results, err := v.Bot.readIssue(ctx, s.Repo, pr, pr.Head, mergewindow.BaseHeads(s)[pr.BaseRef])
	if err != nil {
		v.Bot.log().Warn("dispatch: merge bot: read the issue's results for the merge window", "repo", s.Repo, "number", pr.Number,
			"issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
		return false, fmt.Sprintf("the Dispatch results of #%d's issue", pr.Number)
	}
	take, unread := takeOf(Ready(pr, free, results, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck), pr)
	if cached && unread == "" {
		v.Takes.keep(key, digest, take)
	}
	return take, unread
}

func takeOf(r Readiness, pr mergewindow.PullRequest) (bool, string) {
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

func factWords(fact string) string {
	switch fact {
	case LeftOutFactRank:
		return "delivery rank"
	case LeftOutFactIssueResults:
		return "Dispatch results of the issue"
	case LeftOutFactDefaultBranch:
		return "default branch"
	case LeftOutFactApprovalCheck:
		return "approval check"
	}
	return fact
}

func compareHeadRefs(a, b mergewindow.HeadRef) int {
	return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Head, b.Head))
}
