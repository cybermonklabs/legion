package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The current target is baseRef.target, not baseRefOid: GitHub can retain the latter after
// the branch moves. A positive merge answer must also name both parents of the test merge.
const windowReadinessRollupNodes = `totalCount pageInfo{hasNextPage endCursor} nodes{__typename
  ... on CheckRun{id name databaseId status conclusion startedAt completedAt checkSuite{app{databaseId}}}
  ... on StatusContext{id context state createdAt}}`

const windowReadinessRollup = `{commit{oid} contexts(first:100){` + windowReadinessRollupNodes + `}}`

const windowReadinessSelection = ` baseRef{target{oid}} readinessHead:statusCheckRollup` + windowReadinessRollup +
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

type windowReadinessRuleKey struct{ repo, branch string }

type windowReadinessRuleResult struct {
	rules    windowRulesRead
	err      error
	started  time.Time
	policyAt time.Time
}

// A pass reads effective rules once per target. An older read cannot settle a policy
// invalidation just because a later subject reused it.
func (c *windowPassCost) rememberReadinessRules(repo windowRepo, rules windowRulesRead, err error, started, policyAt time.Time) windowReadinessRuleResult {
	if c.readinessRules == nil {
		c.readinessRules = make(map[windowReadinessRuleKey]windowReadinessRuleResult)
	}
	result := windowReadinessRuleResult{rules: rules, err: err, started: started, policyAt: policyAt}
	c.readinessRules[windowReadinessRuleKey{repo.full, rules.branch}] = result
	return result
}

func windowReadinessReview(raw json.RawMessage) string {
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
	raw json.RawMessage, sha string, required []string) *mergewindow.GitHubReadinessChecks {
	out := &mergewindow.GitHubReadinessChecks{Commit: sha, Contexts: []mergewindow.GitHubCheckEvidence{}}
	if string(raw) == "null" {
		return out
	}
	total, count := -1, 0
	var seen map[string]bool
	var cursor string
	for pageIndex := range 5 {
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
		if json.Unmarshal(raw, &rollup) != nil || rollup.Commit.OID != sha || rollup.Contexts == nil {
			return nil
		}
		page := rollup.Contexts
		if page.Total == nil || *page.Total < 0 || *page.Total > 500 || page.Page == nil || page.Page.Next == nil ||
			page.Nodes == nil || total >= 0 && total != *page.Total {
			return nil
		}
		total = *page.Total
		count += len(page.Nodes)
		if count > total || *page.Page.Next && (count == total || len(page.Nodes) == 0 || page.Page.Cursor == "" || page.Page.Cursor == cursor) {
			return nil
		}
		if *page.Page.Next && seen == nil {
			seen = make(map[string]bool, total)
		}
		for _, n := range page.Nodes {
			if n == nil {
				return nil
			}
			if seen != nil {
				if n.ID == "" || seen[n.ID] {
					return nil
				}
				seen[n.ID] = true
			}
			switch n.Kind {
			case "CheckRun":
				if n.Name == "" || n.Run <= 0 || n.Status == "" {
					return nil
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
					return nil
				}
				if slices.Contains(required, n.Context) {
					out.Contexts = append(out.Contexts, mergewindow.GitHubCheckEvidence{Name: n.Context, State: n.State, At: n.At})
				}
			default:
				return nil
			}
		}
		if !*page.Page.Next {
			if count == total {
				return out
			}
			return nil
		}
		if pageIndex == 4 {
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
		contexts(first:100,after:$after){`+windowReadinessRollupNodes+`}}}}} rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "oid": sha, "after": cursor}, &data, cost); err != nil {
			return nil
		}
		raw = data.Repository.Commit.Checks
	}
	return nil
}

func (r *WindowReconcile) githubReadiness(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) *mergewindow.GitHubReadiness {
	if p.Head == "" || p.BaseRef == "" || p.ReadinessBase == nil || p.ReadinessBase.Target.OID == "" {
		return nil
	}
	base := p.ReadinessBase.Target.OID
	out := &mergewindow.GitHubReadiness{Head: p.Head, BaseRef: p.BaseRef, Base: base,
		Review: windowReadinessReview(p.ReviewDecision), Conflict: "UNKNOWN", ReadAt: started,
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
	out.HeadChecks = r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, rules.required)
	if mergeMatches {
		out.MergeChecks = r.windowReadinessChecks(ctx, repo.windowRepo, cost, merge.Checks, merge.OID, rules.required)
	}
	return out
}

// The CI record cannot stand in for a complete rollup. It can contradict an apparent success:
// for example, an older GraphQL answer can miss a newer run from the App pinned by a rule.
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
