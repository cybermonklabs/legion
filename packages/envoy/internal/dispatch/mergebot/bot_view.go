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

// View is the bot's view of the window (mergewindow.BotView): Bot's modes and readiness rule over
// Store's records. The evaluator reads it where startup_github_loops.go builds both. Takes, where
// set, keeps WouldTake's answers between passes (TakeCache).
type View struct {
	Bot   *Bot
	Store ViewStore
	Takes *TakeCache
}

// TakeCache keeps, by repository and number, each pull request's last WouldTake answer that read
// every fact, with the digest of what it was decided from (takeDigest), so a pass that finds the
// same digest asks none of the readers again: a judging pass asks WouldTake of every pull request
// that may hold by rank, and the issue results read takes several queries, GitHub's check runs and
// the conflict worker. Its zero value is ready to use.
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
	take   mergewindow.BotTake
}

// takeDigest is the digest of every input of WouldTake's answer of pr in s, apart from the
// exclusion it checks first: the repository's bot mode, which decides whether the design gate is
// read, the pull request's facts as the snapshot holds them, the head of its base branch, the
// repository's required checks, the Apps its rules take each of them from (BranchRules.CheckApps),
// which decide whose run of a check counts, its default branch and approval check, and its issue's
// revision (BotFacts.Revisions), which moves with every write of what the results read. ok is false
// where s carries no bot facts.
func (v View) takeDigest(s mergewindow.Snapshot, pr mergewindow.PullRequest) (digest [sha256.Size]byte, ok bool) {
	if s.Bot == nil {
		return digest, false
	}
	encoded, err := json.Marshal(struct {
		Mode          string
		PullRequest   mergewindow.PullRequest
		Base          string
		Required      []string
		CheckApps     map[string][]int64
		DefaultBranch string
		ApprovalCheck mergewindow.ApprovalCheck
		Revision      string
	}{v.Bot.Modes.Of(s.Repo), pr, mergewindow.BaseHeads(s)[pr.BaseRef], s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck,
		s.Bot.Revisions[pr.Number]})
	if err != nil {
		return digest, false
	}
	return sha256.Sum256(encoded), true
}

func (c *TakeCache) answer(key takeKey, digest [sha256.Size]byte) (take mergewindow.BotTake, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, found := c.answers[key]
	return kept.take, found && kept.digest == digest
}

func (c *TakeCache) keep(key takeKey, digest [sha256.Size]byte, take mergewindow.BotTake) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[takeKey]takeAnswer{}
	}
	c.answers[key] = takeAnswer{digest: digest, take: take}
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
	// design gate are computed from: its newest event, its newest design-gate change, the newest
	// write of its plan, of a run of one of its acceptance steps or of a step that names a pull
	// request, and the open heads of repo the gate places for it by explicit claims. An issue
	// Dispatch holds no row of is left out.
	IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error)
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

// forgetClosed drops the answers of s's repository whose pull request s does not hold open.
func (c *TakeCache) forgetClosed(s mergewindow.Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.answers {
		if key.repo == s.Repo && !slices.ContainsFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == key.number }) {
			delete(c.answers, key)
		}
	}
}

// WouldTake is what the bot would do with pr at its head (mergewindow.BotView), with the window's
// own verdict of pr taken as free, where the bot did not exclude that head (BotFacts.Excluded): take
// it where Ready holds there, and take it once the facts that wait for the CI of its head pass where
// RunningHolds does, naming the before_merge checks that wait for that CI (BotTake.Running and
// Checks). It reads the issue's results where Ready's facts before them hold, and also where a
// required check still runs at a pull request the window's facts make a running holder
// (mergewindow.RunningHolder). A fact Ready could not read answers unread, naming it, and so does a
// head GitHub has not answered mergeable or conflicting: it may be ready a moment later; so do
// results not read of a running holder. An answer that read every fact is kept in Takes, and given
// again while its digest stands (takeDigest).
func (v View) WouldTake(ctx context.Context, s mergewindow.Snapshot, pr mergewindow.PullRequest) mergewindow.BotTake {
	if s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: pr.Number, Head: pr.Head}) {
		return mergewindow.BotTake{}
	}
	free := mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free}
	r := Ready(pr, free, IssueResults{Read: true}, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck)
	if !r.Ready && !RunningHolds(pr, IssueResults{Read: true}, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck) {
		return takeOf(r, pr)
	}
	key := takeKey{repo: s.Repo, number: pr.Number}
	digest, cached := v.takeDigest(s, pr)
	cached = cached && v.Takes != nil
	if cached {
		if take, held := v.Takes.answer(key, digest); held {
			return take
		}
	}
	results, err := v.Bot.readIssue(ctx, s.Repo, pr, pr.Head, mergewindow.BaseHeads(s)[pr.BaseRef])
	if err != nil {
		v.Bot.log().Warn("dispatch: merge bot: read the issue's results for the merge window", "repo", s.Repo, "number", pr.Number,
			"issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
		return mergewindow.BotTake{Unread: fmt.Sprintf("the Dispatch results of #%d's issue", pr.Number)}
	}
	r = Ready(pr, free, results, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck)
	take := takeOf(r, pr)
	switch {
	case r.Ready:
	case RunningHolds(pr, results, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck):
		take = mergewindow.BotTake{Running: true, Checks: slices.Clone(results.NotCompletedRuns)}
	default:
		// A running holder's results not read answer unread, after the design gate, as Ready orders
		// them (issueReadiness).
		if issue := issueReadiness(results); issue.Reason == LeftOutFactNotRead {
			take = takeOf(issue, pr)
		}
	}
	if cached && take.Unread == "" {
		v.Takes.keep(key, digest, take)
	}
	return take
}

// takeOf is WouldTake's answer of r, Ready's answer of pr.
func takeOf(r Readiness, pr mergewindow.PullRequest) mergewindow.BotTake {
	switch {
	case r.Ready:
		return mergewindow.BotTake{Take: true}
	case r.Reason == LeftOutFactNotRead:
		return mergewindow.BotTake{Unread: fmt.Sprintf("the %s of #%d", factWords(r.Fact), pr.Number)}
	case r.Reason == LeftOutNotMergeable && pr.Mergeable == mergewindow.MergeableUnknown:
		return mergewindow.BotTake{Unread: fmt.Sprintf("GitHub's mergeable answer of #%d", pr.Number)}
	}
	return mergewindow.BotTake{}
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
	case LeftOutFactApprovalCheck:
		return "approval check"
	}
	return fact
}

func compareHeadRefs(a, b mergewindow.HeadRef) int {
	return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Head, b.Head))
}
