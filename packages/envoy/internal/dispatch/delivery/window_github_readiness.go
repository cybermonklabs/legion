package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	rules    windowRulesRead
	err      error
	started  time.Time
	policyAt time.Time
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
			windowCheckPageVariables{Owner: repo.owner, Name: repo.name, OID: sha, After: cursor}, &data, cost); err != nil {
			return nil, fmt.Errorf("read check rollup page %d: %w", pageIndex+2, err)
		}
		raw = data.Repository.Commit.Checks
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
	if p.Mergeable == "CONFLICTING" && p.ReadinessBaseOID == base {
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
	if out.NonCandidate {
		return out
	}
	ref := windowReadinessRulesRef(p)
	result, ok := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]
	if !ok {
		rulesStarted, err := r.windowClock(ctx)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness rules clock", err, "github_readiness_rules")
			return out
		}
		policies, policyAt, err := r.readReadinessPolicies(ctx, repo.full)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness policy", err, "github_readiness_policy")
			return out
		}
		begin := r.clock.Now()
		cost.readinessRuleReads++
		rules, err := r.readRules(ctx, repo.windowRepo, ref)
		rules.branch = ref
		if err == nil {
			err = r.verifyReadinessPolicies(ctx, repo.windowRepo, rules, ref == repo.trunk, policies)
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
	} else if unread, skipped, waiting, err := r.resolveReadinessRunApps(ctx, repo.windowRepo, p.Number, out, cost); err != nil || unread != 0 {
		cause := "could not read the Apps of the readiness head check runs"
		if unread != 0 {
			cause = fmt.Sprintf("could not read the Apps of %d readiness head check runs", unread)
		}
		if skipped != 0 {
			cause += fmt.Sprintf(", %d of them past the bound of %d lookups a pass", skipped, windowReadinessRunAppReads)
		}
		if waiting != 0 {
			cause += fmt.Sprintf(", %d of them whose lookup failed less than %s ago", waiting, windowReadinessRunAppRetry)
		}
		cost.leftUnreadError(repo.full, p.Number, cause, err, "github_readiness_head_checks")
	}
	if mergeMatches {
		out.MergeChecks, err = r.windowReadinessChecks(ctx, repo.windowRepo, cost, merge.Checks, merge.OID, rules.required)
		if err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not read the readiness merge checks", err, "github_readiness_merge_checks")
		}
	}
	return out
}

// windowReadinessRunAppReads bounds the REST reads of a check run's App that one pass of the
// readiness reader makes in one repository (resolveReadinessRunApps), as windowHeadReads bounds its
// head reads.
const windowReadinessRunAppReads = 20

// windowReadinessRunAppRetry is how long the readiness reader waits before it asks GitHub again
// for the App of a run whose lookup failed. Until then the run keeps its App unread with that
// failure, and the lookups of the pass go to other runs, so runs whose lookups keep failing do not
// take the bound of every pass from the runs behind them.
const windowReadinessRunAppRetry = 30 * time.Minute

// windowRunAppKey names a check run of a repository whose App the readiness reader asked for.
type windowRunAppKey struct {
	repo string
	run  uint64
}

// windowRunAppMiss is a lookup of a run's App that failed: when, and its error.
type windowRunAppMiss struct {
	at  time.Time
	err error
}

// takeRunAppRead is whether the pass may ask GitHub for the App of one more run of repo, and counts
// that read: at most windowReadinessRunAppReads in each repository.
func (c *windowPassCost) takeRunAppRead(repo string) bool {
	if c.readinessRunAppReads[repo] >= windowReadinessRunAppReads {
		return false
	}
	if c.readinessRunAppReads == nil {
		c.readinessRunAppReads = map[string]int{}
	}
	c.readinessRunAppReads[repo]++
	return true
}

// runAppMiss answers the failed lookup of run's App in repo that is younger than
// windowReadinessRunAppRetry, where there is one.
func (r *WindowReconcile) runAppMiss(repo string, run uint64) (windowRunAppMiss, bool) {
	r.runAppMu.Lock()
	defer r.runAppMu.Unlock()
	miss, found := r.runAppMisses[windowRunAppKey{repo, run}]
	return miss, found && r.clock.Now().Sub(miss.at) < windowReadinessRunAppRetry
}

// noteRunAppLookup remembers a failed lookup of run's App in repo (err), or forgets the run's
// earlier failure where the lookup succeeded. It forgets each failure older than
// windowReadinessRunAppRetry, so the record holds only the failures that still count.
func (r *WindowReconcile) noteRunAppLookup(repo string, run uint64, err error) {
	r.runAppMu.Lock()
	defer r.runAppMu.Unlock()
	key := windowRunAppKey{repo, run}
	if err == nil {
		delete(r.runAppMisses, key)
		return
	}
	now := r.clock.Now()
	maps.DeleteFunc(r.runAppMisses, func(_ windowRunAppKey, miss windowRunAppMiss) bool {
		return now.Sub(miss.at) >= windowReadinessRunAppRetry
	})
	if r.runAppMisses == nil {
		r.runAppMisses = map[windowRunAppKey]windowRunAppMiss{}
	}
	r.runAppMisses[key] = windowRunAppMiss{at: now, err: err}
}

// resolveReadinessRunApps asks GitHub for the App of each required run of o's head that the
// window's checks hold with no App and the rollup does not show, at most
// windowReadinessRunAppReads in one pass over repo (cost), and records each App it learns
// (recordWindowRunApps). It does not ask again for a run whose lookup failed less than
// windowReadinessRunAppRetry ago. It answers how many of those runs keep their App unread, how
// many of them it did not ask for because the pass met its bound, how many because their lookup
// failed that recently, and every error that kept one unread.
func (r *WindowReconcile) resolveReadinessRunApps(ctx context.Context, repo windowRepo, number int, o *mergewindow.GitHubReadiness,
	cost *windowPassCost) (unread, skipped, waiting int, err error) {
	if len(o.Rules.Required) == 0 {
		return 0, 0, 0, nil // no stored run can be a required check without an App
	}
	var settlement []byte
	err = r.pool.QueryRow(ctx, `select settlement from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, o.Head).Scan(&settlement)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, err
	}
	var held windowSettlement
	if err := json.Unmarshal(settlement, &held); err != nil {
		return 0, 0, 0, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo.full, number, o.Head, err)
	}
	var named []cistore.CheckRunRef
	var errs []error
	for _, run := range held.evidence() {
		if run.AppID != 0 || !slices.Contains(o.Rules.Required, run.Name) || slices.ContainsFunc(o.HeadChecks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return g.Name == run.Name && uint64(g.Run) == run.ID
		}) {
			continue
		}
		if miss, missed := r.runAppMiss(repo.full, run.ID); missed {
			unread, waiting = unread+1, waiting+1
			errs = append(errs, miss.err)
			continue
		}
		if !cost.takeRunAppRead(repo.full) {
			unread, skipped = unread+1, skipped+1
			continue
		}
		app, asked, err := r.checkRunApp(ctx, repo, run)
		if asked && ctx.Err() == nil {
			r.noteRunAppLookup(repo.full, run.ID, err)
		}
		if err != nil {
			unread++
			errs = append(errs, err)
			continue
		}
		run.AppID = app
		named = append(named, run)
	}
	if len(named) != 0 {
		if err := recordWindowRunApps(ctx, r.pool, repo.full, number, o.Head, named); err != nil {
			unread += len(named)
			errs = append(errs, err)
		}
	}
	return unread, skipped, waiting, errors.Join(errs...)
}

// checkRunApp reads the App of run from GitHub. asked is whether GitHub answered about the run
// itself, so that a failure is the run's and not one of the repository's token.
func (r *WindowReconcile) checkRunApp(ctx context.Context, repo windowRepo, run cistore.CheckRunRef) (app uint64, asked bool, err error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return 0, false, fmt.Errorf("read the App of check run %d: %w", run.ID, err)
	}
	answer, err := r.github.CheckRun(ctx, token, repo.owner, repo.name, int64(run.ID))
	if err != nil {
		return 0, true, fmt.Errorf("read the App of check run %d: %w", run.ID, err)
	}
	if answer.Name != run.Name || answer.AppID <= 0 {
		return 0, true, fmt.Errorf("GitHub answered check run %d as %q of App %d, want %q of a named App", run.ID, answer.Name, answer.AppID, run.Name)
	}
	return uint64(answer.AppID), true, nil
}

func (p windowGitHubPull) readinessPullIDs() (int64, int64) {
	repositoryID, repoErr := p.Repository.DatabaseID.Int64()
	pullID, pullErr := p.PullDatabaseID.Int64()
	if repoErr != nil || pullErr != nil || repositoryID <= 0 || pullID <= 0 {
		return 0, 0
	}
	return repositoryID, pullID
}

// windowCheckRecords holds the window's two stored records of one head's checks, each as its
// table holds it: the legacy settlement (pull_request_window_checks) and the event view
// (pull_request_event_window_checks). A nil field holds no record of that kind. viewCurrent is
// whether the event view is current (ci_window_evidence_current), as the window's snapshot needs
// before it reads checks from the view.
type windowCheckRecords struct {
	settlement, view []byte
	viewCurrent      bool
}

// readinessChecksNotBehind is whether checks, the GitHub head checks of a readiness observation
// under rules, show each required run that records, the window's stored checks of that head, hold,
// or a newer one, and each required status that records hold, or a newer one. A status of the same
// time in another state makes checks behind only where its record decides that second (see read).
// A required run of an App the rules pin to another App, and a status of a context the rules pin
// to an App, count for nothing.
func readinessChecksNotBehind(checks *mergewindow.GitHubReadinessChecks, rules *mergewindow.GitHubReadinessRules, records windowCheckRecords) bool {
	if checks == nil || rules == nil {
		return true
	}
	runs, statuses, err := records.read()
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
	for _, s := range statuses {
		if !slices.Contains(rules.Required, s.context) || len(rules.Checks.CheckApps[s.context]) > 0 {
			continue
		}
		if s.at.IsZero() && !s.decides {
			continue
		}
		if !slices.ContainsFunc(checks.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			if g.Name != s.context || g.Run != 0 {
				return false
			}
			if s.at.IsZero() {
				return strings.EqualFold(g.State, s.state)
			}
			return g.At.After(s.at) || g.At.Equal(s.at) && (strings.EqualFold(g.State, s.state) || !s.newestOfItsSecond(statuses))
		}) {
			return false
		}
	}
	return true
}

// windowRecordStatus is a commit status that a stored record of a head's checks holds: GitHub's id
// of it (zero where the record keeps none), its context, its state, the time GitHub created it
// (zero where the record holds none), whether its record decides a status of that second where
// the ids cannot (see windowCheckRecords.read), and whether its id is only a floor of GitHub's.
// The event store gives a status that a repair read without an id the id of the status it held
// before (cievents' incomingStatus.onto), so an id of the event view can be lower than GitHub's.
type windowRecordStatus struct {
	id             uint64
	context, state string
	at             time.Time
	decides, floor bool
}

// newestOfItsSecond is whether s counts among statuses, the statuses of both records, as the
// newest status of its context and second. GitHub orders such statuses by id. Where each of them
// keeps an id, a status whose id is only a floor of GitHub's counts, since no id can show it
// older, and another counts unless one of them has a higher id. Where one of them has no id, only
// a status of the record that decides the second counts.
func (s windowRecordStatus) newestOfItsSecond(statuses []windowRecordStatus) bool {
	ofItsSecond := func(other windowRecordStatus) bool { return other.context == s.context && other.at.Equal(s.at) }
	if slices.ContainsFunc(statuses, func(other windowRecordStatus) bool { return ofItsSecond(other) && (other.id == 0 || s.id == 0) }) {
		return s.decides
	}
	return s.floor || !slices.ContainsFunc(statuses, func(other windowRecordStatus) bool { return ofItsSecond(other) && other.id > s.id })
}

// read answers the runs and the statuses of both records. Each record keeps the time GitHub
// created a status, so a status newer than the one a read of GitHub shows counts in either record:
// a later read shows it or a newer one. Statuses of one second are ordered by GitHub's id where both
// records keep it (newestOfItsSecond): a status of the legacy record counts unless a status of that
// second has a higher id, and a status of the event view counts, as its id can be lower than
// GitHub's. Where an id is missing (a record written before the records kept it), a status of the
// same second counts only in the record that decides it: the event view where records hold a
// current one (the readiness check reads the view only while Dispatch's CI lane serves), else the
// legacy record. The legacy record can keep an older state of the same second, and a view that is
// not current can miss a status, as the window's snapshot, which then reads no checks from it,
// knows.
func (records windowCheckRecords) read() ([]cistore.CheckRunRef, []windowRecordStatus, error) {
	var runs []cistore.CheckRunRef
	var statuses []windowRecordStatus
	viewDecides := len(records.view) != 0 && records.viewCurrent
	if len(records.settlement) != 0 {
		var held windowSettlement
		if err := json.Unmarshal(records.settlement, &held); err != nil {
			return nil, nil, err
		}
		runs = held.evidence()
		for _, status := range held.Statuses {
			at, _ := time.Parse(time.RFC3339, status.CreatedAt)
			id, _ := strconv.ParseUint(status.ID, 10, 64)
			statuses = append(statuses, windowRecordStatus{id: id, context: status.Context, state: status.State, at: at, decides: !viewDecides})
		}
	}
	if len(records.view) != 0 {
		var held cievents.WindowChecks
		if err := json.Unmarshal(records.view, &held); err != nil {
			return nil, nil, err
		}
		for _, run := range held.AppRuns {
			ref := cistore.CheckRunRef{Name: run.Name, ID: uint64(run.ID), AppID: uint64(run.AppID)}
			if run.Status == string(cievidence.RunCompleted) {
				ref.Conclusion = run.Conclusion
			}
			runs = append(runs, ref)
		}
		for _, status := range held.Statuses {
			statuses = append(statuses, windowRecordStatus{id: uint64(max(status.ID, 0)), context: status.Context, state: status.State, at: status.CreatedAt,
				decides: viewDecides, floor: true})
		}
	}
	return runs, statuses, nil
}
