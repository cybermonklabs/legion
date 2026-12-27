package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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

const windowReadinessIdentity = `number state headRefOid baseRefName isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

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
	scope, err := r.readinessRepo(ctx, repo, queue.branch, nil)
	if err != nil {
		return err
	}
	var cursor *string
	seen := map[int]bool{}
	candidates := make([]int, 0, windowReadinessCheckBatch)
	population := -1
	var uncovered error
	account := func(err error) error {
		if errors.Is(err, errReadinessIncomplete) {
			uncovered = cmp.Or(uncovered, err)
			return nil
		}
		return err
	}
	for {
		var data struct {
			Repository *struct {
				Name  string `json:"nameWithOwner"`
				Pulls *struct {
					Total *int               `json:"totalCount"`
					Page  *windowPage        `json:"pageInfo"`
					Nodes []windowGitHubPull `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){
		  repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){
		  totalCount pageInfo{hasNextPage endCursor} nodes{`+windowReadinessSubjectSelection+`}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return err
		}
		if data.Repository == nil || !strings.EqualFold(data.Repository.Name, repo.gitHubName()) {
			return errors.New("the readiness census did not answer its repository")
		}
		page := data.Repository.Pulls
		if page == nil || page.Page == nil || page.Total == nil || page.Nodes == nil || *page.Total < 0 || (population >= 0 && population != *page.Total) {
			return errors.New("the readiness census did not answer a complete page of a stable population")
		}
		population = *page.Total
		observations := make([]windowReadinessSubject, 0, len(page.Nodes))
		for _, p := range page.Nodes {
			if p.Number <= 0 || p.State != "OPEN" || seen[p.Number] {
				return fmt.Errorf("readiness census: invalid or repeated pull request #%d", p.Number)
			}
			seen[p.Number] = true
			cost.readinessSubjects++
			if scope.candidate(p) {
				cost.readinessCandidates++
				candidates = append(candidates, p.Number)
				if len(candidates) == cap(candidates) {
					if err := account(r.readReadinessBatch(ctx, scope, candidates, cost)); err != nil {
						return err
					}
					candidates = candidates[:0]
				}
				continue
			}
			observations = append(observations, windowReadinessSubject{pull: p, started: started})
		}
		if err := account(r.storeReadinessSubjects(ctx, scope, observations, cost)); err != nil {
			return err
		}
		if !page.Page.HasNextPage {
			if len(seen) != population {
				return fmt.Errorf("readiness census: saw %d of %d open pull requests", len(seen), population)
			}
			break
		}
		if cursor, err = nextWindowCursor(cursor, *page.Page); err != nil {
			return err
		}
	}
	if len(candidates) != 0 {
		if err := account(r.readReadinessBatch(ctx, scope, candidates, cost)); err != nil {
			return err
		}
	}
	if uncovered != nil {
		return uncovered
	}
	tag, err := r.pool.Exec(ctx, `update merge_window_repositories set github_readiness_complete_at = $2
		where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)`,
		repo.full, queue.started)
	if err == nil && tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: no repository row accepted the completion clock", errReadinessIncomplete)
	}
	return err
}

type windowReadinessRepo struct {
	windowRepo
	trunk        string
	taskSubjects map[int]windowReadinessTaskSubject
}

type windowReadinessTaskSubject struct{ head, base string }

func (r *WindowReconcile) readinessRepo(ctx context.Context, repo windowRepo, trunk string, numbers []int) (windowReadinessRepo, error) {
	scope := windowReadinessRepo{windowRepo: repo, trunk: trunk}
	// Resolve the current head before checking the same task ownership as the readiness wake writer.
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha, h.base_ref
		from (
			select distinct on (number) number, head_sha, base_ref, state, issue_key, attribution_complete
			from pull_request_heads where lower(repo) = $1 and ($2::integer[] is null or number = any($2))
			order by number, event_at desc nulls last, checked_at desc nulls last, repo collate "C"
		) h
		join workflow_task_readiness_repositories watched on watched.repo = $1
		left join workflow_task_pull_requests b on b.repo = $1 and b.number = h.number
		join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
		where h.state = 'open' and h.head_sha <> '' and h.base_ref <> '' and i.closed_at is null
			and exists (select from workflow_task_slots s where s.issue_key = i.key)`, repo.full, numbers)
	if err != nil {
		return scope, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var subject windowReadinessTaskSubject
		if err := rows.Scan(&number, &subject.head, &subject.base); err != nil {
			return scope, err
		}
		if scope.taskSubjects == nil {
			scope.taskSubjects = make(map[int]windowReadinessTaskSubject)
		}
		scope.taskSubjects[number] = subject
	}
	return scope, rows.Err()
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
	review, ref := windowReviewDecision(p.ReviewDecision), windowReadinessRulesRef(p)
	if p.State != "OPEN" || p.Draft || p.Mergeable == "CONFLICTING" ||
		(review != "APPROVED" && review != "NONE") || ref == "" {
		return false
	}
	if ref == repo.trunk {
		return true
	}
	// Other policy refs need a full read only for an exact current native task pull.
	task, ok := repo.taskSubjects[p.Number]
	return ok && task.head == p.Head && task.base == p.BaseRef
}

type windowReadinessSubject struct {
	pull    windowGitHubPull
	started time.Time
}

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int, cost *windowPassCost) error {
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, number := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		selection := windowReadinessIdentity + windowReadinessSelection +
			` latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReadinessReviewNodes + `}`
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection)
		vars["n"+strconv.Itoa(i)] = number
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo.windowRepo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return errors.New("the readiness batch did not answer its repository")
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	var missing error
	for i, number := range numbers {
		p := data.Repository.Pulls["p"+strconv.Itoa(i)]
		if p == nil || p.Number != number || p.Refused != "" {
			if missing == nil {
				missing = fmt.Errorf("%w: the batch did not answer #%d", errReadinessIncomplete, number)
			}
			continue
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	if err := r.storeReadinessSubjects(ctx, repo, observations, cost); err != nil {
		return err
	}
	return missing
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowReadinessRepo, subjects []windowReadinessSubject, cost *windowPassCost) error {
	if len(subjects) == 0 {
		return nil
	}
	reviewFences, err := r.readinessReviewFences(ctx, repo.full, cost)
	if err != nil {
		return err
	}
	var incomplete error
	for _, subject := range subjects {
		p := subject.pull
		var observation *mergewindow.GitHubReadiness
		var verified map[windowReadinessReviewProof]bool
		if p.State == "OPEN" {
			observation = r.githubReadiness(ctx, repo, p, subject.started, cost)
			if observation != nil && (observation.Review == "APPROVED" || observation.Review == "NONE") {
				_ = r.finishWindowReviews(ctx, repo.windowRepo, &p, p.Head, cost)
				if !p.ReviewsUnread {
					observation.HeadApprovals, observation.AllApprovalsCurrent = currentHeadApprovals(p)
					verified = r.readVerifiedReadinessReviews(ctx, repo.windowRepo, p, observation.Review, reviewFences[p.Number].reviewsToVerify(p), cost)
				}
			}
		}
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation, verified)
		if err != nil {
			return err
		}
		if !covered && incomplete == nil {
			if observation == nil {
				incomplete = fmt.Errorf("%w: #%d has no observation for its head and target base", errReadinessIncomplete, p.Number)
			} else if p.ReviewsUnread {
				incomplete = fmt.Errorf("%w: #%d: %s", errReadinessIncomplete, p.Number, p.Causes[mergewindow.UnreadReviews])
			} else {
				incomplete = fmt.Errorf("%w: evidence of #%d (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
					errReadinessIncomplete, p.Number, observation.Review, observation.Conflict, observation.Rules != nil, observation.HeadChecks != nil, observation.MergeChecks != nil)
			}
		}
	}
	return incomplete
}

func currentHeadApprovals(p windowGitHubPull) (count int, allCurrent bool) {
	approvals := make(map[string]bool)
	allCurrent = true
	for _, review := range p.Reviews.Nodes {
		if review.State != "APPROVED" {
			continue
		}
		if !review.opinion() || review.Author.Login == "" || review.Commit.OID == "" {
			return 0, false
		}
		if review.Commit.OID != p.Head {
			allCurrent = false
			continue
		}
		approvals[strings.ToLower(review.Author.Login)] = true
	}
	return len(approvals), allCurrent && len(approvals) > 0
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
	return o.Rules != nil && o.HeadChecks != nil && (p.Mergeable != "MERGEABLE" || o.MergeChecks != nil)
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
	checkHead := ""
	if o != nil && o.HeadChecks != nil {
		checkHead = o.Head
	}
	if err := tx.QueryRow(ctx, `
		select f.github_readiness, f.github_readiness_fence, f.github_readiness_invalidated_at, c.settlement, c.version,
			(select max(x.recorded_at) from merge_window_readiness_policy_fences x where x.repo = f.repo)
		from pull_request_window_facts f left join pull_request_window_checks c
			on c.repo = f.repo and c.number = f.number and c.head_sha = $3 and not c.unread
		where f.repo = $1 and f.number = $2 for update of f`,
		repo.full, p.Number, checkHead).Scan(&held, &fence, &invalidated, &settlement, &checkVersion, &policyAt); err != nil {
		return false, err
	}
	if (invalidated != nil && !started.After(*invalidated)) || (policyAt != nil && !started.After(*policyAt)) {
		return true, tx.Commit(ctx)
	}
	if held != nil && held.Head != p.Head {
		var holdsCurrentHead bool
		if err := tx.QueryRow(ctx, `
			select coalesce((select head_sha = $3 from pull_request_heads
				where lower(repo) = $1 and number = $2
				order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1), false)`,
			repo.full, p.Number, held.Head).Scan(&holdsCurrentHead); err != nil {
			return false, err
		}
		if holdsCurrentHead {
			return false, tx.Commit(ctx)
		}
	}
	newerHeld := held != nil && held.ReadAt.After(started)
	if newerHeld {
		if o == nil || held.Head != o.Head || held.BaseRef != o.BaseRef || held.Base != o.Base {
			return false, tx.Commit(ctx)
		}
		o = held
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
		if !newerHeld && !readinessChecksNotBehind(o.HeadChecks, o.Rules, settlement) {
			o.HeadChecks = nil
		}
	}
	covered := repo.covered(p, o)
	if fence != nil {
		fence.Retry = !covered && (invalidated != nil || o != nil && o.Rules != nil && len(fence.Statuses) > 0)
	}
	if o != nil && o.BaseRef != "" && o.Base != "" {
		moved, err := recordWindowTaskBase(ctx, tx, repo.full, o.BaseRef, o.Base, o.ReadAt)
		if err != nil {
			return false, err
		}
		if moved {
			if err := oweWindowTaskReadiness(ctx, tx, repo.full, 0, o.BaseRef); err != nil {
				return false, err
			}
		}
	}
	var checksUnchanged bool
	checkedHead := checkHead
	if newerHeld {
		checkedHead = ""
	}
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
		select unchanged from checks`, repo.full, p.Number, checkedHead, checkVersion, o, fence).Scan(&checksUnchanged)
	if err != nil {
		return false, err
	}
	if !checksUnchanged {
		return false, tx.Commit(ctx)
	}
	return covered, tx.Commit(ctx)
}
