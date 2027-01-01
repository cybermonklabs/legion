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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errReadinessIncomplete = errors.New("readiness sweep incomplete")

const windowReadinessLastAttempt = `greatest(w.github_readiness_complete_at, w.github_readiness_empty_at)`

const windowReadinessLegacyPush = `case when w.base_moved_at > greatest(` + windowReadinessLastAttempt + `, '-infinity')
	then w.base_moved_at end`

const windowReadinessFirstPush = `least(w.github_readiness_push_at, w.github_readiness_census_push_at, ` + windowReadinessLegacyPush + `)`

const windowReadinessGapOwed = `(g.repo is null or g.repo = w.repo) and
	g.recorded_at > greatest(w.github_readiness_complete_at, w.github_readiness_prior_empty_at, '-infinity')`

// MergeWindowReadinessBackstopChannel wakes the census when a repository starts, a base moves or a gap is recorded.
const MergeWindowReadinessBackstopChannel = "dispatch_merge_window_readiness_backstop"

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessSweepInterval = 5 * time.Minute
	windowReadinessRetry         = 5 * time.Minute
	windowReadinessPushDelay     = 5 * time.Minute
	windowReadinessSweepTimeout  = 6*time.Minute + 30*time.Second
	windowReadinessSweepShare    = 18 * time.Second
	windowReadinessEventShare    = 6 * time.Second
	windowReadinessCheckBatch    = 20
)

const windowReadinessPullIDs = `fullDatabaseId repository{fullDatabaseId}`

const windowReadinessIdentity = `number ` + windowReadinessPullIDs + ` state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

const windowReadinessSubjectSelection = windowReadinessIdentity +
	` baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}`

const windowReadinessReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login ... on Node{id}} commit{oid}}`

func (r *WindowReconcile) runGitHubReadinessSweep(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	duty.RunWoken(ctx, duty.WokenLoop{
		Clock: r.clock, Wake: wake, MinGap: windowWakeGap,
		Pass: func(ctx context.Context) time.Time {
			var next time.Time
			r.readinessSweepTurn.Lock()
			served := duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessSweepLease, time.Time{}, 0, func(leased context.Context) {
				var err error
				next, err = r.readOwedGitHubReadiness(leased)
				if err != nil && leased.Err() == nil {
					r.logger.Warn("dispatch: merge window readiness backstop", "error", err)
					if next.IsZero() {
						next = r.clock.Now().Add(windowReadinessRetry)
					}
				}
			})
			r.readinessSweepTurn.Unlock()
			if !served {
				return r.clock.Now().Add(duty.Jittered(windowWakeGap))
			}
			if look := r.clock.Now().Add(windowReadinessPushDelay); next.IsZero() || next.After(look) {
				return look
			}
			return next
		},
	})
}

func (r *WindowReconcile) runMergedReviewChecks(ctx context.Context, leases duty.Leases, first time.Time) {
	duty.RunWoken(ctx, duty.WokenLoop{Clock: r.clock, MinGap: windowWakeGap,
		Pass: func(ctx context.Context) time.Time {
			if r.clock.Now().Before(first) {
				return first
			}
			r.readinessSweepTurn.Lock()
			now := r.clock.Now()
			next := now.Add(windowReadinessSweepInterval)
			ran := duty.Exclusive(ctx, r.logger, leases, windowReadinessSweepLease, now, windowReadinessSweepInterval, func(ctx context.Context) {
				if err := r.sweepMergedReviewChecks(ctx); err != nil && ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window merged review checks", "error", err)
				}
			})
			r.readinessSweepTurn.Unlock()
			if !ran && ctx.Err() == nil {
				if served, err := duty.PeriodServed(ctx, r.pool, windowReadinessSweepLease, now, windowReadinessSweepInterval); err != nil || !served {
					return r.clock.Now().Add(duty.Jittered(windowWakeGap))
				}
			}
			return next
		},
	})
}

func (r *WindowReconcile) sweepMergedReviewChecks(ctx context.Context) error {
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
		err = r.readMergedReviewChecks(readCtx, repo, &cost)
		cancel()
		r.logger.Info("dispatch: merge window merged review checks", "repo", full, "complete", err == nil,
			"github_time", cost.github+cost.readinessRuleTime, "wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts(), "error", err)
		r.logUnread(&cost)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
		}
	}
	return errors.Join(errs...)
}

type windowReadinessScope struct {
	repo          string
	gap           *time.Time
	gapSeconds    *float64
	gapLimit      *float64
	hourlySeconds *float64
	pushSeconds   *float64
	retryDelay    time.Duration
	failures      int
	pushClaimed   bool
}

func (r *WindowReconcile) readOwedGitHubReadiness(ctx context.Context) (time.Time, error) {
	now := r.clock.Now()
	rows, err := r.pool.Query(ctx, `
		select w.repo, gap.at,
			extract(epoch from (`+windowReadinessLastAttempt+` + $4::interval) - statement_timestamp())::float8,
			extract(epoch from gap.first + $4::interval - statement_timestamp())::float8,
			extract(epoch from (`+windowReadinessLastAttempt+` + $2::interval) - statement_timestamp())::float8,
			extract(epoch from (`+windowReadinessFirstPush+` + $3::interval) - statement_timestamp())::float8,
			greatest(0, extract(epoch from w.github_readiness_retry_at - statement_timestamp()))::float8,
			coalesce(w.github_readiness_census_failures, 0)
		from merge_window_repositories w
		left join lateral (
			select max(g.recorded_at) as at, min(g.recorded_at) as first from merge_window_event_gaps g
			where `+windowReadinessGapOwed+`
		) gap on true
		where w.repo = any($1)
		order by w.repo`, r.readiness, windowColdReadAge, windowReadinessPushDelay, windowReadinessRetry)
	if err != nil {
		return time.Time{}, err
	}
	scopes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessScope, error) {
		var scope windowReadinessScope
		var seconds float64
		err := row.Scan(&scope.repo, &scope.gap, &scope.gapSeconds, &scope.gapLimit, &scope.hourlySeconds, &scope.pushSeconds,
			&seconds, &scope.failures)
		scope.retryDelay = time.Duration(seconds * float64(time.Second))
		return scope, err
	})
	if err != nil {
		return time.Time{}, err
	}
	periods, err := r.readinessPeriodDeadlines(ctx, scopes)
	if err != nil {
		return time.Time{}, err
	}
	var errs []error
	var next time.Time
	retryAt := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, scope := range scopes {
		due := now
		reason := "initial coverage"
		switch {
		case scope.gap != nil:
			reason = "recorded event gap"
			hold := scope.gapSeconds
			if period, ok := periods[strings.ToLower(scope.repo)]; ok && hold != nil && scope.gapLimit != nil {
				if limit := min(period, *scope.gapLimit); limit > *hold {
					hold = &limit
				}
			}
			if hold != nil && *hold > 0 {
				wait := *hold
				if scope.pushSeconds != nil && *scope.pushSeconds < wait {
					wait = max(*scope.pushSeconds, 0)
				}
				due = now.Add(time.Duration(wait * float64(time.Second)))
			}
		case scope.pushSeconds != nil && scope.hourlySeconds != nil && *scope.pushSeconds < *scope.hourlySeconds:
			reason = "base branch moved"
			due = now.Add(time.Duration(*scope.pushSeconds * float64(time.Second)))
		case scope.hourlySeconds != nil:
			reason = "hourly recovery"
			due = now.Add(time.Duration(*scope.hourlySeconds * float64(time.Second)))
		}
		if retry := now.Add(scope.retryDelay); scope.retryDelay > 0 && retry.After(due) {
			due = retry
		}
		start := r.clock.Now()
		if due.After(start) {
			retryAt(due)
			continue
		}
		if err := duty.WriteFenced(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `update merge_window_repositories w
				set github_readiness_census_push_at = `+windowReadinessFirstPush+`,
					github_readiness_push_at = null
				where repo = $1 returning github_readiness_census_push_at is not null`, scope.repo).Scan(&scope.pushClaimed)
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: reserve readiness listing: %w", scope.repo, err))
			retryAt(start.Add(windowReadinessRetry))
			continue
		}
		if _, err := r.readGitHubReadinessScope(ctx, scope, reason); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", scope.repo, err))
			if errors.Is(context.Cause(ctx), duty.ErrFenced) {
				return next, errors.Join(errs...)
			}
			failures := min(scope.failures+1, maxReadinessFailures)
			if errors.Is(err, errReadinessIncomplete) {
				failures = 0
			}
			if ctx.Err() != nil {
				failures = scope.failures
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			_, writeErr := duty.ExecFenced(writeCtx, r.pool, `update merge_window_repositories
				set github_readiness_retry_at = clock_timestamp() + $2::interval,
					github_readiness_census_failures = $3
				where repo = $1`, scope.repo, windowReadinessRetry, failures)
			cancel()
			if writeErr != nil {
				errs = append(errs, fmt.Errorf("%s: record readiness retry: %w", scope.repo, writeErr))
			}
			retryAt(r.clock.Now().Add(windowReadinessRetry))
			continue
		}
		var seconds float64
		err := r.pool.QueryRow(ctx, `
			select extract(epoch from greatest(least(
				`+windowReadinessLastAttempt+` + $2::interval,
				`+windowReadinessFirstPush+` + $3::interval,
				case when exists(select from merge_window_event_gaps g where `+windowReadinessGapOwed+`)
					then `+windowReadinessLastAttempt+` + $4::interval end), w.github_readiness_retry_at) - statement_timestamp())::float8
			from merge_window_repositories w where w.repo = $1`,
			scope.repo, windowColdReadAge, windowReadinessPushDelay, windowReadinessRetry).Scan(&seconds)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: read readiness census deadline: %w", scope.repo, err))
			retryAt(r.clock.Now().Add(windowWakeGap))
		} else {
			retryAt(r.clock.Now().Add(time.Duration(seconds * float64(time.Second))))
		}
	}
	return next, errors.Join(errs...)
}

func (r *WindowReconcile) readinessPeriodDeadlines(ctx context.Context, scopes []windowReadinessScope) (map[string]float64, error) {
	var gapped []string
	for _, scope := range scopes {
		if scope.gap != nil {
			gapped = append(gapped, scope.repo)
		}
	}
	if len(gapped) == 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, windowReadinessDue+`
		select lower(repo), extract(epoch from min(greatest(date_bin($2::interval, read_at,
			coalesce(census_at, timestamptz '2000-01-01 00:00:00+00')) + $2::interval, `+windowReadinessRepairHolds+`))
			- statement_timestamp())::float8
		from observations where review_policy and read_at is not null and coalesce(read_at >= empty_at, true)
		group by lower(repo)`,
		gapped, windowReadinessRetry, windowReadinessMergeabilityRetry, windowColdReadAge)
	if err != nil {
		return nil, err
	}
	periods := make(map[string]float64)
	var repo string
	var seconds float64
	_, err = pgx.ForEachRow(rows, []any{&repo, &seconds}, func() error {
		periods[repo] = seconds
		return nil
	})
	return periods, err
}

func (r *WindowReconcile) readGitHubReadinessScope(ctx context.Context, scope windowReadinessScope, reason string) (bool, error) {
	repo, err := settingRepo(scope.repo)
	if err != nil {
		return false, err
	}
	cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
	start := r.clock.Now()
	readCtx := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(readCtx, repo.full), windowReadinessSweepTimeout)
	defer cancel()
	complete, err := r.sweepGitHubReadinessRepository(readCtx, repo, scope.pushClaimed, &cost)
	outcome := "complete"
	switch {
	case err != nil:
		outcome = "incomplete"
	case !complete:
		outcome = "UNKNOWN"
	}
	if _, notifyErr := r.pool.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); notifyErr != nil && ctx.Err() == nil {
		r.logger.Warn("dispatch: wake readiness repair after a listing", "repo", repo.full, "error", notifyErr)
	}
	end := r.clock.Now()
	r.logger.Info("dispatch: merge window readiness census", "repo", repo.full, "scope", reason, "gap_at", scope.gap,
		"window_start", start, "window_end", end, "outcome", outcome, "complete", complete,
		"subjects", cost.readinessSubjects, "candidates", cost.readinessCandidates, "rules_reads", cost.readinessRuleReads,
		"github_time", cost.github+cost.readinessRuleTime, "wall", end.Sub(start), "requests", cost.requests.Counts(), "error", err)
	r.logUnread(&cost)
	return complete, err
}

func (r *WindowReconcile) sweepGitHubReadinessRepository(ctx context.Context, repo windowRepo, pushCensus bool, cost *windowPassCost) (bool, error) {
	queue, err := r.readQueueForCoverage(ctx, repo, cost)
	if err != nil {
		return false, err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return false, err
	}
	scope, err := r.readinessRepo(ctx, repo, queue.branch, nil)
	if err != nil {
		return false, err
	}
	scope.pushCensus = pushCensus
	var pushedBase string
	if err := r.pool.QueryRow(ctx, `
		select coalesce((select base_sha from merge_window_repositories w
			where w.repo = $1 and w.default_branch = $2 and w.base_moved_at <= $3
				and w.base_moved_at > greatest(w.github_readiness_complete_at, '-infinity')), '')`,
		repo.full, queue.branch, queue.started).Scan(&pushedBase); err != nil {
		return false, err
	}
	staleBase := pushedBase != "" && queue.base != pushedBase
	scope.staleCensusBase = &staleBase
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
			if pushedBase != "" && p.BaseRef == queue.branch && p.ReadinessBase != nil && p.ReadinessBase.Target.OID != pushedBase {
				staleBase = true
			}
			if scope.candidate(p) || scope.readsReviewCheckPolicy(p) {
				cost.readinessCandidates++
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
		return false, err
	}
	if len(census.heads) == 0 {
		claimedPush := `least(w.github_readiness_census_push_at, case when w.base_moved_at <= $2
			then ` + windowReadinessLegacyPush + ` end)`
		_, err := duty.ExecFenced(ctx, r.pool, `update merge_window_repositories w
			set github_readiness_prior_empty_at = case when w.github_readiness_empty_at < $2
					then w.github_readiness_empty_at else w.github_readiness_prior_empty_at end,
				github_readiness_empty_at = greatest(w.github_readiness_empty_at, $2),
				github_readiness_census_failures = null,
				github_readiness_census_push_at = case when known.has_open_pulls then `+claimedPush+` end,
				github_readiness_retry_at = case when known.has_open_pulls and `+claimedPush+` is not null
					or exists(select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo)
						and g.recorded_at <= $2
						and g.recorded_at > greatest(w.github_readiness_complete_at, w.github_readiness_empty_at, '-infinity'))
					then clock_timestamp() + $3::interval end
			from (select exists(select from pull_request_heads h where lower(h.repo) = $1 and h.state = 'open') as has_open_pulls) known
			where w.repo = $1`, repo.full, queue.started, windowReadinessRetry)
		return false, err
	}
	if len(candidates) != 0 {
		if err := readBatch(candidates, listed); err != nil {
			return false, err
		}
		candidates = candidates[:0]
	}
	if census.multiplePages {
		identity := `number state headRefOid baseRefName`
		if len(scope.taskSubjects) != 0 {
			identity += " " + windowReadinessPullIDs
		}
		confirmed, err := r.readReadinessCensus(ctx, scope, cost, identity, func(pulls []windowGitHubPull, _ time.Time) error {
			for _, p := range pulls {
				head := scope.censusHead(p)
				if head.head == "" || head.baseRef == "" {
					return fmt.Errorf("the readiness census did not answer the head and target branch of #%d", p.Number)
				}
				if census.heads[p.Number] != head || uncovered[p.Number] != nil {
					candidates = append(candidates, p.Number)
				}
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if confirmed.countChanged {
			return false, fmt.Errorf("%w: open pull request membership changed during confirmation", errReadinessIncomplete)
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
				return false, err
			}
		}
	}
	if err := readinessCoverageError(uncovered); err != nil {
		return false, err
	}
	if staleBase {
		_, err := duty.ExecFenced(ctx, r.pool, `update merge_window_repositories
			set github_readiness_retry_at = clock_timestamp() + $2::interval,
				github_readiness_census_failures = null
			where repo = $1`, repo.full, windowReadinessRetry)
		return false, err
	}
	tag, err := duty.ExecFenced(ctx, r.pool, `update merge_window_repositories
		set github_readiness_complete_at = $2, github_readiness_retry_at = null,
			github_readiness_census_push_at = null, github_readiness_census_failures = null
		where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)`,
		repo.full, queue.started)
	if err == nil && tag.RowsAffected() == 0 {
		return false, fmt.Errorf("%w: no repository row accepted the completion clock", errReadinessIncomplete)
	}
	return err == nil, err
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
	trunk           string
	taskSubjects    map[int]windowReadinessTaskSubject
	pushCensus      bool
	staleCensusBase *bool
	repairs         map[int]windowReadinessRepair
	mergedReviews   map[int]*mergewindow.GitHubReadiness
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
			from pull_request_heads h where lower(h.repo) = $1 and ($2::integer[] is null or h.number = any($2))
			order by h.number, `+windowReadinessHeadOrder+`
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

func (r *WindowReconcile) queryReadinessBatch(ctx context.Context, repo windowRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) (map[int]*windowGitHubPull, time.Time, error) {
	vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: numbers}
	var declared, fields strings.Builder
	for i, number := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		selection := windowReadinessSubjectSelection
		if !repairs[number].light {
			selection = windowReadinessIdentity + windowReadinessSelection +
				` latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReadinessReviewNodes + `}`
		}
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection)
	}
	if writes, ok := ctx.Value(readinessWriteContextKey{}).(context.Context); ok {
		ctx = githubapp.WithGraphQLAnswerContext(ctx, writes)
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return nil, started, err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return nil, started, errors.New("the readiness batch did not answer its repository")
	}
	pulls := make(map[int]*windowGitHubPull, len(numbers))
	for i, number := range numbers {
		alias := "p" + strconv.Itoa(i)
		p := data.Repository.Pulls[alias]
		if p == nil || p.Number != number || p.Refused != "" {
			if failure := data.Repository.failures[alias]; failure != nil {
				cost.leftUnreadError(repo.full, number, "GitHub refused the read of the pull request", windowReadFailure{failure}, "github_readiness_pull")
			}
			continue
		}
		if failure := data.Repository.stackFailures[alias]; failure != nil {
			cost.leftUnreadError(repo.full, number, "GitHub refused the stack of the pull request", windowReadFailure{failure}, "github_readiness_stack")
		}
		pulls[number] = p
	}
	return pulls, started, nil
}

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (map[int]error, error) {
	pulls, started, err := r.queryReadinessBatch(ctx, repo.windowRepo, numbers, nil, cost)
	if err != nil {
		return nil, err
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing := map[int]error{}
	for _, number := range numbers {
		p := pulls[number]
		if p == nil {
			missing[number] = fmt.Errorf("the batch did not answer #%d", number)
			continue
		}
		if head, ok := expected[number]; ok && (p.State != "OPEN" || head != repo.censusHead(*p)) {
			missing[number] = fmt.Errorf("the batch did not answer the listed pull request, head and target branch of #%d", number)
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
	writes := readinessWriteContext(ctx)
	reviewFences, err := r.readinessReviewFences(writes, repo.full, cost)
	if err != nil {
		return nil, err
	}
	incomplete := map[int]error{}
	for _, subject := range subjects {
		p := subject.pull
		if _, native := repo.taskSubjects[p.Number]; native && p.State != "OPEN" && !repo.canRepairHead(p) {
			incomplete[p.Number] = fmt.Errorf("#%d has no terminal answer for its native pull identity", p.Number)
			continue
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
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation, verified)
		if err != nil {
			return incomplete, err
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
	return incomplete, nil
}

func (repo windowReadinessRepo) canRepairHead(p windowGitHubPull) bool {
	switch p.State {
	case "OPEN":
		if p.Head == "" || p.BaseRef == "" {
			return false
		}
	case "CLOSED", "MERGED":
	default:
		return false
	}
	if task, native := repo.taskSubjects[p.Number]; native {
		repositoryID, pullID := p.readinessPullIDs()
		return repositoryID > 0 && pullID > 0 && repositoryID == task.repositoryID && pullID == task.pullID
	}
	return true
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
	if o == nil || o.Review == "" || p.ReviewsUnread {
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
	return readinessCandidateCovered(o)
}

func readinessCandidateCovered(o *mergewindow.GitHubReadiness) bool {
	return o.Rules != nil && o.HeadChecks != nil && (o.MergeabilityPending || o.Conflict == "MERGEABLE" && o.MergeChecks != nil)
}

func (r *WindowReconcile) storeReadinessSubject(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time,
	o *mergewindow.GitHubReadiness, verified map[windowReadinessReviewProof]bool) (bool, error) {
	readCtx := ctx
	ctx = readinessWriteContext(ctx)
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockReadinessPolicyShared(ctx, tx, repo.full); err != nil {
		return false, err
	}
	if o != nil && o.BaseRef != "" && o.Base != "" {
		if _, err := tx.Exec(ctx, `select from workflow_task_readiness_base_tips where repo = $1 and base_ref = $2 for update`,
			repo.full, o.BaseRef); err != nil {
			return false, err
		}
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
	if previous := repo.mergedReviews[p.Number]; previous != nil {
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
	if (invalidated != nil && !started.After(*invalidated)) || (policyAt != nil && !started.After(*policyAt)) {
		_, native := repo.taskSubjects[p.Number]
		return !native || p.Mergeable != "CONFLICTING", tx.Commit(ctx)
	}
	if held != nil && held.Head != p.Head {
		var holdsCurrentHead bool
		if err := tx.QueryRow(ctx, `
			select coalesce((select h.head_sha = $3 from pull_request_heads h
				where lower(h.repo) = $1 and h.number = $2
				order by `+windowReadinessHeadOrder+` limit 1), false)`,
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
		if p.State == "OPEN" && policyAt != nil && o.Rules != nil && !o.Rules.PolicyAt.Equal(*policyAt) {
			o.Rules, o.HeadChecks, o.MergeChecks = nil, nil, nil
		}
		if fence == nil && len(recent) > 0 {
			fence = &windowReadinessFence{Head: o.Head}
		}
		if fence != nil {
			if !newerHeld && p.State == "OPEN" {
				fence.apply(o, p, verified)
			}
			fence.applyChecks(o, recent)
		}
		if !readinessChecksNotBehind(o.HeadChecks, o.Rules, settlement) {
			o.HeadChecks = nil
		}
	}
	covered := repo.covered(p, o)
	if newerHeld {
		covered = (fence == nil || !fence.Incomplete && !fence.Retry) && o.Review != "" &&
			(o.NonCandidate || readinessCandidateCovered(o))
	}
	repair, repairing := repo.repairs[p.Number]
	samePendingMerge := held != nil && o != nil && held.MergeabilityPending && o.MergeabilityPending &&
		held.Head == o.Head && held.BaseRef == o.BaseRef && held.Base == o.Base && held.NonCandidate == o.NonCandidate
	pendingCandidate := o != nil && o.MergeabilityPending && !o.NonCandidate
	if fence == nil && (!covered || pendingCandidate || repairing && samePendingMerge) {
		fence = &windowReadinessFence{Head: p.Head}
	}
	if fence != nil {
		if !newerHeld {
			if !samePendingMerge {
				fence.MergeabilityRetried, fence.PendingMergeAt = false, nil
			}
			if pendingCandidate && !repo.pushCensus && fence.PendingMergeAt == nil && !fence.MergeabilityRetried {
				pendingAt := o.ReadAt
				if samePendingMerge {
					pendingAt = held.ReadAt
				}
				fence.PendingMergeAt = &pendingAt
			}
			if repairing && samePendingMerge && !fence.MergeabilityRetried {
				retryAt := held.ReadAt.Add(windowReadinessRetry)
				if fence.PendingMergeAt != nil {
					retryAt = fence.PendingMergeAt.Add(windowReadinessMergeabilityRetry)
				}
				fence.MergeabilityRetried = !started.Before(retryAt)
			}
			if fence.MergeabilityRetried {
				fence.PendingMergeAt = nil
			}
		}
		interrupted := !covered && !newerHeld && p.State == "OPEN" && errors.Is(context.Cause(readCtx), errReadinessRepairBudget)
		wantsRetry := !covered && (interrupted || invalidated != nil || o != nil && o.Rules != nil && len(fence.Statuses) > 0)
		fence.Retry = wantsRetry || newerHeld && fence.Retry
		fence.Incomplete = !covered || newerHeld && fence.Incomplete
		covered = !fence.Incomplete && !fence.Retry
		if repairing && !covered && !interrupted && !newerHeld && p.State == "OPEN" &&
			(fence.HeadRepairAt == nil || started.After(*fence.HeadRepairAt)) {
			fence.HeadRepairAt, fence.HeadRepairHead, fence.HeadRepairBaseRef = &started, p.Head, p.BaseRef
			fence.HeadRepairBaseSHA = nil
			if repair.baseRef == p.BaseRef {
				fence.HeadRepairBaseSHA = &repair.baseSHA
			}
		}
		if (covered || interrupted) && fence.HeadRepairAt != nil && !fence.HeadRepairAt.After(started) {
			fence.HeadRepairAt, fence.HeadRepairHead, fence.HeadRepairBaseRef = nil, "", ""
			fence.HeadRepairBaseSHA = nil
		}
	}
	if p.State == "OPEN" && o != nil && o.BaseRef != "" && o.Base != "" {
		moved, believed, err := recordWindowTaskBase(ctx, tx, repo.full, o.BaseRef, o.Base, o.ReadAt)
		if err != nil {
			return false, err
		}
		if !believed {
			if repo.staleCensusBase != nil {
				*repo.staleCensusBase = true
				return true, tx.Commit(ctx)
			}
			if err := recordWindowReadinessRefusal(ctx, tx, repo.full, p.Number, started, repair, repairing); err != nil {
				return false, err
			}
			return true, tx.Commit(ctx)
		}
		if moved {
			if err := oweWindowTaskReadiness(ctx, tx, repo.full, 0, o.BaseRef); err != nil {
				return false, err
			}
		}
	}
	if fence != nil {
		fence.RefusedAt, fence.RefusedHead, fence.RefusedBase, fence.RefusedQuick = nil, "", "", 0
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
