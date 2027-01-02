package delivery

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowReadinessOID struct {
	OID string `json:"oid"`
}

type windowReadinessMerge struct {
	OID     string `json:"oid"`
	Parents struct {
		Nodes []windowReadinessOID `json:"nodes"`
	} `json:"parents"`
}

type windowReadinessMergeProjection struct {
	present bool
	commit  *windowReadinessMerge
	err     error
}

func (p *windowReadinessMergeProjection) UnmarshalJSON(raw []byte) error {
	var commit *windowReadinessMerge
	if err := json.Unmarshal(raw, &commit); err != nil {
		*p = windowReadinessMergeProjection{present: true, err: err}
		return nil
	}
	*p = windowReadinessMergeProjection{present: true, commit: commit}
	return nil
}

type windowReadinessRuleKey struct{ repo, branch string }

type windowReadinessRuleResult struct {
	rules   mergewindow.GitHubReadinessRules
	err     error
	started time.Time
}

func (c *windowPassCost) rememberReadinessRules(repo windowRepo, ref string, rules mergewindow.GitHubReadinessRules, err error, started time.Time) windowReadinessRuleResult {
	if c.readinessRules == nil {
		c.readinessRules = make(map[windowReadinessRuleKey]windowReadinessRuleResult)
	}
	result := windowReadinessRuleResult{rules: rules, err: err, started: started}
	c.readinessRules[windowReadinessRuleKey{repo.full, ref}] = result
	return result
}

// readinessRules answers the rules GitHub applies to ref of repo, read once a pass: the read cost
// holds where this pass read them, else a read now, which cost then holds
// (rememberReadinessRules). A failure to read the database clock answers its error and keeps
// nothing, so a later call reads again.
func (r *WindowReconcile) readinessRules(ctx context.Context, repo windowReadinessRepo, ref string, cost *windowPassCost) windowReadinessRuleResult {
	if result, ok := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]; ok {
		return result
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return windowReadinessRuleResult{err: windowReadFailure{err}}
	}
	begin := r.clock.Now()
	cost.readinessRuleReads++
	rules, err := r.readRules(ctx, repo.windowRepo, ref)
	if err != nil {
		err = windowReadFailure{err}
	}
	cost.readinessRuleTime += r.clock.Now().Sub(begin)
	return cost.rememberReadinessRules(repo.windowRepo, ref, rules, err, started)
}

func (r *WindowReconcile) readinessClassicOff(ctx context.Context, repo windowRepo, ref string, cost *windowPassCost) bool {
	key := windowReadinessRuleKey{repo.full, ref}
	if off, ok := cost.readinessClassicOff[key]; ok {
		return off
	}
	protected, err := r.readClassicProtection(ctx, repo, ref)
	if err != nil {
		r.logger.Warn("dispatch: classic branch protection unread, so only approvals at the head count", "repo", repo.full, "branch", ref, "error", err)
	}
	if cost.readinessClassicOff == nil {
		cost.readinessClassicOff = make(map[windowReadinessRuleKey]bool)
	}
	cost.readinessClassicOff[key] = err == nil && !protected
	return cost.readinessClassicOff[key]
}

func (r *WindowReconcile) readClassicProtection(ctx context.Context, repo windowRepo, ref string) (bool, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return false, err
	}
	return r.github.ClassicBranchProtection(ctx, token, repo.owner, repo.name, ref)
}

type windowTrunkCommitKey struct{ repo, tip, commit string }

// trunkHolds is whether commit is in the history of tip, the tip of repo's default branch that a
// read saw, as GitHub's comparison tip...commit answers it (githubapp.Client.CommitOnBranch), asked
// once a pass for each pair. A comparison that fails answers false and keeps nothing, so the pull
// request's conflict result stays unread and a later read asks again.
func (r *WindowReconcile) trunkHolds(ctx context.Context, repo windowReadinessRepo, tip, commit string, number int, cost *windowPassCost) bool {
	key := windowTrunkCommitKey{repo.full, tip, commit}
	if holds, ok := cost.readinessTrunkCommits[key]; ok {
		return holds
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	var holds bool
	if err == nil {
		holds, err = r.github.CommitOnBranch(ctx, token, repo.owner, repo.name, tip, commit)
	}
	if err != nil {
		cost.leftUnreadError(repo.full, number, "could not read whether the test merge's base is in the default branch",
			windowReadFailure{err}, "github_readiness_conflict")
		return false
	}
	if cost.readinessTrunkCommits == nil {
		cost.readinessTrunkCommits = make(map[windowTrunkCommitKey]bool)
	}
	cost.readinessTrunkCommits[key] = holds
	return holds
}

func windowReviewDecision(raw json.RawMessage) string {
	switch string(raw) {
	case `"APPROVED"`:
		return "APPROVED"
	case `"REVIEW_REQUIRED"`:
		return "REVIEW_REQUIRED"
	case `"CHANGES_REQUESTED"`:
		return "CHANGES_REQUESTED"
	case `null`:
		return "NONE"
	default:
		return ""
	}
}

func (r *WindowReconcile) githubReadiness(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) *mergewindow.GitHubReadiness {
	if p.Head == "" || p.BaseRef == "" || p.ReadinessBase == nil || p.ReadinessBase.Target.OID == "" {
		return nil
	}
	base := p.ReadinessBase.Target.OID
	out := &mergewindow.GitHubReadiness{Head: p.Head, BaseRef: p.BaseRef, Base: base,
		Review: windowReviewDecision(p.ReviewDecision), Conflict: "UNKNOWN", ReadAt: started,
		NonCandidate: !repo.candidate(p)}
	if p.Mergeable != "CONFLICTING" || p.ReadinessBaseOID == base {
		out.RepositoryID, out.PullID = p.readinessPullIDs()
	}
	if p.ReviewRequests != nil {
		out.OpenReviewRequests = p.ReviewRequests.TotalCount
	}
	projection := p.ReadinessMerge
	merge := projection.commit
	mergeRead := merge != nil && merge.OID != "" && len(merge.Parents.Nodes) == 2 &&
		merge.Parents.Nodes[0].OID != "" && merge.Parents.Nodes[1].OID != ""
	mergeMatches := mergeRead && merge.Parents.Nodes[0].OID == base && merge.Parents.Nodes[1].OID == p.Head
	// Where the default branch moves faster than GitHub computes test merges, GitHub answers
	// MERGEABLE with a test merge of the head on an older commit of the branch, for hours. Where
	// GitHub's answer is for the default branch and that commit is in the history of the tip that
	// this read saw, the answer is its conflict result at that commit, as a read there would have
	// stored it, so the facts keep it at that commit (BaseBehindRead): the window counts it outside
	// a landing as it counts its last answer after a push (ReadinessBeforePush), and a landing's
	// member is read again. A test merge on a commit outside that history, as one that GitHub kept
	// from the branch that a retargeted pull request left, answers nothing.
	mergeOfOlderTrunk := p.Mergeable == "MERGEABLE" && mergeRead && !mergeMatches && !out.NonCandidate &&
		merge.Parents.Nodes[1].OID == p.Head && repo.trunk != "" && p.BaseRef == repo.trunk &&
		r.trunkHolds(ctx, repo, base, merge.Parents.Nodes[0].OID, p.Number, cost)
	if mergeMatches {
		out.MergeCommit = merge.OID
	}
	switch {
	case p.Mergeable == "CONFLICTING" || p.Mergeable == "MERGEABLE" && mergeMatches:
		out.Conflict = p.Mergeable
	case mergeOfOlderTrunk:
		out.Conflict, out.Base, out.MergeCommit, out.BaseBehindRead = p.Mergeable, merge.Parents.Nodes[0].OID, merge.OID, true
	case p.Mergeable == "UNKNOWN":
		out.MergeabilityPending = true
	case p.Mergeable == "MERGEABLE":
		staleBase := mergeRead && merge.Parents.Nodes[0].OID == p.ReadinessBaseOID && merge.Parents.Nodes[1].OID == p.Head
		nullMerge := projection.present && merge == nil && projection.err == nil
		out.MergeabilityPending = staleBase || nullMerge
	}
	if out.NonCandidate && !repo.readsReviewCheckPolicy(p) {
		return out
	}
	// GitHub answered the facts, its review decision among them, under the rules it applied when
	// their query ran. The facts keep rules read before that query (readReadinessBatch reads them
	// first): rules read after it may be newer than the ones the facts answer, which would then
	// pass as current, where older rules make the facts stale and owe them another read.
	ref := windowReadinessRulesRef(p)
	result := r.readinessRules(ctx, repo, ref, cost)
	if result.err != nil {
		cost.leftUnreadError(repo.full, p.Number, "could not read the readiness rules", result.err, "github_readiness_rules")
		return out
	}
	if result.started.After(started) {
		cost.leftUnread(repo.full, p.Number, "the rules of "+ref+" were read after the pull request's facts", "github_readiness_rules")
		return out
	}
	rules := result.rules
	rules.ReadAt = result.started
	out.Rules = &rules
	return out
}

func (p windowGitHubPull) readinessPullIDs() (int64, int64) {
	repositoryID, repoErr := p.Repository.DatabaseID.Int64()
	pullID, pullErr := p.PullDatabaseID.Int64()
	if repoErr != nil || pullErr != nil || repositoryID <= 0 || pullID <= 0 {
		return 0, 0
	}
	return repositoryID, pullID
}
