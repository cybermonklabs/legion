package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	// A readiness check rollup reads up to five pages of a hundred contexts.
	windowReadinessCheckPages    = 5
	windowReadinessCheckPageSize = 100
)

// windowReadinessRollupNodes asks for page accounting and the identity, App and state of each
// check run or status context in a rollup.
const windowReadinessRollupNodes = `totalCount pageInfo{hasNextPage endCursor} nodes{__typename
  ... on CheckRun{id name databaseId status conclusion startedAt completedAt checkSuite{app{databaseId}}}
  ... on StatusContext{id context state createdAt}}`

// windowReadinessCheckArgs is shared by the first and continuation queries.
var windowReadinessCheckArgs = "first:" + strconv.Itoa(windowReadinessCheckPageSize)

// windowReadinessRollup asks for a commit and the first page of its checks.
var windowReadinessRollup = `{commit{oid} contexts(` + windowReadinessCheckArgs + `){` + windowReadinessRollupNodes + `}}`

// windowReadinessSelection asks for the current target commit and both check rollups. The
// current target is baseRef.target, not baseRefOid, which can lag a move of the branch.
var windowReadinessSelection = ` baseRef{target{oid}} readinessHead:statusCheckRollup` + windowReadinessRollup +
	` potentialMergeCommit{oid parents(first:3){nodes{oid}} readinessMerge:statusCheckRollup` + windowReadinessRollup + `}`

// windowReadinessOID reads one Git object identity from a nested GraphQL field.
type windowReadinessOID struct {
	OID string `json:"oid"`
}

// windowReadinessMerge is GitHub's test merge. Its two parent identities must
// match the observed base and head before the merge's check rollup is used.
type windowReadinessMerge struct {
	OID     string `json:"oid"`
	Parents struct {
		Nodes []windowReadinessOID `json:"nodes"`
	} `json:"parents"`
	Checks json.RawMessage `json:"readinessMerge"`
}

// windowReadinessRuleKey identifies one effective rules read during a pass.
type windowReadinessRuleKey struct{ repo, branch string }

// windowReadinessRuleResult holds the rules read and the policy watermark it checked.
type windowReadinessRuleResult struct {
	rules    windowRulesRead
	err      error
	started  time.Time
	policyAt time.Time
}

// rememberReadinessRules keeps the first rules read for a target in this pass. Reusing it
// with a later subject does not make it eligible to settle a newer policy invalidation.
func (c *windowPassCost) rememberReadinessRules(repo windowRepo, rules windowRulesRead, err error, started, policyAt time.Time) windowReadinessRuleResult {
	if c.readinessRules == nil {
		c.readinessRules = make(map[windowReadinessRuleKey]windowReadinessRuleResult)
	}
	result := windowReadinessRuleResult{rules: rules, err: err, started: started, policyAt: policyAt}
	c.readinessRules[windowReadinessRuleKey{repo.full, rules.branch}] = result
	return result
}

// windowReviewDecision distinguishes an explicit no-review answer from a missing
// or unrecognized GitHub decision.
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

// windowReadinessChecks reads a complete bounded rollup for sha and returns only
// the required contexts. Any incomplete or inconsistent page rejects the rollup.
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
			return nil, fmt.Errorf("decode check rollup page %d: %w", pageIndex+1, err)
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
			map[string]any{"owner": repo.owner, "name": repo.name, "oid": sha, "after": cursor}, &data, cost); err != nil {
			return nil, fmt.Errorf("read check rollup page %d: %w", pageIndex+2, err)
		}
		raw = data.Repository.Commit.Checks
	}
	return nil, fmt.Errorf("check rollup still has a continuation after %d pages", windowReadinessCheckPages)
}

// githubReadiness builds an observation scoped to the observed head and target commit.
// It reads rules and rollups only for candidates, and records why a required part was unread.
func (r *WindowReconcile) githubReadiness(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) *mergewindow.GitHubReadiness {
	if p.Head == "" || p.BaseRef == "" || p.ReadinessBase == nil || p.ReadinessBase.Target.OID == "" {
		return nil
	}
	base := p.ReadinessBase.Target.OID
	out := &mergewindow.GitHubReadiness{Head: p.Head, BaseRef: p.BaseRef, Base: base,
		Review: windowReviewDecision(p.ReviewDecision), Conflict: "UNKNOWN", ReadAt: started,
		NonCandidate: !repo.candidate(p)}
	merge := p.ReadinessMerge
	mergeMatches := merge != nil && merge.OID != "" && len(merge.Parents.Nodes) == 2 &&
		merge.Parents.Nodes[0].OID == base && merge.Parents.Nodes[1].OID == p.Head
	if mergeMatches {
		out.MergeCommit = merge.OID
	}
	if p.Mergeable == "CONFLICTING" || p.Mergeable == "MERGEABLE" && mergeMatches {
		out.Conflict = p.Mergeable
	}
	if out.NonCandidate {
		return out
	}
	ref := repo.trunk
	result, ok := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]
	if !ok {
		rulesStarted, err := r.windowClock(ctx)
		if err != nil {
			cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_rules")
			return out
		}
		policies, policyAt, err := r.readReadinessPolicies(ctx, repo.full)
		if err != nil {
			cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_policy")
			return out
		}
		begin := r.clock.Now()
		cost.readinessRuleReads++
		rules, err := r.readRules(ctx, repo.windowRepo, ref)
		rules.branch = ref
		if err == nil {
			err = r.verifyReadinessPolicies(ctx, repo.windowRepo, rules, policies)
		}
		cost.readinessRuleTime += r.clock.Now().Sub(begin)
		result = cost.rememberReadinessRules(repo.windowRepo, rules, err, rulesStarted, policyAt)
	}
	if result.err != nil {
		cost.leftUnread(repo.full, p.Number, result.err.Error(), "github_readiness_rules")
		return out
	}
	rules := result.rules
	out.Rules = &mergewindow.GitHubReadinessRules{Ref: ref, Required: rules.required, Reviews: rules.reviews, ReadAt: result.started, PolicyAt: result.policyAt,
		Checks: mergewindow.BranchRules{Read: true, CheckApps: rules.checkApps, MergeQueue: rules.mergeQueue}}
	var err error
	out.HeadChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, rules.required)
	if err != nil {
		cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_head_checks")
	}
	if mergeMatches {
		out.MergeChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, merge.Checks, merge.OID, rules.required)
		if err != nil {
			cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_merge_checks")
		}
	}
	return out
}

// readinessChecksNotBehind reports whether the rollup is compatible with the recorded CI
// settlement. Settlement cannot replace the complete rollup, but it can contradict a stale one.
func readinessChecksNotBehind(checks *mergewindow.GitHubReadinessChecks, rules *mergewindow.GitHubReadinessRules, settlement []byte) bool {
	if checks == nil || rules == nil || len(settlement) == 0 {
		return true
	}
	var s cistore.Summary
	if json.Unmarshal(settlement, &s) != nil {
		return false
	}
	for _, run := range windowAppRuns(s) {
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
