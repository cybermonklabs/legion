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

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessSweepInterval = 5 * time.Minute
	windowReadinessSweepTimeout  = 6*time.Minute + 30*time.Second
	windowReadinessSweepShare    = 18 * time.Second
	windowReadinessSweepQueries  = 26
	windowReadinessEventShare    = 6 * time.Second
	windowReadinessBacklogShare  = 12 * time.Second
	windowReadinessCheckBatch    = 20
)

const windowReadinessIdentity = `number fullDatabaseId repository{fullDatabaseId} state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

var windowReadinessNamed = windowReadinessSet("$1", "$2")

func windowReadinessNamedIn(repo, issues string) string {
	return "with " + windowReadinessSet(repo, issues) + " select * from named"
}

func windowReadinessSet(repo, issues string) string {
	return strings.NewReplacer("$1", repo, "$2", issues).Replace(windowReadinessSetOf)
}

const windowReadinessSetOf = `duty as materialized (
		select s.issue_key, s.task_key, s.task_id, a.id as attempt, l.placement, l.retired, p.seq as reported, p.commit_id,
			s.task_key like 'generated/merger/%' as merges, p.verdict = 'pass' and p.task_decision in ('pass', 'waiting') as passed
		from workflow_task_slots s
		join issues i on i.key = s.issue_key and i.closed_at is null
		join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = coalesce(s.attempt, s.result_attempt)
		cross join lateral (
			select placement, retired from workflow_run_launches
			where issue_key = a.issue_key and run_id = a.id order by launch desc limit 1
		) l
		left join workflow_run_reports p on p.issue_key = a.issue_key and p.run_id = a.id and p.state in ('accepted', 'applied')
		where ($2::text[] is null or s.issue_key = any($2)) and not s.cancelled and l.placement is not null
			and (s.task_key like 'generated/merger/%' or a.task @? '$ ? (@.role != "acceptance" && @.role != "tester")
				? (@.role == "reviewer" || @.type == "review" || @.type == "reviewing")'
				and a.task->>'type' is distinct from 'testing')
	), waiting as materialized (
		select s.issue_key, s.task_key, s.task_id from workflow_task_slots s
		where not s.cancelled and s.issue_key in (select issue_key from duty where passed and not merges) and not exists (
			select from workflow_run_reports p where p.issue_key = s.issue_key
				and p.run_id = coalesce(s.attempt, s.result_attempt) and p.state in ('accepted', 'applied'))
	), wanted as (
		select d.* from duty d where d.reported is null and not d.retired
		union all
		select d.* from duty d where d.passed and not d.merges and (
			exists (select from waiting w where w.issue_key = d.issue_key
				and (w.task_key like 'generated/merger/%' or w.task_key like 'generated/retro/%'))
			or exists (
				select from (
					select n.attributes->'tasks' as tasks
					from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
					where t.to_kind = 'issue' and t.to_id = d.issue_key and t.kind = 'part_of' and t.from_kind = 'plan' and t.asserted
					order by coalesce((n.attributes->>'generation')::bigint, 0) desc, n.made_at desc, n.id collate "C" desc limit 1
				) plan
				cross join lateral jsonb_array_elements(case when jsonb_typeof(plan.tasks) = 'array' then plan.tasks else '[]' end) task(value)
				join waiting w on w.issue_key = d.issue_key and w.task_id = task.value->>'id'
				where task.value->'needs' ? d.task_id or task.value->'attests' ? d.task_id
					or task.value->'qualified_needs' @> jsonb_build_array(jsonb_build_object('issue', d.issue_key, 'task_key', d.task_key)))
			or exists (
				select from workflow_nodes n where n.kind = 'plan' and n.attributes @> jsonb_build_object('tasks', jsonb_build_array(
					jsonb_build_object('qualified_needs', jsonb_build_array(jsonb_build_object('issue', d.issue_key)))))))
	), pull as (
		select lower(placement->>'repository') as repo, (placement->>'pull_request')::integer as number,
			case when not merges then reported end as reported
		from wanted where (placement->>'pull_request')::integer > 0
		union all
		select lower(made.pull->>'repository'), coalesce(made.pull->>'number', made.pull->>'pull_request')::integer, w.reported
		from wanted w
		join workflow_task_attempt_inputs n on n.issue_key = w.issue_key and n.attempt = w.attempt and n.attests
		join workflow_run_reports p on p.issue_key = n.issue_key and p.run_id = n.input_attempt and p.state in ('accepted', 'applied')
		join workflow_run_launches l on l.issue_key = p.issue_key and l.run_id = p.run_id and l.launch = p.launch
		cross join lateral (select coalesce(p.result_pull_request, l.placement) as pull) made
		where not w.merges and coalesce((w.placement->>'pull_request')::integer, 0) = 0
			and (w.commit_id is null or w.commit_id = p.commit_id)
			and lower(made.pull->>'repository') = lower(w.placement->>'repository')
	), subject as (
		select number, reported from pull where repo = $1
		union all
		select h.number, pull.reported from pull
		join pull_request_heads o on lower(o.repo) = pull.repo and o.number = pull.number
		join pull_request_heads h on h.number = o.number and lower(h.repo) = $1
			and h.pull_repository_id = o.pull_repository_id and h.pull_request_id = o.pull_request_id
		where pull.repo <> $1 and o.pull_repository_id > 0 and o.pull_request_id > 0
	), named as (
		select s.number, h.head_sha as head, h.base_ref as base, h.repository_id, h.pull_id, s.reported
		from (select number, coalesce(max(reported), 0) as reported from subject group by number) s
		cross join lateral (` + windowReadinessLatestHead + `) h
		where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
			and exists (select from workflow_task_readiness_repositories watched where watched.repo = $1)
	)`

const windowReadinessLatestHead = `select state, head_sha, base_ref, coalesce(pull_repository_id, 0) as repository_id, coalesce(pull_request_id, 0) as pull_id
	from pull_request_heads where lower(repo) = $1 and number = s.number
	order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1`

var windowReadinessMembers = `with ` + windowReadinessNamed + `, landing as (` + windowReadinessLandingMembers + `), member as (
		select number, coalesce(n.head, '') as head, coalesce(n.base, '') as base, coalesce(n.repository_id, 0) as repository_id,
			coalesce(n.pull_id, 0) as pull_id, coalesce(n.reported, 0) as reported, l.base as landing
		from named n full join (
			select l.number, min(h.base_ref) as base from landing l
			join pull_request_heads h on lower(h.repo) = $1 and h.number = l.number and h.head_sha = l.head and h.state = 'open'
			group by l.number
		) l using (number)
	)`

const windowReadinessAskedAt = `coalesce((f.github_readiness_fence#>>'{asked,at}')::timestamptz, (f.github_readiness->>'read_at')::timestamptz)`

const windowReadinessUnansweredSince = `(select case when event_at >= asked then event_at
		else least(case when f.github_readiness_invalidated_at >= asked then f.github_readiness_invalidated_at end, case when wanted > asked then wanted end) end
	from (select (f.github_readiness_fence->>'event_at')::timestamptz as event_at, (f.github_readiness_fence#>>'{wanted,at}')::timestamptz as wanted,
		coalesce(` + windowReadinessAskedAt + `, '-infinity') as asked) seen)`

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

type windowReadinessTurn struct {
	scope   windowReadinessRepo
	started time.Time
	end     time.Time
	cost    windowPassCost
	reads   windowReadinessReads
	numbers []int
	share   int
	err     error
}

func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowReadinessSweepTimeout)
	defer cancel()
	begun := r.clock.Now()
	budget, pace := &windowQueryBudget{left: windowReadinessSweepQueries}, &windowQueryPace{share: windowReadinessSweepShare}
	type member struct {
		turn *windowReadinessTurn
		windowReadinessMember
	}
	var turns []*windowReadinessTurn
	var members []member
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		turn := &windowReadinessTurn{end: begun.Add(windowReadinessSweepTimeout), cost: windowPassCost{lane: githubapp.GraphQLBulk, pace: pace, queryBudget: budget}}
		turns = append(turns, turn)
		var found []windowReadinessMember
		found, turn.err = r.openReadinessTurn(turn.cost.requests.Observe(ctx, full), repo, turn)
		for _, m := range found {
			members = append(members, member{turn, m})
		}
	}
	slices.SortStableFunc(members, func(a, b member) int { return a.asked.Compare(b.asked) })
	var order []*windowReadinessTurn
	within := budget.left * windowReadinessCheckBatch
	for place, m := range members {
		m.turn.numbers = append(m.turn.numbers, m.number)
		if place >= within {
			continue
		}
		if m.turn.share++; m.turn.share == 1 {
			order = append(order, m.turn)
		}
	}
	later := 0
	for _, turn := range order {
		later += readinessBatches(turn.share)
	}
	for _, turn := range order {
		later -= readinessBatches(turn.share)
		turn.err = r.takeReadinessTurn(turn.cost.requests.Observe(ctx, turn.scope.full), turn, max(0, min(later, budget.left-1)))
	}
	for _, turn := range turns {
		cost, full := &turn.cost, turn.scope.full
		if turn.err == nil {
			turn.err = readinessCoverageError(turn.reads.uncovered)
		}
		if turn.err == nil {
			turn.err = r.completeReadinessCoverage(ctx, full, turn.started)
		}
		r.logger.Info("dispatch: merge window readiness sweep", "repo", full, "complete", turn.err == nil,
			"subjects", cost.readinessSubjects, "asked", turn.reads.asked, "queries", cost.queries, "rules_reads", cost.readinessRuleReads,
			"github_time", cost.github+cost.readinessRuleTime, "wall", r.clock.Now().Sub(begun), "error", turn.err)
		r.logUnread(cost)
		if turn.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, turn.err))
		}
	}
	return errors.Join(append(errs, r.waitForPace(outer, pace))...)
}

func (r *WindowReconcile) openReadinessTurn(ctx context.Context, repo windowRepo, turn *windowReadinessTurn) ([]windowReadinessMember, error) {
	turn.scope.windowRepo = repo
	queue, err := r.readQueueForCoverage(ctx, repo, &turn.cost)
	if err != nil {
		return nil, err
	}
	turn.started = queue.started
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return nil, err
	}
	if _, err := r.pool.Exec(ctx, `delete from merge_window_readiness_check_runs
		where repo = $1 and recorded_at < clock_timestamp() - $2::interval`, repo.full, windowGapKeep); err != nil {
		return nil, err
	}
	if _, err := r.pool.Exec(ctx, windowReadinessMembers+`
		update pull_request_window_facts f set github_readiness = null, readiness_retries = 0, readiness_retry_at = null,
			github_readiness_fence = nullif(f.github_readiness_fence - array['asked', 'wanted', 'event_at'], '{}')
		where f.repo = $1 and (f.github_readiness is not null or f.github_readiness_fence ?| array['asked', 'wanted'])
			and not exists (select from member where member.number = f.number)
			and exists (select from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number and h.state = 'open')`,
		repo.full, nil); err != nil {
		return nil, err
	}
	members, err := r.collectReadinessMembers(ctx, windowReadinessMembers+`
		select l.number, l.head, l.base, l.repository_id, l.pull_id, l.reported, `+windowReadinessAskedAt+`, $3::text
		from member l left join pull_request_window_facts f on f.repo = $1 and f.number = l.number
		order by l.number`, repo.full, nil, queue.branch)
	turn.scope = readinessScope(repo, queue.branch, members)
	turn.cost.readinessSubjects = len(members)
	return members, err
}

func readinessBatches(pulls int) int {
	return (pulls + windowReadinessCheckBatch - 1) / windowReadinessCheckBatch
}

func (r *WindowReconcile) takeReadinessTurn(ctx context.Context, turn *windowReadinessTurn, later int) error {
	budget := turn.cost.queryBudget
	for {
		if rounds := turn.reads.pages.rounds; budget.left <= later+rounds || turn.end.Sub(r.clock.Now())-turn.cost.pace.left(r.clock.Now()) < turn.cost.pacedQuery()*time.Duration(rounds+1) {
			break
		}
		if err := r.waitForPace(ctx, turn.cost.pace); err != nil {
			return err
		}
		numbers, err := r.nextReadinessBatch(ctx, turn)
		if err != nil {
			return err
		}
		if len(numbers) == 0 {
			break
		}
		if err := r.askReadinessBatch(ctx, turn.scope, numbers, &turn.reads, &turn.cost); err != nil {
			if ctx.Err() == nil && !errors.Is(err, errWindowQueryBudget) {
				if _, limited := githubapp.AsRateLimit(err); !limited {
					err = errors.Join(err, r.skipReadinessBatch(ctx, turn.scope, numbers, err))
				}
			}
			return err
		}
		if err := r.finishReadinessReads(ctx, turn.scope, &turn.reads, &turn.cost, false); err != nil {
			return err
		}
	}
	err := r.finishReadinessReads(ctx, turn.scope, &turn.reads, &turn.cost, true)
	if errors.Is(err, errWindowQueryBudget) {
		return nil
	}
	return err
}

func (r *WindowReconcile) nextReadinessBatch(ctx context.Context, turn *windowReadinessTurn) ([]int, error) {
	unfinished := make([]int, 0, len(turn.reads.open))
	for _, subject := range turn.reads.open {
		unfinished = append(unfinished, subject.pull.Number)
	}
	left, err := r.collectReadinessMembers(ctx, windowReadinessLeft, turn.scope.full, unfinished, windowReadinessCheckBatch, windowReadinessRepairInterval)
	if err != nil {
		return nil, err
	}
	batch := make([]int, 0, windowReadinessCheckBatch)
	for _, m := range left {
		turn.scope.include(m)
		batch = append(batch, m.number)
	}
	turn.numbers = slices.DeleteFunc(turn.numbers, func(number int) bool { return slices.Contains(batch, number) })
	next := min(len(turn.numbers), windowReadinessCheckBatch-len(batch))
	batch, turn.numbers = append(batch, turn.numbers[:next]...), turn.numbers[next:]
	return batch, nil
}

func (c *windowPassCost) pacedQuery() time.Duration {
	if c.queries == 0 {
		return 0
	}
	return (c.github + c.wait) / time.Duration(c.queries)
}

func (r *WindowReconcile) skipReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int, cause error) error {
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	skipped := make([]windowReadinessSubject, 0, len(numbers))
	uncovered := make(map[int]error, len(numbers))
	for _, number := range numbers {
		skipped = append(skipped, windowReadinessSubject{pull: windowGitHubPull{Number: number}, started: started})
		uncovered[number] = cause
	}
	return r.recordReadinessAsked(ctx, repo, skipped, uncovered)
}

func (r *WindowReconcile) completeReadinessCoverage(ctx context.Context, repo string, started time.Time) error {
	_, err := r.pool.Exec(ctx, windowReadinessMembers+`, covered as (
			select coalesce(min(`+windowReadinessAskedAt+`), $3) as at,
				coalesce(bool_and(`+windowReadinessAskedAt+` is not null and f.readiness_retries = 0
					and f.github_readiness_fence->>'retry' is distinct from 'true'), true) as whole
			from member l left join pull_request_window_facts f on f.repo = $1 and f.number = l.number
		)
		update merge_window_repositories set github_readiness_complete_at = covered.at from covered
		where repo = $1 and covered.whole and (github_readiness_complete_at is null or github_readiness_complete_at < covered.at)`,
		repo, nil, started)
	return err
}

type windowReadinessRepo struct {
	windowRepo
	trunk        string
	taskSubjects map[int]windowReadinessTaskSubject
	reported     map[int]int64
}

type windowReadinessTaskSubject struct {
	head, base           string
	repositoryID, pullID int64
}

type windowReadinessMember struct {
	number int
	windowReadinessTaskSubject
	reported int64
	asked    time.Time
	trunk    string
}

func (r *WindowReconcile) collectReadinessMembers(ctx context.Context, query string, args ...any) ([]windowReadinessMember, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessMember, error) {
		var m windowReadinessMember
		var asked *time.Time
		err := row.Scan(&m.number, &m.head, &m.base, &m.repositoryID, &m.pullID, &m.reported, &asked, &m.trunk)
		if asked != nil {
			m.asked = *asked
		}
		return m, err
	})
}

func readinessScope(repo windowRepo, trunk string, members []windowReadinessMember) windowReadinessRepo {
	scope := windowReadinessRepo{windowRepo: repo, trunk: trunk,
		taskSubjects: make(map[int]windowReadinessTaskSubject, len(members)), reported: make(map[int]int64, len(members))}
	for _, m := range members {
		scope.include(m)
	}
	return scope
}

func (repo windowReadinessRepo) include(m windowReadinessMember) {
	repo.reported[m.number] = max(repo.reported[m.number], m.reported)
	if m.head != "" {
		repo.taskSubjects[m.number] = m.windowReadinessTaskSubject
	}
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

type windowReadinessReads struct {
	pages     windowReadinessPages
	open      []windowReadinessSubject
	asked     int
	uncovered map[int]error
}

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int, cost *windowPassCost) (map[int]error, error) {
	var reads windowReadinessReads
	if err := r.askReadinessBatch(ctx, repo, numbers, &reads, cost); err != nil {
		return nil, err
	}
	err := r.finishReadinessReads(ctx, repo, &reads, cost, true)
	return reads.uncovered, err
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowReadinessRepo, subjects []windowReadinessSubject, cost *windowPassCost) (map[int]error, error) {
	reads := windowReadinessReads{open: subjects}
	err := r.finishReadinessReads(ctx, repo, &reads, cost, true)
	return reads.uncovered, err
}

func (r *WindowReconcile) askReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int, reads *windowReadinessReads, cost *windowPassCost) error {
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
	var missing []windowReadinessSubject
	for i, number := range numbers {
		p := data.Repository.Pulls["p"+strconv.Itoa(i)]
		if p == nil || p.Number != number || p.Refused != "" {
			missing = append(missing, windowReadinessSubject{pull: windowGitHubPull{Number: number}, started: started})
			reads.leave(number, fmt.Errorf("the batch did not answer #%d", number))
			continue
		}
		reads.open = append(reads.open, windowReadinessSubject{pull: *p, started: started})
	}
	reads.asked += len(missing)
	return r.recordReadinessAsked(ctx, repo, missing, reads.uncovered)
}

func (reads *windowReadinessReads) leave(number int, cause error) {
	if reads.uncovered == nil {
		reads.uncovered = make(map[int]error)
	}
	reads.uncovered[number] = cause
}

func (r *WindowReconcile) finishReadinessReads(ctx context.Context, repo windowReadinessRepo, reads *windowReadinessReads, cost *windowPassCost, last bool) error {
	for len(reads.open) != 0 {
		reviewFences, err := r.readinessReviewFences(ctx, repo.full, cost)
		if err != nil {
			return err
		}
		reads.pages.wanted, reads.pages.rounds = nil, 0
		var waiting, stored []windowReadinessSubject
		for _, subject := range reads.open {
			reads.pages.missed = false
			evidence := r.readinessEvidence(ctx, repo, subject, reviewFences[subject.pull.Number], &reads.pages, cost)
			if reads.pages.missed {
				waiting = append(waiting, subject)
				continue
			}
			cause, err := r.storeReadinessEvidence(ctx, repo, subject, evidence)
			if err != nil {
				return err
			}
			if cause != nil {
				reads.leave(subject.pull.Number, cause)
			}
			stored = append(stored, subject)
		}
		reads.open = waiting
		reads.asked += len(stored)
		if err := r.recordReadinessAsked(ctx, repo, stored, reads.uncovered); err != nil {
			return err
		}
		if len(waiting) == 0 || !last && len(reads.pages.wanted) < windowReadinessCheckBatch {
			return nil
		}
		if err := r.readReadinessPages(ctx, repo, &reads.pages, cost); err != nil {
			return err
		}
	}
	return nil
}

type windowReadinessEvidence struct {
	pull        windowGitHubPull
	observation *mergewindow.GitHubReadiness
	verified    map[windowReadinessReviewProof]bool
}

func (r *WindowReconcile) readinessEvidence(ctx context.Context, repo windowReadinessRepo, subject windowReadinessSubject,
	fences windowReadinessReviewFences, pages *windowReadinessPages, cost *windowPassCost) windowReadinessEvidence {
	evidence := windowReadinessEvidence{pull: subject.pull}
	p := &evidence.pull
	if p.State != "OPEN" {
		return evidence
	}
	o := r.githubReadiness(ctx, repo, *p, subject.started, pages, cost)
	evidence.observation = o
	if o == nil || o.Review != "APPROVED" && o.Review != "NONE" {
		return evidence
	}
	p.Reviews.Nodes = slices.Clip(p.Reviews.Nodes)
	_ = finishWindowReviews(p, func(cursor string) (*windowGitHubPull, error) { return pages.reviews(*p, cursor) })
	if !p.ReviewsUnread {
		o.HeadApprovals, o.AllApprovalsCurrent = currentHeadApprovals(*p)
		evidence.verified = readinessVerifiedReviews(repo.windowRepo, *p, o.Review, fences.reviewsToVerify(*p), pages, cost)
	}
	return evidence
}

func (r *WindowReconcile) storeReadinessEvidence(ctx context.Context, repo windowReadinessRepo, subject windowReadinessSubject, evidence windowReadinessEvidence) (error, error) {
	p, o := evidence.pull, evidence.observation
	if task, native := repo.taskSubjects[p.Number]; native && p.State != "OPEN" {
		repositoryID, pullID := p.readinessPullIDs()
		if p.State != "CLOSED" && p.State != "MERGED" ||
			repositoryID <= 0 || pullID <= 0 || repositoryID != task.repositoryID || pullID != task.pullID {
			return fmt.Errorf("#%d has no terminal answer for its native pull identity", p.Number), nil
		}
	}
	covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, o, evidence.verified)
	switch {
	case err != nil || covered:
		return nil, err
	case o == nil:
		return fmt.Errorf("#%d has no observation for its head and target base", p.Number), nil
	case p.ReviewsUnread:
		return fmt.Errorf("#%d: %s", p.Number, p.Causes[mergewindow.UnreadReviews]), nil
	}
	return fmt.Errorf("evidence of #%d (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
		p.Number, o.Review, o.Conflict, o.Rules != nil, o.HeadChecks != nil, o.MergeChecks != nil), nil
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
			o.Head == task.head && o.BaseRef == task.base &&
			repositoryID > 0 && pullID > 0 && repositoryID == task.repositoryID && pullID == task.pullID &&
			o.ConflictPull != nil && *o.ConflictPull == mergewindow.GitHubPull{RepositoryID: repositoryID, PullID: pullID}
	}
	if p.Draft || o.Review == "CHANGES_REQUESTED" || o.Review == "REVIEW_REQUIRED" || o.Conflict == "CONFLICTING" {
		return true
	}
	ref := windowReadinessRulesRef(p)
	if o.NonCandidate && ref != "" && repo.trunk != "" && ref != repo.trunk {
		return true
	}
	return o.Rules != nil && o.HeadChecks != nil && o.Conflict == "MERGEABLE" && (o.MergeabilityPending || o.MergeChecks != nil)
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
		if o == nil || held.Head != o.Head || held.BaseRef != o.BaseRef {
			return false, tx.Commit(ctx)
		}
		o = held
	} else if o != nil {
		settleReadinessConflict(o, held, p)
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
	if fence == nil && !covered {
		fence = &windowReadinessFence{Head: p.Head}
	}
	if fence != nil {
		fence.Retry = !covered
	}
	if o != nil && p.ReadinessBase != nil && p.ReadinessBase.Target.OID != "" {
		moved, err := recordWindowTaskBase(ctx, tx, repo.full, p.BaseRef, p.ReadinessBase.Target.OID, started)
		if err != nil {
			return false, err
		}
		if moved {
			if err := oweWindowTaskReadiness(ctx, tx, repo.full, 0, p.BaseRef); err != nil {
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
