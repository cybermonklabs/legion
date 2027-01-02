package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var (
	errReadinessIncomplete = errors.New("readiness sweep incomplete")
	errReadinessNotRun     = errors.New("the readiness read did not run: its lease is held elsewhere or could not be taken")
)

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessSweepInterval = 5 * time.Minute
	windowReadinessSweepTimeout  = 6*time.Minute + 30*time.Second
	windowReadinessSweepPullTime = 500 * time.Millisecond
	windowReadinessSweepShare    = 18 * time.Second
	windowReadinessEventShare    = 6 * time.Second
	windowReadinessCheckBatch    = 20
	windowReadinessStartRetry    = time.Second
	windowReadinessStartRetryMax = 5 * time.Minute
	windowReadinessConfirmations = 3
	windowReadinessStampTimeout  = 30 * time.Second
	windowReadinessCountTimeout  = 10 * time.Second
)

const windowReadinessPullIDs = `fullDatabaseId repository{fullDatabaseId}`

const windowReadinessIdentity = `number ` + windowReadinessPullIDs + ` state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

const windowReadinessSubjectSelection = windowReadinessIdentity +
	` baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}`

const windowReadinessReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login ... on Node{id}} commit{oid}}`

func (r *WindowReconcile) readGitHubReadinessAtStart(ctx context.Context, leases duty.Leases) {
	backoff := duty.Backoff{First: windowReadinessStartRetry, Max: windowReadinessStartRetryMax}
	for {
		err := errReadinessNotRun
		duty.Exclusive(ctx, r.logger, leases, windowReadinessSweepLease, time.Time{}, 0, func(ctx context.Context) {
			err = r.sweepGitHubReadiness(ctx)
		})
		if err == nil || ctx.Err() != nil {
			return
		}
		if r.readinessCovered(ctx) {
			r.logger.Warn("dispatch: merge window readiness read at start; every repository holds coverage, so the sweep's schedule reads again", "error", err)
			return
		}
		wait := backoff.Next()
		if !errors.Is(err, errReadinessNotRun) {
			wait = min(wait, max(r.nextCompleteReadinessRead().Sub(r.clock.Now()), windowReadinessStartRetry))
		}
		r.logger.Warn("dispatch: merge window readiness read at start", "error", err, "retry_in", wait)
		if r.clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

func (r *WindowReconcile) readinessCovered(ctx context.Context) bool {
	count, cancel := r.clock.WithTimeout(ctx, windowReadinessCountTimeout)
	defer cancel()
	var covered bool
	err := r.pool.QueryRow(count, `select not exists (select from unnest($1::text[]) c(repo)
		left join merge_window_repositories w on w.repo = c.repo where w.github_readiness_complete_at is null)`, r.readiness).Scan(&covered)
	return err == nil && covered
}

func (r *WindowReconcile) runGitHubReadinessSweep(ctx context.Context, leases duty.Leases, first time.Time) {
	duty.RunWoken(ctx, duty.WokenLoop{Clock: r.clock,
		Pass: func(ctx context.Context) time.Time {
			now := r.clock.Now()
			if now.Before(first) {
				return first
			}
			if duty.Exclusive(ctx, r.logger, leases, windowReadinessSweepLease, now, windowReadinessSweepInterval, func(ctx context.Context) {
				if err := r.readGitHubReadinessRepositories(ctx, true); err != nil && ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window readiness sweep", "error", err)
				}
			}) {
				return r.nextReadinessRead()
			}
			return now.Truncate(windowReadinessSweepInterval).Add(windowReadinessSweepInterval)
		},
	})
}

func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	return r.readGitHubReadinessRepositories(ctx, false)
}

func (r *WindowReconcile) readGitHubReadinessRepositories(ctx context.Context, onDue bool) error {
	errs := make([]error, len(r.readiness))
	repeats, endRepeats := context.WithCancel(ctx)
	defer endRepeats()
	var firstReads atomic.Int64
	firstReads.Store(int64(len(r.readiness)))
	var repos sync.WaitGroup
	for i, full := range r.readiness {
		var due time.Time
		if onDue {
			due = r.readinessDue(full)
		}
		repos.Go(func() {
			read := r.awaitReadinessRead(ctx, due)
			if read {
				errs[i] = r.readGitHubReadinessRepository(ctx, full)
				r.setReadinessComplete(full, errs[i] == nil)
			}
			if firstReads.Add(-1) == 0 {
				endRepeats()
			}
			for read {
				next := r.readinessDue(full)
				if !r.awaitReadinessRead(repeats, next) {
					return
				}
				err := r.readGitHubReadinessRepository(repeats, full)
				if repeats.Err() != nil && err != nil {
					r.setReadinessDue(full, next)
					return
				}
				r.setReadinessComplete(full, err == nil)
				errs[i] = errors.Join(errs[i], err)
			}
		})
	}
	repos.Wait()
	return errors.Join(errs...)
}

func (r *WindowReconcile) awaitReadinessRead(ctx context.Context, due time.Time) bool {
	if ctx.Err() == nil && due.After(r.clock.Now()) {
		timer := r.clock.NewTimerAt(due)
		defer timer.Stop()
		select {
		case <-timer.C():
		case <-ctx.Done():
		}
	}
	return ctx.Err() == nil
}

func (r *WindowReconcile) readinessDue(full string) time.Time {
	r.readinessDueMu.Lock()
	defer r.readinessDueMu.Unlock()
	return r.readinessDueAt[full]
}

func (r *WindowReconcile) setReadinessDue(full string, due time.Time) {
	r.readinessDueMu.Lock()
	defer r.readinessDueMu.Unlock()
	if r.readinessDueAt == nil {
		r.readinessDueAt = map[string]time.Time{}
	}
	r.readinessDueAt[full] = due
}

func (r *WindowReconcile) setReadinessComplete(full string, complete bool) {
	r.readinessDueMu.Lock()
	defer r.readinessDueMu.Unlock()
	if r.readinessComplete == nil {
		r.readinessComplete = map[string]bool{}
	}
	r.readinessComplete[full] = complete
}

func (r *WindowReconcile) nextReadinessRead() time.Time {
	r.readinessDueMu.Lock()
	defer r.readinessDueMu.Unlock()
	next := r.clock.Now().Add(windowReadinessSweepInterval)
	for _, full := range r.readiness {
		if due, ok := r.readinessDueAt[full]; ok && due.Before(next) {
			next = due
		}
	}
	return next
}

func (r *WindowReconcile) nextCompleteReadinessRead() time.Time {
	r.readinessDueMu.Lock()
	defer r.readinessDueMu.Unlock()
	next := r.clock.Now().Add(windowReadinessSweepInterval)
	for _, full := range r.readiness {
		if due, ok := r.readinessDueAt[full]; ok && r.readinessComplete[full] && due.Before(next) {
			next = due
		}
	}
	return next
}

func (r *WindowReconcile) readGitHubReadinessRepository(ctx context.Context, full string) error {
	start := r.clock.Now()
	r.setReadinessDue(full, start.Add(windowReadinessSweepInterval))
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
	bound := r.readinessSweepTimeout(ctx, full)
	readCtx := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(readCtx, full), bound)
	err = errors.Join(r.readMergedReviewChecks(readCtx, repo, &cost), r.sweepGitHubReadinessRepository(readCtx, ctx, repo, &cost))
	cancel()
	r.logger.Info("dispatch: merge window readiness census", "repo", full, "complete", err == nil, "renewed", cost.readinessRenewed,
		"made_unread", cost.readinessInvalidated, "subjects", cost.readinessSubjects, "candidates", cost.readinessCandidates,
		"rules_reads", cost.readinessRuleReads, "github_time", cost.github+cost.readinessRuleTime, "wall", r.clock.Now().Sub(start),
		"bound", bound, "error", err)
	r.logUnread(&cost)
	if err != nil {
		return fmt.Errorf("%s: %w", full, err)
	}
	return nil
}

func (r *WindowReconcile) readinessSweepTimeout(ctx context.Context, repo string) time.Duration {
	count, cancel := r.clock.WithTimeout(ctx, windowReadinessCountTimeout)
	defer cancel()
	var open int64
	if err := r.pool.QueryRow(count, `select count(*) from pull_request_heads where lower(repo) = lower($1) and state = 'open'`,
		repo).Scan(&open); err != nil {
		r.logger.Warn("dispatch: merge window readiness read could not count its open pull requests and takes the fixed bound",
			"repo", repo, "error", err, "bound", windowReadinessSweepTimeout)
		return windowReadinessSweepTimeout
	}
	return windowReadinessSweepTimeout + time.Duration(open)*windowReadinessSweepPullTime
}

func (r *WindowReconcile) sweepGitHubReadinessRepository(ctx, sweep context.Context, repo windowRepo, cost *windowPassCost) error {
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
	scope.wakesRepair = true
	candidates := make([]int, 0, windowReadinessCheckBatch)
	listed := make(map[int]windowReadinessCensusHead, windowReadinessCheckBatch)
	uncovered := map[int]error{}
	readBatch := func(numbers []int, expected map[int]windowReadinessCensusHead) error {
		missing, err := r.readReadinessBatch(ctx, scope, numbers, expected, cost)
		maps.Copy(uncovered, missing)
		return err
	}
	census, err := r.readReadinessCensus(ctx, scope, cost, windowReadinessSubjectSelection, func(pulls []windowGitHubPull, started time.Time) error {
		observations := make([]windowReadinessSubject, 0, len(pulls))
		for _, p := range pulls {
			cost.readinessSubjects++
			if scope.candidate(p) || scope.readsReviewCheckPolicy(p) {
				cost.readinessCandidates++
				// The batch keeps the rules read before its facts (githubReadiness).
				r.readinessRules(ctx, scope, windowReadinessRulesRef(p), cost)
				candidates = append(candidates, p.Number)
				listed[p.Number] = scope.censusHead(p)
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
	}
	membershipConfirmed := true
	var again map[int]bool
	if census.multiplePages {
		membershipConfirmed, again, err = r.confirmReadinessMembership(ctx, scope, census, uncovered, readBatch, cost)
	}
	unheld := r.readUnheldReadinessSubjects(ctx, repo, again, cost)
	if ctx.Err() != nil {
		if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return errors.Join(err, unheld, ctx.Err())
		}
		err = fmt.Errorf("%w: the read ended at its bound after its full read: %w", errReadinessIncomplete, errors.Join(err, unheld, context.Cause(ctx)))
		unheld = nil
	}
	write, cancelWrite := r.clock.WithTimeout(context.WithoutCancel(ctx), windowReadinessStampTimeout)
	defer cancelWrite()
	stopWrite := context.AfterFunc(ctx, func() {
		if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			cancelWrite()
		}
	})
	defer stopWrite()
	endWrite := context.AfterFunc(sweep, cancelWrite)
	defer endWrite()
	var numbers []int
	if membershipConfirmed {
		numbers = append([]int{}, slices.Sorted(maps.Keys(uncovered))...)
	}
	stampErr := r.stampReadinessCoverage(write, repo, queue.started, numbers, cost)
	return errors.Join(err, readinessCoverageError(uncovered), unheld, stampErr)
}

func (r *WindowReconcile) stampReadinessCoverage(ctx context.Context, repo windowRepo, started time.Time, numbers []int, cost *windowPassCost) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var renewed bool
	var invalidated int
	if err := tx.QueryRow(ctx, `
		with covered as (
			update merge_window_repositories set github_readiness_complete_at = $2
			where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)
			returning repo
		), invalidated as (
			update pull_request_window_facts f
			set github_readiness = (f.github_readiness - 'mergeability_pending' - 'non_candidate')
					|| jsonb_build_object('review', '', 'conflict', 'UNKNOWN', 'head_checks', null, 'merge_checks', null),
				github_readiness_invalidated_at = clock_timestamp(),
				draft = null
			from covered
			where f.repo = covered.repo and f.github_readiness is not null
				and coalesce((f.github_readiness->>'read_at')::timestamptz < $2, true)
				and case when $3::int[] is null
					then exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')
					else f.number = any($3::int[]) end
			returning f.number
		)
		select exists (select from covered), (select count(*) from invalidated)`,
		repo.full, started, numbers).Scan(&renewed, &invalidated); err != nil {
		return err
	}
	if !renewed {
		return fmt.Errorf("%w: no repository row accepted the completion clock", errReadinessIncomplete)
	}
	if invalidated > 0 {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	cost.readinessRenewed, cost.readinessInvalidated = true, invalidated
	return nil
}

func (r *WindowReconcile) confirmReadinessMembership(ctx context.Context, scope windowReadinessRepo, census windowReadinessCensus,
	uncovered map[int]error, readBatch func([]int, map[int]windowReadinessCensusHead) error, cost *windowPassCost) (bool, map[int]bool, error) {
	identity := `number state headRefOid baseRefName`
	if len(scope.taskSubjects) != 0 {
		identity += " " + windowReadinessPullIDs
	}
	var confirmed windowReadinessCensus
	var failed []error
	listed := false
	again := map[int]bool{}
	for confirmation := 1; ; confirmation++ {
		next, err := r.readReadinessCensus(ctx, scope, cost, identity, func(pulls []windowGitHubPull, _ time.Time) error {
			for _, p := range pulls {
				head := scope.censusHead(p)
				if head.head == "" || head.baseRef == "" {
					return fmt.Errorf("the readiness census did not answer the head and target branch of #%d", p.Number)
				}
				if census.heads[p.Number] != head || uncovered[p.Number] != nil {
					again[p.Number] = true
				}
			}
			return nil
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("confirming read %d of %d: %w", confirmation, windowReadinessConfirmations, err))
		} else {
			confirmed, listed = next, true
		}
		if err == nil && !next.countChanged || ctx.Err() != nil || confirmation == windowReadinessConfirmations {
			break
		}
	}
	listErr := errors.Join(failed...)
	if !listed {
		return false, again, listErr
	}
	candidates := slices.Sorted(maps.Keys(again))
	if confirmed.countChanged {
		for number := range census.heads {
			if _, listed := confirmed.heads[number]; !listed && uncovered[number] == nil {
				uncovered[number] = fmt.Errorf("the open pull requests changed during each confirming read, and only the full read named #%d", number)
			}
		}
	}
	for _, number := range slices.Sorted(maps.Keys(uncovered)) {
		if _, listed := confirmed.heads[number]; !listed && !again[number] {
			candidates = append(candidates, number)
		}
	}
	for i := 0; i < len(candidates); i += windowReadinessCheckBatch {
		batch := candidates[i:min(i+windowReadinessCheckBatch, len(candidates))]
		for _, number := range batch {
			delete(uncovered, number)
		}
		if err := readBatch(batch, confirmed.heads); err != nil {
			return false, again, errors.Join(listErr, err)
		}
	}
	if confirmed.countChanged {
		listErr = errors.Join(listErr, fmt.Errorf("%w: open pull request membership changed during the last confirming read GitHub answered", errReadinessIncomplete))
	}
	return !confirmed.countChanged, again, listErr
}

func (r *WindowReconcile) readUnheldReadinessSubjects(ctx context.Context, repo windowRepo, again map[int]bool, cost *windowPassCost) error {
	if len(again) == 0 {
		return nil
	}
	rows, err := r.pool.Query(ctx, `select n from unnest($2::int[]) n
		where not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = n and h.state = 'open')
		order by n`, repo.full, slices.Collect(maps.Keys(again)))
	if err != nil {
		return err
	}
	unheld, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(unheld) == 0 {
		return err
	}
	return r.readDirectWithRepairs(ctx, repo, unheld, cost, nil)
}

type windowReadinessCensus struct {
	heads                       map[int]windowReadinessCensusHead
	multiplePages, countChanged bool
}

type windowReadinessCensusHead struct {
	head, baseRef        string
	repositoryID, pullID int64
}

func (repo windowReadinessRepo) censusHead(p windowGitHubPull) windowReadinessCensusHead {
	head := windowReadinessCensusHead{head: p.Head, baseRef: p.BaseRef}
	if _, native := repo.taskSubjects[p.Number]; native {
		head.repositoryID, head.pullID = p.readinessPullIDs()
	}
	return head
}

func (r *WindowReconcile) readReadinessCensus(ctx context.Context, repo windowReadinessRepo, cost *windowPassCost, selection string,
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
		started, err := r.query(ctx, repo.windowRepo, query, windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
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
			out.heads[p.Number] = repo.censusHead(p)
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
	trunk         string
	taskSubjects  map[int]windowReadinessTaskSubject
	mergedReviews map[int]*mergewindow.GitHubReadiness
	wakesRepair   bool
}

type windowReadinessTaskSubject struct {
	head, base           string
	repositoryID, pullID int64
}

func (r *WindowReconcile) readinessRepo(ctx context.Context, repo windowRepo, trunk string, numbers []int) (windowReadinessRepo, error) {
	scope := windowReadinessRepo{windowRepo: repo, trunk: trunk}
	// Resolve the current head before checking the same task ownership as the readiness wake writer.
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha, h.base_ref, coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0)
		from (
			select distinct on (number) number, head_sha, base_ref, state, issue_key, attribution_complete, pull_repository_id, pull_request_id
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
		if err := rows.Scan(&number, &subject.head, &subject.base, &subject.repositoryID, &subject.pullID); err != nil {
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

func (repo windowReadinessRepo) readsReviewCheckPolicy(p windowGitHubPull) bool {
	task, ok := repo.taskSubjects[p.Number]
	repositoryID, pullID := p.readinessPullIDs()
	return ok && p.State == "OPEN" && p.Mergeable != "CONFLICTING" &&
		windowReviewDecision(p.ReviewDecision) == "REVIEW_REQUIRED" && windowReadinessRulesRef(p) != "" &&
		task.head == p.Head && task.base == p.BaseRef &&
		repositoryID > 0 && pullID > 0 && task.repositoryID == repositoryID && task.pullID == pullID
}

type windowReadinessSubject struct {
	pull    windowGitHubPull
	started time.Time
}

type windowReadFailure struct{ error }

func (f windowReadFailure) Unwrap() error { return f.error }

func readinessCoverageError(uncovered map[int]error) error {
	if len(uncovered) == 0 {
		return nil
	}
	first := slices.Min(slices.Collect(maps.Keys(uncovered)))
	return fmt.Errorf("%w: %v", errReadinessIncomplete, uncovered[first])
}

// readReadinessBatch reads and stores the GitHub facts of numbers. The facts keep only rules read
// before their query (githubReadiness), so the caller reads the rules it knows the batch needs
// first (readinessRulesFirst). A candidate whose rules the pass has not read is read again, once
// its rules are read.
func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (map[int]error, error) {
	missing, late, err := r.readReadinessFacts(ctx, repo, numbers, expected, cost)
	if err != nil || len(late) == 0 {
		return missing, err
	}
	again, still, err := r.readReadinessFacts(ctx, repo, late, expected, cost)
	maps.Copy(missing, again)
	for _, n := range still {
		missing[n] = fmt.Errorf("the rules #%d's facts answer could not be read before them", n)
	}
	return missing, err
}

// readinessRulesFirst reads, before a batch of numbers whose pull requests are not known yet, the
// rules their facts most likely keep: the trunk's, and each task pull request's base's.
func (r *WindowReconcile) readinessRulesFirst(ctx context.Context, repo windowReadinessRepo, numbers []int, cost *windowPassCost) {
	if repo.trunk != "" {
		r.readinessRules(ctx, repo, repo.trunk, cost)
	}
	for _, n := range numbers {
		if task, ok := repo.taskSubjects[n]; ok && task.base != "" {
			r.readinessRules(ctx, repo, task.base, cost)
		}
	}
}

// readReadinessFacts reads the facts of numbers in one query and stores them. A candidate whose
// rules the pass has not read yet is left out (late): its rules are read now, after the query, so
// the caller reads its facts again.
func (r *WindowReconcile) readReadinessFacts(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (missing map[int]error, late []int, err error) {
	vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: numbers}
	var declared, fields strings.Builder
	for i := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		selection := windowReadinessIdentity + windowReadinessSelection +
			` latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReadinessReviewNodes + `}`
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection)
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo.windowRepo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return nil, nil, err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return nil, nil, errors.New("the readiness batch did not answer its repository")
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing = map[int]error{}
	var unanswered []int
	for i, number := range numbers {
		alias := "p" + strconv.Itoa(i)
		p := data.Repository.Pulls[alias]
		if p == nil || p.Number != number || p.Refused != "" {
			missing[number] = fmt.Errorf("the batch did not answer #%d", number)
			if failure := data.Repository.failures[alias]; failure != nil {
				cost.leftUnreadError(repo.full, number, "GitHub refused the read of the pull request", windowReadFailure{failure}, "github_readiness_pull")
			}
			unanswered = append(unanswered, number)
			continue
		}
		if failure := data.Repository.stackFailures[alias]; failure != nil {
			cost.leftUnreadError(repo.full, number, "GitHub refused the stack of the pull request", windowReadFailure{failure}, "github_readiness_stack")
		}
		if head, ok := expected[number]; ok && (p.State != "OPEN" || head != repo.censusHead(*p)) {
			missing[number] = fmt.Errorf("the batch did not answer the listed pull request, head and target branch of #%d", number)
			continue
		}
		if ref := windowReadinessRulesRef(*p); ref != "" && (repo.candidate(*p) || repo.readsReviewCheckPolicy(*p)) {
			if _, read := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]; !read {
				r.readinessRules(ctx, repo, ref, cost)
				late = append(late, number)
				continue
			}
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	maps.Copy(missing, uncovered)
	return missing, late, errors.Join(err, r.recordReadinessUnanswered(ctx, repo.full, unanswered, started))
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowReadinessRepo, subjects []windowReadinessSubject, cost *windowPassCost) (map[int]error, error) {
	if len(subjects) == 0 {
		return nil, nil
	}
	pulls := make([]windowGitHubPull, 0, len(subjects))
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
		var reviewsFailed bool
		if previous := repo.mergedReviews[p.Number]; previous != nil {
			repositoryID, pullID := p.readinessPullIDs()
			if p.State != "MERGED" || p.Head != previous.Head || p.BaseRef != previous.BaseRef ||
				repositoryID != previous.RepositoryID || pullID != previous.PullID {
				incomplete[p.Number] = fmt.Errorf("#%d did not answer the merged review's pull request and head", p.Number)
				continue
			}
			next := *previous
			next.ReadAt = subject.started
			checks, err := r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, previous.Rules.Required)
			if err != nil {
				cost.leftUnreadError(repo.full, p.Number, "could not read the merged review's head checks", err, "github_readiness_head_checks")
			} else {
				next.HeadChecks = checks
			}
			observation = &next
		} else if p.State == "OPEN" {
			observation = r.githubReadiness(ctx, repo, p, subject.started, cost)
			if observation != nil && (observation.Review == "APPROVED" || observation.Review == "NONE") {
				if err := r.finishWindowReviews(ctx, repo.windowRepo, &p, p.Head, cost); errors.As(err, new(windowReadFailure)) {
					reviewsFailed = true
					cost.leftUnreadError(repo.full, p.Number, "could not read a page of the readiness reviews", err, "github_readiness_reviews")
				}
				if !p.ReviewsUnread {
					classicOff := false
					if rules := observation.Rules; rules != nil && !rules.Reviews.LastPushApproval && slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool {
						return v.State == "APPROVED" && v.Commit != nil && v.Commit.OID != p.Head
					}) {
						classicOff = r.readinessClassicOff(ctx, repo.windowRepo, rules.Ref, cost)
					}
					observation.HeadApprovals, observation.AllApprovalsCurrent = readinessApprovals(p, observation.Rules, classicOff)
					verified = r.readVerifiedReadinessReviews(ctx, repo.windowRepo, p, observation.Review, reviewFences[p.Number].reviewsToVerify(p), cost)
				}
			}
		}
		pulls = append(pulls, p)
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation, verified)
		if err != nil {
			return nil, err
		}
		if !covered {
			if observation == nil {
				incomplete[p.Number] = fmt.Errorf("#%d has no observation for its head and target base", p.Number)
			} else if p.ReviewsUnread {
				cause := p.Causes[mergewindow.UnreadReviews]
				if reviewsFailed {
					cause = "the read of a page of its reviews failed"
				}
				incomplete[p.Number] = fmt.Errorf("#%d: %s", p.Number, cause)
			} else {
				incomplete[p.Number] = fmt.Errorf("evidence of #%d (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
					p.Number, observation.Review, observation.Conflict, observation.Rules != nil, observation.HeadChecks != nil, observation.MergeChecks != nil)
			}
		}
	}
	r.markReviewsSeen(ctx, repo.full, pulls)
	return incomplete, nil
}

func readinessApprovals(p windowGitHubPull, rules *mergewindow.GitHubReadinessRules, classicOff bool) (count int, allCurrent bool) {
	anyCommit := rules != nil && !rules.Reviews.LastPushApproval && classicOff
	approvals := make(map[string]bool)
	allCurrent = true
	for _, review := range p.Reviews.Nodes {
		if review.State != "APPROVED" {
			continue
		}
		if !review.opinion() || review.Author.Login == "" || review.Commit.OID == "" {
			return 0, false
		}
		if review.Commit.OID != p.Head && !anyCommit {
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
	if repo.readsReviewCheckPolicy(p) {
		return o.Rules != nil && o.HeadChecks != nil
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
	recent, err := recentReadinessChecks(ctx, tx, repo.full, o)
	if err != nil {
		return false, err
	}
	// The repository's row, held shared until this write commits, orders it with a ruleset wake,
	// which locks the row before the facts rows (writeRulesetWake): a wake that commits first
	// leaves its fence for the read below, and one that commits after drops the rules this write
	// stores, in a facts row this write inserts too, which the wake's update would not see before
	// this write commits. Without the row there is nothing to hold: a wake may be dropping the
	// facts of the repository now, so the write stores nothing and the subject stays uncovered
	// for a later pass, as the census's completion clock needs the row too.
	var repositoryHeld bool
	if err := tx.QueryRow(ctx, `select true from merge_window_repositories where repo = $1 for share`, repo.full).Scan(&repositoryHeld); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, tx.Commit(ctx)
		}
		return false, err
	}
	if _, err := tx.Exec(ctx, windowFactsInsert, repo.full, p.Number, p.Head); err != nil {
		return false, err
	}
	var held *mergewindow.GitHubReadiness
	var fence *windowReadinessFence
	var invalidated, settled *time.Time
	var settlement, view []byte
	var checkVersion, viewVersion *int64
	var member bool
	var trunkTip *string
	var trunkMoved *time.Time
	observed, observedRef := "", ""
	if o != nil {
		observed, observedRef = o.Head, o.BaseRef
	}
	if err := tx.QueryRow(ctx, `
		select f.github_readiness, f.github_readiness_fence, f.github_readiness_invalidated_at, c.settlement, c.version, e.settlement, e.version,
			(select max(p.recorded_at) + $4::float8 * interval '1 second'
				from merge_window_readiness_policy_fences p where p.repo = f.repo),
			coalesce(w.default_branch = $5 and exists (select from (`+windowReadinessLandingMembers+`) l
				where l.number = f.number and l.head = $3), false), w.base_sha, w.base_moved_at
		from pull_request_window_facts f left join pull_request_window_checks c
			on c.repo = f.repo and c.number = f.number and c.head_sha = $3 and not c.unread
		left join pull_request_event_window_checks e
			on e.repo = f.repo and e.number = f.number and e.head_sha = $3 and not e.unread and (select serving from ci_lane_serving)
		left join merge_window_repositories w on w.repo = f.repo
		where f.repo = $1 and f.number = $2 for update of f`,
		repo.full, p.Number, observed, mergewindow.RulesSettle.Seconds(), observedRef).Scan(&held, &fence, &invalidated, &settlement, &checkVersion,
		&view, &viewVersion, &settled, &member, &trunkTip, &trunkMoved); err != nil {
		return false, err
	}
	previous := repo.mergedReviews[p.Number]
	if previous != nil {
		if held == nil || held.Rules == nil || held.Head != previous.Head || held.BaseRef != previous.BaseRef ||
			held.RepositoryID != previous.RepositoryID || held.PullID != previous.PullID || !held.ReadAt.Equal(previous.ReadAt) {
			return false, tx.Commit(ctx)
		}
	} else if p.State == "MERGED" && held != nil && held.Rules != nil && held.Head == p.Head && held.BaseRef == p.BaseRef {
		repositoryID, pullID := p.readinessPullIDs()
		if repositoryID > 0 && pullID > 0 && held.RepositoryID == repositoryID && held.PullID == pullID {
			return true, tx.Commit(ctx)
		}
	}
	// A read is as old as its oldest part. A pass reads a branch's rules once and keeps them for each
	// later batch (githubReadiness), so where an invalidation, a ruleset wake among them, came after
	// that rules read, the read answers rules that may have changed: it stores nothing, and the
	// facts stay owed to the readiness repair. A ruleset wake also fences the repository (settled):
	// a read must start after the wake and the settle margin past it, since GitHub's rules endpoint
	// can answer the old rules for a while after it sends the delivery, and a pull request whose
	// facts row did not exist at the wake has no invalidation of its own.
	read := started
	if previous == nil && o != nil && o.Rules != nil && !o.Rules.ReadAt.IsZero() && o.Rules.ReadAt.Before(read) {
		read = o.Rules.ReadAt
	}
	if invalidated != nil && !read.After(*invalidated) || settled != nil && !read.After(*settled) {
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
	// The task readiness keeps the tip of the base branch that this read saw. The facts' base is an
	// older commit where GitHub answered with a test merge there (githubReadiness).
	var baseTip string
	var baseTipAt time.Time
	if o != nil {
		baseTip, baseTipAt = o.Base, o.ReadAt
		if p.ReadinessBase != nil && p.ReadinessBase.Target.OID != "" {
			baseTip = p.ReadinessBase.Target.OID
		}
	}
	newerHeld := held != nil && held.ReadAt.After(started)
	if newerHeld {
		// A newer read stands for this one where both answer the same base, or where the newer
		// one was read at the tip that this read saw, though this one got an older test merge.
		if o == nil || held.Head != o.Head || held.BaseRef != o.BaseRef ||
			held.Base != o.Base && (held.BaseBehindRead || held.Base != baseTip) {
			return false, tx.Commit(ctx)
		}
		o = held
	}
	checkHead := ""
	if o != nil && o.HeadChecks != nil {
		checkHead = o.Head
	}
	if o != nil {
		if fence == nil && len(recent) > 0 {
			fence = &windowReadinessFence{Head: o.Head}
		}
		if fence != nil {
			if !newerHeld && p.State == "OPEN" {
				fence.apply(o, p, verified)
			}
			fence.applyChecks(o, recent)
		}
		if !readinessChecksNotBehind(o.HeadChecks, o.Rules, settlement, view) {
			o.HeadChecks = nil
		}
	}
	covered := repo.covered(p, o)
	// A read after an invalidation that left the pull request uncovered owes another read, whether
	// it kept no rules, as where the rules read failed, or kept them and not all else, as where the
	// check rollup answered another commit: the repair reads it again (Retry) with no event to come,
	// each time in a row later than the time before (windowReadinessRetry), until a read covers it.
	owed := invalidated != nil || settled != nil
	pending := covered && o != nil && o.MergeabilityPending && !o.NonCandidate
	landing := member && o != nil && p.State == "OPEN" && landingOwed(o, trunkTip)
	baseMoved := held != nil && trunkMoved != nil && trunkMoved.After(held.ReadAt)
	if o != nil && (!covered && owed || pending || landing) && fence == nil {
		fence = &windowReadinessFence{Head: o.Head}
	}
	if fence != nil {
		fence.answered()
		switch {
		case landing && newerHeld && fence.LandingOwed > 0:
			// The newer read counted its answer already.
		case landing:
			// The waits grow only while GitHub keeps answering the same way: a new head, target
			// branch or base, or a move of the default branch since the stored read, also one back
			// to the same commit, starts them again (windowLandingRetry).
			if fence.LandingOwed > 0 && held != nil && !baseMoved &&
				held.Head == o.Head && held.BaseRef == o.BaseRef && held.Base == o.Base {
				fence.LandingOwed++
			} else {
				fence.LandingOwed = 1
			}
			fence.Retry, fence.Retries = true, fence.LandingOwed
			fence.RetryAt = r.clock.Now().Add(windowLandingRetry.Ceiling(fence.LandingOwed)).Truncate(time.Microsecond)
		default:
			if fence.LandingOwed > 0 {
				fence.LandingOwed, fence.Retries = 0, 0
			}
			wait := windowReadinessRetry
			if pending {
				wait = windowConflictRetry
				if held == nil || held.Base != o.Base || !held.MergeabilityPending {
					fence.Retries = 0
				}
			}
			fence.Retry = pending || !covered && (owed || o != nil && o.Rules != nil && len(fence.Statuses) > 0)
			if fence.Retry {
				fence.Retries++
				fence.RetryAt = r.clock.Now().Add(wait.Ceiling(fence.Retries)).Truncate(time.Microsecond)
			} else {
				fence.Retries, fence.RetryAt = 0, time.Time{}
			}
		}
	}
	if p.State == "OPEN" && o != nil && o.BaseRef != "" && baseTip != "" {
		moved, err := RecordTaskBaseTip(ctx, tx, repo.full, o.BaseRef, baseTip, baseTipAt)
		if err != nil {
			return false, err
		}
		if moved {
			if err := oweWindowTaskReadiness(ctx, tx, repo.full, 0, o.BaseRef); err != nil {
				return false, err
			}
		}
	}
	var draft *bool
	if p.State == "OPEN" {
		draft = &p.Draft
	}
	var checksUnchanged bool
	err = tx.QueryRow(ctx, `
		with checks as materialized (
			select $3 = '' or $4::bigint is not distinct from (
				select version from pull_request_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and not unread) and $7::bigint is not distinct from (
				select version from pull_request_event_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and not unread and (select serving from ci_lane_serving)) as unchanged
		), written as (
			update pull_request_window_facts f set github_readiness = $5, github_readiness_fence = $6,
				draft = coalesce(f.draft, case when f.head_sha = $8 then $9::boolean end)
			from checks where f.repo = $1 and f.number = $2 and checks.unchanged
				and (f.github_readiness is distinct from $5 or f.github_readiness_fence is distinct from $6
					or f.draft is null and f.head_sha = $8 and $9::boolean is not null)
		)
		select unchanged from checks`, repo.full, p.Number, checkHead, checkVersion, o, fence, viewVersion, p.Head, draft).Scan(&checksUnchanged)
	if err != nil {
		return false, err
	}
	if !checksUnchanged {
		return false, tx.Commit(ctx)
	}
	if repo.wakesRepair && fence != nil && fence.Retry {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
			return false, err
		}
	}
	return covered, tx.Commit(ctx)
}

// landingOwed answers whether o, GitHub's answer for a landing pull request (a member, at the head
// it lands, of a staging that passed or lands, into the default branch), leaves it owed another
// read: o holds no conflict result, or one at another commit than tip, the default branch's head the
// window knows, as one behind the tip the read saw (the reasons windowReadinessDue owes it).
func landingOwed(o *mergewindow.GitHubReadiness, tip *string) bool {
	return o.Conflict == "UNKNOWN" || o.BaseBehindRead || tip == nil || *tip != o.Base
}

// started is on the database's clock, as the invalidations and policy fences that end the wait
// early are; the wait's end is on the repair's clock, as the time it selects the due reads by. A
// pull request whose stored read began at or after started was answered by that newer read, so this
// read counts nothing for it.
func (r *WindowReconcile) recordReadinessUnanswered(ctx context.Context, full string, numbers []int, started time.Time) error {
	if len(numbers) == 0 {
		return nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, `select f.number, h.head_sha, f.github_readiness_fence from pull_request_window_facts f
		cross join lateral (select head_sha, state from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number
			order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1) h
		where f.repo = $1 and f.number = any($2) and h.state = 'open'
			and coalesce((f.github_readiness->>'read_at')::timestamptz < $3, true)
		order by f.number for update of f`, full, numbers, started)
	if err != nil {
		return err
	}
	type unanswered struct {
		number int
		head   string
		fence  *windowReadinessFence
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (unanswered, error) {
		var u unanswered
		err := row.Scan(&u.number, &u.head, &u.fence)
		return u, err
	})
	if err != nil {
		return err
	}
	for _, u := range found {
		fence := u.fence
		if fence == nil {
			fence = &windowReadinessFence{Head: u.head}
		}
		if fence.UnansweredHead != u.head {
			fence.Unanswered = 0
		}
		fence.Unanswered++
		fence.UnansweredHead, fence.UnansweredRead = u.head, started
		fence.UnansweredUntil = r.clock.Now().Add(windowUnansweredRetry.Ceiling(fence.Unanswered)).Truncate(time.Microsecond)
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = $3
			where repo = $1 and number = $2`, full, u.number, fence); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
