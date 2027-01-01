package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	windowReadinessCheckPages    = 5
	windowReadinessCheckPageSize = 100
)

const windowReadinessRollupNodes = `totalCount pageInfo{hasNextPage endCursor} nodes{__typename
  ... on CheckRun{id name databaseId status conclusion startedAt completedAt checkSuite{app{databaseId}}}
  ... on StatusContext{id context state createdAt}}`

var windowReadinessCheckArgs = "first:" + strconv.Itoa(windowReadinessCheckPageSize)

var windowReadinessRollup = `{commit{oid} contexts(` + windowReadinessCheckArgs + `){` + windowReadinessRollupNodes + `}}`

var windowReadinessSelection = ` baseRef{target{oid}} readinessHead:statusCheckRollup` + windowReadinessRollup +
	` potentialMergeCommit{oid parents(first:3){nodes{oid}} readinessMerge:statusCheckRollup` + windowReadinessRollup + `}`

type windowReadinessOID struct {
	OID string `json:"oid"`
}

type windowReadinessMerge struct {
	OID     string `json:"oid"`
	Parents struct {
		Nodes []windowReadinessOID `json:"nodes"`
	} `json:"parents"`
	Checks json.RawMessage `json:"readinessMerge"`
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
	rules    windowRulesRead
	err      error
	started  time.Time
	policyAt time.Time
	carried  bool
}

type windowReadinessPolicyFence struct {
	checked time.Time
	at      *time.Time
	err     error
}

func (c *windowPassCost) rememberReadinessRules(repo windowRepo, rules windowRulesRead, err error, started, policyAt time.Time) windowReadinessRuleResult {
	if c.readinessRules == nil {
		c.readinessRules = make(map[windowReadinessRuleKey]windowReadinessRuleResult)
	}
	result := windowReadinessRuleResult{rules: rules, err: err, started: started, policyAt: policyAt}
	c.readinessRules[windowReadinessRuleKey{repo.full, rules.branch}] = result
	return result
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

func (r *WindowReconcile) windowReadinessChecks(ctx context.Context, repo windowRepo, cost *windowPassCost,
	raw json.RawMessage, sha string, required []string) (*mergewindow.GitHubReadinessChecks, error) {
	out := &mergewindow.GitHubReadinessChecks{Commit: sha, Contexts: []mergewindow.GitHubCheckEvidence{}}
	if string(raw) == "null" {
		return out, nil
	}
	total, count := -1, 0
	var seen map[string]bool
	var cursor string
	for pageIndex := range windowReadinessCheckPages {
		var rollup struct {
			Commit   windowReadinessOID `json:"commit"`
			Contexts *struct {
				Total *int `json:"totalCount"`
				Page  *struct {
					Next   *bool  `json:"hasNextPage"`
					Cursor string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []*struct {
					Kind       string    `json:"__typename"`
					ID         string    `json:"id"`
					Name       string    `json:"name"`
					Run        int64     `json:"databaseId"`
					Status     string    `json:"status"`
					Conclusion string    `json:"conclusion"`
					Context    string    `json:"context"`
					State      string    `json:"state"`
					At         time.Time `json:"createdAt"`
					Started    time.Time `json:"startedAt"`
					Completed  time.Time `json:"completedAt"`
					Suite      struct {
						App struct {
							ID int64 `json:"databaseId"`
						} `json:"app"`
					} `json:"checkSuite"`
				} `json:"nodes"`
			} `json:"contexts"`
		}
		if err := json.Unmarshal(raw, &rollup); err != nil {
			return nil, windowReadFailure{fmt.Errorf("decode check rollup page %d: %w", pageIndex+1, err)}
		}
		if rollup.Commit.OID != sha {
			return nil, fmt.Errorf("check rollup page %d answered commit %q, want %q", pageIndex+1, rollup.Commit.OID, sha)
		}
		if rollup.Contexts == nil {
			return nil, fmt.Errorf("check rollup page %d omitted contexts", pageIndex+1)
		}
		page := rollup.Contexts
		if page.Total == nil || *page.Total < 0 || page.Page == nil || page.Page.Next == nil || page.Nodes == nil {
			return nil, fmt.Errorf("check rollup page %d omitted its count, pagination or nodes", pageIndex+1)
		}
		if *page.Total > windowReadinessCheckPages*windowReadinessCheckPageSize {
			return nil, fmt.Errorf("check rollup has %d contexts, limit %d", *page.Total, windowReadinessCheckPages*windowReadinessCheckPageSize)
		}
		if total >= 0 && total != *page.Total {
			return nil, fmt.Errorf("check rollup count changed from %d to %d on page %d", total, *page.Total, pageIndex+1)
		}
		total = *page.Total
		count += len(page.Nodes)
		if count > total || *page.Page.Next && (count == total || len(page.Nodes) == 0 || page.Page.Cursor == "" || page.Page.Cursor == cursor) {
			return nil, fmt.Errorf("check rollup page %d has an inconsistent count or continuation cursor", pageIndex+1)
		}
		if *page.Page.Next && seen == nil {
			seen = make(map[string]bool, total)
		}
		for _, n := range page.Nodes {
			if n == nil {
				return nil, fmt.Errorf("check rollup page %d contains a null node", pageIndex+1)
			}
			if seen != nil {
				if n.ID == "" || seen[n.ID] {
					return nil, fmt.Errorf("check rollup page %d has a missing or repeated node ID", pageIndex+1)
				}
				seen[n.ID] = true
			}
			switch n.Kind {
			case "CheckRun":
				if n.Name == "" || n.Run <= 0 || n.Status == "" {
					return nil, fmt.Errorf("check rollup page %d has a check run without its name, run ID or status", pageIndex+1)
				}
				if slices.Contains(required, n.Name) {
					at := n.Completed
					if at.IsZero() {
						at = n.Started
					}
					out.Contexts = append(out.Contexts, mergewindow.GitHubCheckEvidence{Name: n.Name,
						App: n.Suite.App.ID, Run: n.Run, State: n.Status, Conclusion: n.Conclusion, At: at})
				}
			case "StatusContext":
				if n.Context == "" || n.State == "" || n.At.IsZero() {
					return nil, fmt.Errorf("check rollup page %d has a status context without its name, state or time", pageIndex+1)
				}
				if slices.Contains(required, n.Context) {
					out.Contexts = append(out.Contexts, mergewindow.GitHubCheckEvidence{Name: n.Context, State: n.State, At: n.At})
				}
			default:
				return nil, fmt.Errorf("check rollup page %d has unsupported node type %q", pageIndex+1, n.Kind)
			}
		}
		if !*page.Page.Next {
			if count == total {
				return out, nil
			}
			return nil, fmt.Errorf("check rollup ended with %d of %d contexts", count, total)
		}
		if pageIndex == windowReadinessCheckPages-1 {
			break
		}
		cursor = page.Page.Cursor
		var data struct {
			Repository struct {
				Commit struct {
					Checks json.RawMessage `json:"statusCheckRollup"`
				} `json:"object"`
			} `json:"repository"`
		}
		if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$oid:GitObjectID!,$after:String!){
		repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{statusCheckRollup{commit{oid}
		contexts(`+windowReadinessCheckArgs+`,after:$after){`+windowReadinessRollupNodes+`}}}}} rateLimit{cost}}`,
			windowCheckPageVariables{Owner: repo.owner, Name: repo.name, OID: sha, After: cursor}, &data, cost); err != nil {
			return nil, windowReadFailure{fmt.Errorf("read check rollup page %d: %w", pageIndex+2, err)}
		}
		if raw = data.Repository.Commit.Checks; len(raw) == 0 || string(raw) == "null" {
			return nil, fmt.Errorf("check rollup page %d answered no rollup", pageIndex+2)
		}
	}
	return nil, fmt.Errorf("check rollup still has a continuation after %d pages", windowReadinessCheckPages)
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
	if mergeMatches {
		out.MergeCommit = merge.OID
	}
	switch {
	case p.Mergeable == "CONFLICTING" || p.Mergeable == "MERGEABLE" && mergeMatches:
		out.Conflict = p.Mergeable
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
	ref := windowReadinessRulesRef(p)
	key := windowReadinessRuleKey{repo.full, ref}
	result, ok := cost.readinessRules[key]
	if ok && result.carried {
		fence, seen := cost.readinessPolicyFences[repo.full]
		if !seen || !fence.checked.Equal(started) {
			fence = windowReadinessPolicyFence{checked: started}
			fence.err = r.pool.QueryRow(ctx, `select max(recorded_at) from merge_window_readiness_policy_fences where repo = $1`,
				repo.full).Scan(&fence.at)
			if cost.readinessPolicyFences == nil {
				cost.readinessPolicyFences = make(map[string]windowReadinessPolicyFence)
			}
			cost.readinessPolicyFences[repo.full] = fence
		}
		ok = fence.err == nil && started.Before(result.started.Add(windowReadinessSweepInterval)) &&
			(fence.at == nil && result.policyAt.IsZero() || fence.at != nil && fence.at.Equal(result.policyAt))
	}
	if !ok {
		rulesStarted, err := r.windowClock(ctx)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness rules clock", windowReadFailure{err}, "github_readiness_rules")
			return out
		}
		policies, policyAt, err := r.readReadinessPolicies(ctx, repo.full)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness policy", windowReadFailure{err}, "github_readiness_policy")
			return out
		}
		begin := r.clock.Now()
		cost.readinessRuleReads++
		rules, err := r.readRules(ctx, repo.windowRepo, ref)
		rules.branch = ref
		if err != nil {
			err = windowReadFailure{err}
		} else {
			err = r.verifyReadinessPolicies(ctx, repo.windowRepo, rules, policies)
		}
		cost.readinessRuleTime += r.clock.Now().Sub(begin)
		result = cost.rememberReadinessRules(repo.windowRepo, rules, err, rulesStarted, policyAt)
	}
	if result.err != nil {
		cost.leftUnreadError(repo.full, p.Number, "could not read or verify the readiness rules", result.err, "github_readiness_rules")
		return out
	}
	rules := result.rules
	out.Rules = &mergewindow.GitHubReadinessRules{Ref: ref, Required: rules.required, Reviews: rules.reviews, ReadAt: result.started, PolicyAt: result.policyAt,
		Checks: mergewindow.BranchRules{Read: true, CheckApps: rules.checkApps, MergeQueue: rules.mergeQueue}}
	var err error
	out.HeadChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, rules.required)
	if err != nil {
		cost.leftUnreadError(repo.full, p.Number, "could not read the readiness head checks", err, "github_readiness_head_checks")
	}
	if mergeMatches && !out.NonCandidate {
		out.MergeChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, merge.Checks, merge.OID, rules.required)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness merge checks", err, "github_readiness_merge_checks")
		}
	}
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

func readinessChecksNotBehind(checks *mergewindow.GitHubReadinessChecks, rules *mergewindow.GitHubReadinessRules, settlement []byte) bool {
	if checks == nil || rules == nil || len(settlement) == 0 {
		return true
	}
	runs, err := windowSettlementAppRuns(settlement)
	if err != nil {
		return false
	}
	for _, run := range runs {
		if !slices.Contains(rules.Required, run.Name) {
			continue
		}
		apps := rules.Checks.CheckApps[run.Name]
		if len(apps) > 0 && !slices.Contains(apps, int64(run.AppID)) {
			continue
		}
		if !slices.ContainsFunc(checks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return g.Name == run.Name && g.App == int64(run.AppID) && g.Run > 0 && (uint64(g.Run) > run.ID ||
				uint64(g.Run) == run.ID && (run.Conclusion == "" || strings.EqualFold(run.Conclusion, g.Conclusion)))
		}) {
			return false
		}
	}
	return true
}
