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

const windowReadinessIdentity = `number fullDatabaseId repository{fullDatabaseId} state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

const windowReadinessNamed = `named as (
		with issue as materialized (
			select distinct s.issue_key as key from workflow_task_slots s join issues i on i.key = s.issue_key where i.closed_at is null
		), pull as materialized (
			select b.repo, b.number from workflow_task_pull_requests b join issue on issue.key = b.issue_key
			union
			select lower(l.placement->>'repository'), (l.placement->>'pull_request')::integer
			from workflow_run_launches l join issue on issue.key = l.issue_key
			where (l.placement->>'pull_request')::integer > 0
			union
			select lower(p.result_pull_request->>'repository'), (p.result_pull_request->>'number')::integer
			from workflow_run_reports p join issue on issue.key = p.issue_key
			where p.result_pull_request is not null and p.state <> 'returned'
		), subject as (
			select number from pull where repo = $1
			union
			select h.number from pull
			join pull_request_heads o on lower(o.repo) = pull.repo and o.number = pull.number
			join pull_request_heads h on h.number = o.number and lower(h.repo) = $1
				and h.pull_repository_id = o.pull_repository_id and h.pull_request_id = o.pull_request_id
			where pull.repo <> $1 and o.pull_repository_id > 0 and o.pull_request_id > 0
		)
		select h.number, h.head_sha, h.base_ref, coalesce(h.pull_repository_id, 0) as repository_id, coalesce(h.pull_request_id, 0) as pull_id
		from subject cross join lateral (
			select * from pull_request_heads where lower(repo) = $1 and number = subject.number
			order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
		) h
		where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
			and exists (select from workflow_task_readiness_repositories watched where watched.repo = $1)
	)`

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
		r.logger.Info("dispatch: merge window readiness sweep", "repo", full, "complete", err == nil,
			"subjects", cost.readinessSubjects, "rules_reads", cost.readinessRuleReads,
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
	if _, err := r.pool.Exec(ctx, `with `+windowReadinessNamed+`, landing as (`+windowReadinessLandingMembers+`)
		update pull_request_window_facts f set github_readiness = null, readiness_retries = 0, readiness_retry_at = null
		where f.repo = $1 and f.github_readiness is not null
			and not exists (select from named where named.number = f.number)
			and not exists (select from landing where landing.number = f.number)
			and exists (select from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	scope, err := r.readinessRepo(ctx, repo, queue.branch)
	if err != nil {
		return err
	}
	cost.readinessSubjects = len(scope.numbers)
	uncovered := map[int]error{}
	for numbers := range slices.Chunk(scope.numbers, windowReadinessCheckBatch) {
		missing, err := r.readReadinessBatch(ctx, scope, numbers, cost)
		if err != nil {
			return err
		}
		maps.Copy(uncovered, missing)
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

type windowReadinessRepo struct {
	windowRepo
	trunk        string
	numbers      []int
	taskSubjects map[int]windowReadinessTaskSubject
}

type windowReadinessTaskSubject struct {
	head, base           string
	repositoryID, pullID int64
}

func (r *WindowReconcile) readinessRepo(ctx context.Context, repo windowRepo, trunk string) (windowReadinessRepo, error) {
	scope := windowReadinessRepo{windowRepo: repo, trunk: trunk, taskSubjects: map[int]windowReadinessTaskSubject{}}
	rows, err := r.pool.Query(ctx, `with `+windowReadinessNamed+`, landing as (`+windowReadinessLandingMembers+`)
		select number, coalesce(head_sha, ''), coalesce(base_ref, ''), coalesce(repository_id, 0), coalesce(pull_id, 0)
		from named full join (
			select l.number from landing l where exists (select from pull_request_heads h
				where lower(h.repo) = $1 and h.number = l.number and h.head_sha = l.head and h.state = 'open')
			group by l.number) member using (number)
		order by number`, repo.full)
	if err != nil {
		return scope, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var subject windowReadinessTaskSubject
		if err := rows.Scan(&number, &subject.head, &subject.base, &subject.repositoryID, &subject.pullID); err != nil {
			return scope, err
		}
		scope.numbers = append(scope.numbers, number)
		if subject.head != "" {
			scope.taskSubjects[number] = subject
		}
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
	task, ok := repo.taskSubjects[p.Number]
	return ok && task.head == p.Head && task.base == p.BaseRef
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

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int, cost *windowPassCost) (map[int]error, error) {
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
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	if err != nil {
		return nil, err
	}
	maps.Copy(missing, uncovered)
	return missing, r.recordReadinessWaits(ctx, repo.full, numbers, missing, started)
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
		if task, native := repo.taskSubjects[p.Number]; native && p.State != "OPEN" {
			repositoryID, pullID := p.readinessPullIDs()
			if p.State != "CLOSED" && p.State != "MERGED" ||
				repositoryID <= 0 || pullID <= 0 || repositoryID != task.repositoryID || pullID != task.pullID {
				incomplete[p.Number] = fmt.Errorf("#%d has no terminal answer for its native pull identity", p.Number)
				continue
			}
		}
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
	if task, native := repo.taskSubjects[p.Number]; native && (p.Mergeable == "CONFLICTING" || o.Conflict == "CONFLICTING") {
		repositoryID, pullID := p.readinessPullIDs()
		return p.Mergeable == "CONFLICTING" && o.Conflict == "CONFLICTING" &&
			o.Head == task.head && o.BaseRef == task.base && o.Base == p.ReadinessBaseOID &&
			repositoryID > 0 && pullID > 0 && repositoryID == task.repositoryID && pullID == task.pullID &&
			o.RepositoryID == repositoryID && o.PullID == pullID
	}
	if p.Draft || o.Review == "CHANGES_REQUESTED" || o.Review == "REVIEW_REQUIRED" || o.Conflict == "CONFLICTING" {
		return true
	}
	ref := windowReadinessRulesRef(p)
	if o.NonCandidate && ref != "" && repo.trunk != "" && ref != repo.trunk {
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
		_, native := repo.taskSubjects[p.Number]
		return !native || p.Mergeable != "CONFLICTING", tx.Commit(ctx)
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
