package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errReadinessIncomplete = errors.New("readiness sweep incomplete")

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessSweepInterval = 5 * time.Minute
	windowReadinessSweepTimeout  = 6*time.Minute + 30*time.Second
	windowReadinessSweepShare    = 18 * time.Second
	windowReadinessEventShare    = 6 * time.Second
	windowReadinessCheckBatch    = 20
)

const windowReadinessIdentity = `number state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision stack{number baseRefName}`

const windowReadinessSubjectSelection = windowReadinessIdentity +
	` baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}`

const windowReadinessReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login ... on Node{id}} commit{oid}}`

func (r *WindowReconcile) runGitHubReadinessSweep(ctx context.Context, leases duty.Leases, first time.Time) {
	duty.RunWoken(ctx, duty.WokenLoop{Clock: r.clock, MinGap: windowReadinessSweepInterval,
		Pass: func(ctx context.Context) time.Time {
			if now := r.clock.Now(); now.Before(first) {
				return first
			}
			next := r.clock.Now().Add(windowReadinessSweepInterval)
			duty.Exclusive(ctx, r.logger, leases, windowReadinessSweepLease, r.clock.Now(), windowReadinessSweepInterval, func(ctx context.Context) {
				if err := r.sweepGitHubReadiness(ctx); err != nil && ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window readiness sweep", "error", err)
				}
			})
			return next
		},
	})
}

func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
		start := r.clock.Now()
		readCtx := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
		readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(readCtx, full), windowReadinessSweepTimeout)
		err = r.sweepGitHubReadinessRepository(readCtx, repo, &cost)
		cancel()
		r.logger.Info("dispatch: merge window readiness census", "repo", full, "complete", err == nil,
			"subjects", cost.readinessSubjects, "candidates", cost.readinessCandidates, "rules_reads", cost.readinessRuleReads,
			"github_time", cost.github+cost.readinessRuleTime, "wall", r.clock.Now().Sub(start), "error", err)
		r.logUnread(&cost)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
		}
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) sweepGitHubReadinessRepository(ctx context.Context, repo windowRepo, cost *windowPassCost) error {
	queue, err := r.readQueueForCoverage(ctx, repo, cost)
	if err != nil {
		return err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return err
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_readiness_check_runs
		where repo = $1 and recorded_at < clock_timestamp() - $2::interval`, repo.full, windowGapKeep); err != nil {
		return err
	}
	scope := windowReadinessRepo{windowRepo: repo, trunk: queue.branch}
	candidates := make([]int, 0, windowReadinessCheckBatch)
	listed := make(map[int]windowReadinessCensusHead, windowReadinessCheckBatch)
	uncovered := map[int]error{}
	readBatch := func(numbers []int, expected map[int]windowReadinessCensusHead) error {
		missing, err := r.readReadinessBatch(ctx, scope, numbers, expected, cost)
		maps.Copy(uncovered, missing)
		return err
	}
	census, err := r.readReadinessCensus(ctx, repo, cost, windowReadinessSubjectSelection, func(pulls []windowGitHubPull, started time.Time) error {
		observations := make([]windowReadinessSubject, 0, len(pulls))
		for _, p := range pulls {
			cost.readinessSubjects++
			if scope.candidate(p) {
				cost.readinessCandidates++
				candidates = append(candidates, p.Number)
				listed[p.Number] = windowReadinessCensusHead{head: p.Head, baseRef: p.BaseRef}
				if len(candidates) == cap(candidates) {
					if err := readBatch(candidates, listed); err != nil {
						return err
					}
					candidates = candidates[:0]
					clear(listed)
				}
				continue
			}
			observations = append(observations, windowReadinessSubject{pull: p, started: started})
		}
		missing, err := r.storeReadinessSubjects(ctx, scope, observations, cost)
		maps.Copy(uncovered, missing)
		return err
	})
	if err != nil {
		return err
	}
	if len(candidates) != 0 {
		if err := readBatch(candidates, listed); err != nil {
			return err
		}
		candidates = candidates[:0]
	}
	if census.multiplePages {
		const identity = `number state headRefOid baseRefName baseRef{target{oid}}`
		confirmed, err := r.readReadinessCensus(ctx, repo, cost, identity, func(pulls []windowGitHubPull, _ time.Time) error {
			for _, p := range pulls {
				head := readinessCensusHead(p)
				if head.head == "" || head.baseRef == "" || head.base == "" {
					return fmt.Errorf("the readiness census did not answer the head and base of #%d", p.Number)
				}
				if !census.heads[p.Number].sameHeadAndBaseRef(head) || uncovered[p.Number] != nil {
					candidates = append(candidates, p.Number)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if confirmed.countChanged {
			return fmt.Errorf("%w: open pull request membership changed during confirmation", errReadinessIncomplete)
		}
		for _, number := range slices.Sorted(maps.Keys(uncovered)) {
			if _, listed := confirmed.heads[number]; !listed {
				candidates = append(candidates, number)
			}
		}
		for i := 0; i < len(candidates); i += windowReadinessCheckBatch {
			batch := candidates[i:min(i+windowReadinessCheckBatch, len(candidates))]
			for _, number := range batch {
				delete(uncovered, number)
			}
			if err := readBatch(batch, confirmed.heads); err != nil {
				return err
			}
		}
	}
	if err := readinessCoverageError(uncovered); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `update merge_window_repositories set github_readiness_complete_at = $2
		where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)`,
		repo.full, queue.started)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: no repository row accepted the completion clock", errReadinessIncomplete)
	}
	return err
}

type windowReadinessCensus struct {
	heads                       map[int]windowReadinessCensusHead
	multiplePages, countChanged bool
}

type windowReadinessCensusHead struct {
	head, baseRef, base string
}

func (h windowReadinessCensusHead) sameHeadAndBaseRef(other windowReadinessCensusHead) bool {
	return h.head == other.head && h.baseRef == other.baseRef
}

func (h windowReadinessCensusHead) matches(p windowGitHubPull) bool {
	observed := readinessCensusHead(p)
	return p.State == "OPEN" && h.sameHeadAndBaseRef(observed) && (h.base == "" || h.base == observed.base)
}

func readinessCensusHead(p windowGitHubPull) windowReadinessCensusHead {
	h := windowReadinessCensusHead{head: p.Head, baseRef: p.BaseRef}
	if p.ReadinessBase != nil {
		h.base = p.ReadinessBase.Target.OID
	}
	return h
}

func (r *WindowReconcile) readReadinessCensus(ctx context.Context, repo windowRepo, cost *windowPassCost, selection string,
	visit func([]windowGitHubPull, time.Time) error) (windowReadinessCensus, error) {
	query := `query($owner:String!,$name:String!,$cursor:String){
		repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){
		totalCount pageInfo{hasNextPage endCursor} nodes{` + selection + `}}}rateLimit{cost}}`
	out := windowReadinessCensus{heads: map[int]windowReadinessCensusHead{}}
	cursors := map[string]bool{}
	var cursor *string
	population := -1
	for {
		var data struct {
			Repository *struct {
				Name  string `json:"nameWithOwner"`
				Pulls *struct {
					Total *int `json:"totalCount"`
					Page  *struct {
						Next   *bool  `json:"hasNextPage"`
						Cursor string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []windowGitHubPull `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, query, map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return windowReadinessCensus{}, err
		}
		if data.Repository == nil || !strings.EqualFold(data.Repository.Name, repo.gitHubName()) {
			return windowReadinessCensus{}, errors.New("the readiness census did not answer its repository")
		}
		pulls := data.Repository.Pulls
		if pulls == nil || pulls.Page == nil || pulls.Page.Next == nil || pulls.Total == nil || *pulls.Total < 0 ||
			pulls.Nodes == nil || len(pulls.Nodes) > 100 || *pulls.Page.Next && len(pulls.Nodes) == 0 {
			return windowReadinessCensus{}, errors.New("the readiness census did not answer a complete page")
		}
		if population >= 0 && population != *pulls.Total {
			out.countChanged = true
		}
		population = *pulls.Total
		for _, p := range pulls.Nodes {
			_, repeated := out.heads[p.Number]
			if p.Number <= 0 || p.State != "OPEN" || repeated {
				return windowReadinessCensus{}, fmt.Errorf("readiness census: invalid or repeated pull request #%d", p.Number)
			}
			out.heads[p.Number] = readinessCensusHead(p)
		}
		if err := visit(pulls.Nodes, started); err != nil {
			return windowReadinessCensus{}, err
		}
		if !*pulls.Page.Next {
			if !out.countChanged && len(out.heads) != population {
				return windowReadinessCensus{}, fmt.Errorf("readiness census: saw %d of %d open pull requests", len(out.heads), population)
			}
			return out, nil
		}
		next := pulls.Page.Cursor
		if next == "" || cursors[next] {
			return windowReadinessCensus{}, errors.New("a readiness census page cursor did not advance")
		}
		cursors[next] = true
		cursor = &next
		out.multiplePages = true
	}
}

type windowReadinessRepo struct {
	windowRepo
	trunk string
}

func windowReadinessRulesRef(p windowGitHubPull) string {
	if p.StackUnread {
		return ""
	}
	if p.Stack != nil {
		return p.Stack.BaseRef
	}
	return p.BaseRef
}

func (repo windowReadinessRepo) candidate(p windowGitHubPull) bool {
	review := windowReviewDecision(p.ReviewDecision)
	return p.State == "OPEN" && !p.Draft && p.Mergeable != "CONFLICTING" &&
		(review == "APPROVED" || review == "NONE") && repo.trunk != "" && windowReadinessRulesRef(p) == repo.trunk
}

type windowReadinessSubject struct {
	pull    windowGitHubPull
	started time.Time
}

func readinessCoverageError(uncovered map[int]error) error {
	if len(uncovered) == 0 {
		return nil
	}
	first := slices.Min(slices.Collect(maps.Keys(uncovered)))
	return fmt.Errorf("%w: %v", errReadinessIncomplete, uncovered[first])
}

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (map[int]error, error) {
	reviewFences, err := r.readinessReviewFences(ctx, repo.full, cost)
	if err != nil {
		return nil, err
	}
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, number := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		selection := windowReadinessIdentity + windowReadinessSelection
		if len(reviewFences[number].requests) != 0 {
			selection += ` latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReadinessReviewNodes + `}`
		}
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection)
		vars["n"+strconv.Itoa(i)] = number
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo.windowRepo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return nil, err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return nil, errors.New("the readiness batch did not answer its repository")
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing := map[int]error{}
	for i, number := range numbers {
		p := data.Repository.Pulls["p"+strconv.Itoa(i)]
		if p == nil || p.Number != number || p.Refused != "" {
			missing[number] = fmt.Errorf("the batch did not answer #%d", number)
			continue
		}
		if head, ok := expected[number]; ok && !head.matches(*p) {
			missing[number] = fmt.Errorf("the batch did not answer the listed head and base of #%d", number)
			continue
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	maps.Copy(missing, uncovered)
	return missing, err
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowReadinessRepo, subjects []windowReadinessSubject, cost *windowPassCost) (map[int]error, error) {
	if len(subjects) == 0 {
		return nil, nil
	}
	reviewFences, err := r.readinessReviewFences(ctx, repo.full, cost)
	if err != nil {
		return nil, err
	}
	incomplete := map[int]error{}
	for _, subject := range subjects {
		p := subject.pull
		var observation *mergewindow.GitHubReadiness
		var verified map[windowReadinessReviewProof]bool
		if p.State == "OPEN" {
			observation = r.githubReadiness(ctx, repo, p, subject.started, cost)
			if observation != nil && (observation.Review == "APPROVED" || observation.Review == "NONE") {
				_ = r.finishWindowReviews(ctx, repo.windowRepo, &p, p.Head, cost)
				if !p.ReviewsUnread {
					verified = r.readVerifiedReadinessReviews(ctx, repo.windowRepo, p, observation.Review, reviewFences[p.Number].reviewsToVerify(p), cost)
				}
			}
		}
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation, verified)
		if err != nil {
			return nil, err
		}
		if !covered {
			if observation == nil {
				incomplete[p.Number] = fmt.Errorf("#%d has no observation for its head and target base", p.Number)
			} else if p.ReviewsUnread {
				incomplete[p.Number] = fmt.Errorf("#%d: %s", p.Number, p.Causes[mergewindow.UnreadReviews])
			} else {
				incomplete[p.Number] = fmt.Errorf("evidence of #%d (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
					p.Number, observation.Review, observation.Conflict, observation.Rules != nil, observation.HeadChecks != nil, observation.MergeChecks != nil)
			}
		}
	}
	return incomplete, nil
}

func (repo windowReadinessRepo) covered(p windowGitHubPull, o *mergewindow.GitHubReadiness) bool {
	if p.State != "OPEN" {
		return p.State == "CLOSED" || p.State == "MERGED"
	}
	switch p.Mergeable {
	case "MERGEABLE", "CONFLICTING", "UNKNOWN":
	default:
		return false
	}
	if o == nil || o.Review == "" {
		return false
	}
	if p.Draft || o.Review == "CHANGES_REQUESTED" || o.Review == "REVIEW_REQUIRED" || o.Conflict == "CONFLICTING" {
		return true
	}
	ref := windowReadinessRulesRef(p)
	if ref != "" && repo.trunk != "" && ref != repo.trunk {
		return true
	}
	return o.Rules != nil && o.HeadChecks != nil && (o.MergeabilityPending || o.Conflict == "MERGEABLE" && o.MergeChecks != nil)
}

func (r *WindowReconcile) storeReadinessSubject(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time,
	o *mergewindow.GitHubReadiness, verified map[windowReadinessReviewProof]bool) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockReadinessPolicyShared(ctx, tx, repo.full); err != nil {
		return false, err
	}
	recent, err := recentReadinessChecks(ctx, tx, repo.full, o)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)
		on conflict do nothing`, repo.full, p.Number, p.Head); err != nil {
		return false, err
	}
	var held *mergewindow.GitHubReadiness
	var fence *windowReadinessFence
	var invalidated *time.Time
	var settlement []byte
	var checkVersion *int64
	var policyAt *time.Time
	observed := ""
	if o != nil {
		observed = o.Head
	}
	if err := tx.QueryRow(ctx, `
		select f.github_readiness, f.github_readiness_fence, f.github_readiness_invalidated_at, c.settlement, c.version,
			(select max(x.recorded_at) from merge_window_readiness_policy_fences x where x.repo = f.repo)
		from pull_request_window_facts f left join pull_request_window_checks c
			on c.repo = f.repo and c.number = f.number and c.head_sha = $3 and not c.unread
		where f.repo = $1 and f.number = $2 for update of f`,
		repo.full, p.Number, observed).Scan(&held, &fence, &invalidated, &settlement, &checkVersion, &policyAt); err != nil {
		return false, err
	}
	if (invalidated != nil && !started.After(*invalidated)) || (policyAt != nil && !started.After(*policyAt)) {
		return true, tx.Commit(ctx)
	}
	newerHeld := held != nil && held.ReadAt.After(started)
	if newerHeld {
		if o == nil || held.Head != o.Head || held.BaseRef != o.BaseRef || held.Base != o.Base {
			return false, tx.Commit(ctx)
		}
		o = held
	}
	checkHead := ""
	if o != nil && o.HeadChecks != nil {
		checkHead = o.Head
	}
	if o != nil {
		if policyAt != nil && o.Rules != nil && !o.Rules.PolicyAt.Equal(*policyAt) {
			o.Rules, o.HeadChecks, o.MergeChecks = nil, nil, nil
		}
		if fence == nil && len(recent) > 0 {
			fence = &windowReadinessFence{Head: o.Head}
		}
		if fence != nil {
			if !newerHeld {
				fence.apply(o, p, verified)
			}
			fence.applyChecks(o, recent)
		}
		if !readinessChecksNotBehind(o.HeadChecks, o.Rules, settlement) {
			o.HeadChecks = nil
		}
	}
	covered := repo.covered(p, o)
	if fence != nil {
		fence.Retry = !covered && (invalidated != nil || o != nil && o.Rules != nil && len(fence.Statuses) > 0)
	}
	var checksUnchanged bool
	err = tx.QueryRow(ctx, `
		with checks as materialized (
			select $3 = '' or $4::bigint is not distinct from (
				select version from pull_request_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and not unread) as unchanged
		), written as (
			update pull_request_window_facts f set github_readiness = $5, github_readiness_fence = $6
			from checks where f.repo = $1 and f.number = $2 and checks.unchanged
				and (f.github_readiness is distinct from $5 or f.github_readiness_fence is distinct from $6)
		)
		select unchanged from checks`, repo.full, p.Number, checkHead, checkVersion, o, fence).Scan(&checksUnchanged)
	if err != nil {
		return false, err
	}
	if !checksUnchanged {
		return false, tx.Commit(ctx)
	}
	return covered, tx.Commit(ctx)
}
