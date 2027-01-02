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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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
	if !p.conflictAtReadBase() || p.ReadinessBaseOID == base {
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
	case p.conflictAtReadBase() || p.Mergeable == "MERGEABLE" && mergeMatches:
		out.Conflict = p.Mergeable
	case mergeOfOlderTrunk:
		out.Conflict, out.Base, out.MergeCommit, out.BaseBehindRead = p.Mergeable, merge.Parents.Nodes[0].OID, merge.OID, true
	case p.Mergeable == "UNKNOWN" || p.Mergeable == "CONFLICTING":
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
	var err error
	out.HeadChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, rules.Required)
	if err != nil {
		cost.leftUnreadError(repo.full, p.Number, "could not read the readiness head checks", err, "github_readiness_head_checks")
	} else if err := r.resolveReadinessRunApps(ctx, repo.windowRepo, p.Number, out, cost); err != nil {
		cost.leftUnreadError(repo.full, p.Number, "could not read the Apps of the readiness head check runs", err, "github_readiness_head_checks")
	}
	if out.MergeCommit != "" && !out.NonCandidate {
		out.MergeChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, merge.Checks, merge.OID, rules.Required)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness merge checks", err, "github_readiness_merge_checks")
		}
	}
	return out
}

func (r *WindowReconcile) resolveReadinessRunApps(ctx context.Context, repo windowRepo, number int, o *mergewindow.GitHubReadiness, cost *windowPassCost) error {
	if len(o.Rules.Required) == 0 {
		return nil // no stored run can be a required check without an App
	}
	var settlement []byte
	err := r.pool.QueryRow(ctx, `select settlement from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, o.Head).Scan(&settlement)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var held windowSettlement
	if err := json.Unmarshal(settlement, &held); err != nil {
		return fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo.full, number, o.Head, err)
	}
	var named []cistore.CheckRunRef
	for _, run := range held.evidence() {
		if run.AppID != 0 || !slices.Contains(o.Rules.Required, run.Name) || slices.ContainsFunc(o.HeadChecks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return g.Name == run.Name && uint64(g.Run) == run.ID
		}) {
			continue
		}
		app, err := r.checkRunApp(ctx, repo, run)
		if err != nil {
			cost.leftUnreadError(repo.full, number, "could not read the App of a readiness head check run", err, "github_readiness_head_checks")
			continue
		}
		run.AppID = app
		named = append(named, run)
	}
	if len(named) == 0 {
		return nil
	}
	return recordWindowRunApps(ctx, r.pool, repo.full, number, o.Head, named)
}

func (r *WindowReconcile) checkRunApp(ctx context.Context, repo windowRepo, run cistore.CheckRunRef) (uint64, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return 0, fmt.Errorf("read the App of check run %d: %w", run.ID, err)
	}
	answer, err := r.github.CheckRun(ctx, token, repo.owner, repo.name, int64(run.ID))
	if err != nil {
		return 0, fmt.Errorf("read the App of check run %d: %w", run.ID, err)
	}
	if answer.Name != run.Name || answer.AppID <= 0 {
		return 0, fmt.Errorf("GitHub answered check run %d as %q of App %d, want %q of a named App", run.ID, answer.Name, answer.AppID, run.Name)
	}
	return uint64(answer.AppID), nil
}

func (p windowGitHubPull) readinessPullIDs() (int64, int64) {
	repositoryID, repoErr := p.Repository.DatabaseID.Int64()
	pullID, pullErr := p.PullDatabaseID.Int64()
	if repoErr != nil || pullErr != nil || repositoryID <= 0 || pullID <= 0 {
		return 0, 0
	}
	return repositoryID, pullID
}

// conflictAtReadBase is whether p's CONFLICTING answer is GitHub's conflict result at the tip of
// the base branch that this read saw: GitHub names that tip as the pull request's base (baseRefOid)
// or as the first parent of its test merge. GitHub keeps a CONFLICTING answer from the base that it
// last computed a test merge on, and after the branch moves it can answer so for hours, with
// baseRefOid at a commit that the branch has left and no test merge at the tip. Such an answer is
// pending, as UNKNOWN is (githubReadiness), so the pull request is read in full (candidate) and the
// readiness repair asks GitHub again.
func (p windowGitHubPull) conflictAtReadBase() bool {
	if p.Mergeable != "CONFLICTING" || p.ReadinessBase == nil || p.ReadinessBase.Target.OID == "" {
		return false
	}
	base := p.ReadinessBase.Target.OID
	if p.ReadinessBaseOID == base {
		return true
	}
	merge := p.ReadinessMerge.commit
	return merge != nil && len(merge.Parents.Nodes) == 2 && merge.Parents.Nodes[0].OID == base
}

func readinessChecksNotBehind(checks *mergewindow.GitHubReadinessChecks, rules *mergewindow.GitHubReadinessRules, settlement, view []byte) bool {
	if checks == nil || rules == nil {
		return true
	}
	runs, err := readinessRecordRuns(settlement, view)
	if err != nil {
		return false
	}
	for _, run := range runs {
		if !slices.Contains(rules.Required, run.Name) {
			continue
		}
		apps := rules.Checks.CheckApps[run.Name]
		if len(apps) > 0 && run.AppID != 0 && !slices.Contains(apps, int64(run.AppID)) {
			continue
		}
		if !slices.ContainsFunc(checks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return g.Name == run.Name && (run.AppID == 0 || g.App == int64(run.AppID)) && g.Run > 0 && (run.AppID != 0 && uint64(g.Run) > run.ID ||
				uint64(g.Run) == run.ID && (run.Conclusion == "" || strings.EqualFold(run.Conclusion, g.Conclusion)))
		}) {
			return false
		}
	}
	return true
}

func readinessRecordRuns(settlement, view []byte) ([]cistore.CheckRunRef, error) {
	var runs []cistore.CheckRunRef
	if len(settlement) != 0 {
		held, err := windowSettlementAppRuns(settlement)
		if err != nil {
			return nil, err
		}
		runs = held
	}
	if len(view) != 0 {
		var held cievents.WindowChecks
		if err := json.Unmarshal(view, &held); err != nil {
			return nil, err
		}
		for _, run := range held.AppRuns {
			ref := cistore.CheckRunRef{Name: run.Name, ID: uint64(run.ID), AppID: uint64(run.AppID)}
			if run.Status == string(cievidence.RunCompleted) {
				ref.Conclusion = run.Conclusion
			}
			runs = append(runs, ref)
		}
	}
	return runs, nil
}
