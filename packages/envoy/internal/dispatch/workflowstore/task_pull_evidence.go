package workflowstore

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part task_pull_head.go

//carry:part task_opening_reference.go

func (w *TaskWorkflow) readTaskPulls(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return w.readLegacyTaskPulls(ctx, q)
	}
	if err := w.readTaskLaunchPulls(ctx, q); err != nil {
		return err
	}
	attempts := make([]*TaskAttempt, len(w.Attempts))
	for i := range w.Attempts {
		attempts[i] = &w.Attempts[i]
	}
	if err := w.bindBranchPulls(ctx, q, attempts); err != nil {
		return err
	}
	var repositories []string
	var numbers []int
	var issueRepositories []string
	var issueNumbers []int
	var repositoryIDs, pullIDs []int64
	var reported []bool
	addSubject := func(pull report.ResultPullRequest, result bool) {
		repositories = append(repositories, strings.ToLower(pull.Repository))
		numbers = append(numbers, pull.Number)
		repositoryIDs = append(repositoryIDs, pull.RepositoryID)
		pullIDs = append(pullIDs, pull.PullID)
		reported = append(reported, result)
	}
	opening := w.taskOpeningReference()
	if pull := opening.PullRequest(); pull != nil && w.checkOnlyDefaultPlan() {
		addSubject(*pull, false)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if p := attempt.PreparedPlacement; p != nil {
			issueRepositories = append(issueRepositories, strings.ToLower(p.Repository))
			issueNumbers = append(issueNumbers, p.PullRequest)
		}
		slot := w.Slot(attempt.TaskKey)
		selected := selectedAttempt(slot, attempt)
		if attempt.BoundPull != nil {
			subject := *attempt.BoundPull
			subject.Repository = attempt.Definition.Repository
			addSubject(subject, false)
		}
		if slot != nil && !slot.Cancelled && w.TaskForAttempt(attempt).ProducesWork() {
			if pull := ResultPullRequest(attempt); pull != nil {
				subject := *pull
				state := w.byAttempt[attempt.ID]
				if state.pullRepositoryID != 0 && state.pullRequestID != 0 {
					subject.RepositoryID, subject.PullID = state.pullRepositoryID, state.pullRequestID
				} else if w.legacyReceipt(attempt) && subject.RepositoryID == 0 && subject.PullID == 0 {
					subject.RepositoryID, subject.PullID = launchAnchor(attempt)
				}
				// A released task keeps its result (TaskResultAttempt), and the CI of that result
				// still settles (SettleProducerCI), so its pull request is read as the selected
				// attempt's is.
				if !selected && w.TaskResultAttempt(slot) != attempt {
					fix, _ := w.ciRepairRound(slot, attempt)
					if slot.ClosedAt != nil || fix == "" || subject.RepositoryID <= 0 || subject.PullID <= 0 {
						continue
					}
				}
				addSubject(subject, true)
				continue
			}
		}
		if !selected || slot.ClosedAt != nil {
			continue
		}
		launch := attempt.LatestLaunch()
		if launch != nil && !launch.Retired && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			p := launch.Placement
			addSubject(report.ResultPullRequest{Repository: p.Repository, Number: p.PullRequest,
				RepositoryID: p.RepositoryID, PullID: p.PullID}, false)
			reference := opening.PullRequest()
			if reference == nil && p.RepositoryID == 0 && p.PullID == 0 {
				reference = w.OpeningGitHubReference.PullRequest()
			}
			if reference != nil && reference.Number == p.PullRequest &&
				strings.EqualFold(reference.Repository, p.Repository) {
				addSubject(*reference, false)
			}
		}
	}
	for _, task := range w.Plan.Tasks {
		if task.Role == "merger" && task.Repository != "" && task.PullRequest > 0 {
			issueRepositories = append(issueRepositories, strings.ToLower(task.Repository))
			issueNumbers = append(issueNumbers, task.PullRequest)
		}
	}
	rows, err := q.Query(ctx, taskPullEvidenceQuery, w.Issue, repositories, numbers, issueRepositories, issueNumbers,
		repositoryIDs, pullIDs, reported)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		var facts taskPullState
		var readiness *taskPullWindowReadiness
		var conflictInvalidatedAt *time.Time
		var configured, baseCurrent, rulesRefCurrent, latestIdentity bool
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.BaseCommit, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.unownedJoin,
			&p.HeadRepository, &p.OriginalAuthor, &p.OriginalBranch, &facts.applicabilityBranch, &facts.applicabilityRepository,
			&facts.carriedReceipts, &facts.joinedReceipts, &facts.landedReceipts, &facts.keptReceipts, &facts.provedReceipts,
			&readiness, &conflictInvalidatedAt, &configured, &baseCurrent, &rulesRefCurrent, &latestIdentity,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.mergedAt, &facts.latest, &facts.namedObservationOnly); err != nil {
			return err
		}
		if facts.namedObservationOnly {
			w.addPull(p, facts)
			continue
		}
		sameReadinessSubject := facts.latest && configured && readiness != nil &&
			readiness.Head == p.Head && readiness.BaseRef == p.Base && !readiness.ReadAt.IsZero() &&
			facts.repositoryID > 0 && facts.pullRequestID > 0 &&
			readiness.RepositoryID == facts.repositoryID && readiness.PullID == facts.pullRequestID
		p.GitHubReadiness = readiness.forPull(p, configured, sameReadinessSubject, baseCurrent, rulesRefCurrent)
		facts.currentConflict = sameReadinessSubject && latestIdentity && baseCurrent &&
			(conflictInvalidatedAt == nil || readiness.ReadAt.After(*conflictInvalidatedAt)) && readiness.Conflict == "CONFLICTING"
		if sameReadinessSubject && rulesRefCurrent &&
			readiness.Rules != nil && readiness.Rules.Checks.Read {
			facts.reviewCheckPolicy = readiness
		}
		w.addPull(p, facts)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	return w.readOtherPullObservations(ctx, q)
}

// branchPullsQuery reads, for each place in $2 to $8 where a report's pull request can stand, the
// pull requests of the issue $1 there: on the task branch $6, or the pull request $7 that an earlier
// attempt of the task reported. The pull request is in the report's repository: GitHub's id $4 of it
// where the launch recorded one and the observation has one, so a renamed repository still matches
// and a reused name does not, else its name $3. Its head is the reported commit $5, or was it before
// a later push, while it is open or merged (rank 0). Where none is, a pull request whose head is the
// reported commit and that closed later than the report ($8) stands for it (rank 1), and else one of
// the task branch that closed later than the report (rank 2), as closing a pull request drops its
// former heads: a tester of the work then settles on the closure as it does for a named pull request.
// Its head is not known to be in another repository, and its attribution to the issue is complete.
// The newest observation comes first.
var branchPullsQuery = `
	select r.attempt, h.repo, h.number, coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
		case when h.state <> 'closed' then 0 when h.head_sha = r.head then 1 else 2 end as tier
	from unnest($2::text[], $3::text[], $4::bigint[], $5::text[], $6::text[], $7::int[], $8::timestamptz[])
		r(attempt, repo, repository_id, head, branch, number, reported_at)
	join pull_request_heads h on h.issue_key = $1
		and case when r.repository_id > 0 and coalesce(h.pull_repository_id, 0) > 0 then h.pull_repository_id = r.repository_id
			else lower(h.repo) = r.repo end
		and (r.number = 0 and h.head_ref = r.branch or r.number > 0 and h.number = r.number)` +
	store.PullRequestRepositoryProofJoins + `
	where h.attribution_complete
	  and (h.state in ('open', 'merged') and (h.head_sha = r.head or exists (
		select from pull_request_former_heads former
		where lower(former.repo) = lower(h.repo) and former.number = h.number and former.head_sha = r.head))
	    or h.state = 'closed' and h.closed_at > r.reported_at and (h.head_sha = r.head or r.number = 0))
	  and pull_request_head_in_repo(h.repo, h.number) and (` + store.PullRequestRepositoryProof + `) is not false
	order by r.attempt, h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C", h.number`

// bindBranchPulls gives each producing task's report among attempts that names no pull request,
// from a launch that names none, the pull request of the issue that the task's branch holds at the
// reported commit (BranchPull), where exactly one pull request does; where more than one does, none
// binds, and BranchPullChoices names them. ResultPullRequest then answers it, so the tester that
// attests the work and the work's merger read that pull request as they read a named one. Dispatch
// binds it each time it reads the workflow, so a pull request that it records after the report
// binds at the next read. The task's branch is the one the daemon gives the task
// (branchPullPlaces). A pull request of another task's branch at the same commit never binds: a
// revision-only tester still takes pull authority only from the work it attests.
func (w *TaskWorkflow) bindBranchPulls(ctx context.Context, q store.Queryer, attempts []*TaskAttempt) error {
	subjects := slices.DeleteFunc(slices.Clone(attempts), func(a *TaskAttempt) bool { return !w.branchPullSubject(a) })
	if len(subjects) == 0 {
		return nil
	}
	generations, err := w.planGenerations(ctx, q)
	if err != nil {
		return err
	}
	var ids, repositories, heads, branches []string
	var repositoryIDs []int64
	var numbers []int
	var reportedAt []*time.Time
	for _, a := range subjects {
		repository, repositoryID := w.branchPullRepository(a)
		if repository == "" {
			continue
		}
		taskBranches, taskPulls := w.branchPullPlaces(a, repository, generations)
		add := func(branch string, number int) {
			ids, repositories, repositoryIDs = append(ids, a.ID), append(repositories, strings.ToLower(repository)), append(repositoryIDs, repositoryID)
			heads, branches, numbers = append(heads, a.Report.Commit), append(branches, branch), append(numbers, number)
			reportedAt = append(reportedAt, a.Report.ReceivedAt)
		}
		for _, branch := range taskBranches {
			add(branch, 0)
		}
		for _, number := range taskPulls {
			add("", number)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, branchPullsQuery, w.Issue, ids, repositories, repositoryIDs, heads, branches, numbers, reportedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	// One pull request can have several observations, as under a former name of its repository:
	// the same GitHub ids, or the same name without other known ids, make them one. Only the pull
	// requests of the best rank that an attempt has count.
	found := make(map[string][]report.ResultPullRequest)
	best := make(map[string]int)
	for rows.Next() {
		var id string
		var pull report.ResultPullRequest
		var rank int
		if err := rows.Scan(&id, &pull.Repository, &pull.Number, &pull.RepositoryID, &pull.PullID, &rank); err != nil {
			return err
		}
		if kept, seen := best[id]; seen && rank > kept {
			continue
		} else if !seen || rank < kept {
			best[id], found[id] = rank, nil
		}
		if !slices.ContainsFunc(found[id], func(kept report.ResultPullRequest) bool {
			if kept.RepositoryID > 0 && kept.PullID > 0 && pull.RepositoryID > 0 && pull.PullID > 0 {
				return kept.RepositoryID == pull.RepositoryID && kept.PullID == pull.PullID
			}
			return kept.Number == pull.Number && strings.EqualFold(kept.Repository, pull.Repository)
		}) {
			found[id] = append(found[id], pull)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, pulls := range found {
		a := w.Attempt(id)
		if a == nil {
			continue
		}
		if len(pulls) > 1 {
			slices.SortFunc(pulls, func(x, y report.ResultPullRequest) int {
				return cmp.Or(cmp.Compare(strings.ToLower(x.Repository), strings.ToLower(y.Repository)), cmp.Compare(x.Number, y.Number))
			})
			if w.branchPullChoices == nil {
				w.branchPullChoices = make(map[string][]report.ResultPullRequest)
			}
			w.branchPullChoices[id] = pulls
			continue
		}
		pull := pulls[0]
		a.BranchPull = &pull
		if pull.RepositoryID > 0 && pull.PullID > 0 {
			// GitHub's ids of the pull request stand for the ids that a named report records, so
			// DeliveryPull finds its observations and a renamed repository keeps the binding. The
			// report recorded no pull request to check, so DeliveryPull checks that the name of
			// the pull request is not ambiguous (identityChecked).
			state := w.byAttempt[id]
			state.pullRepositoryID, state.pullRequestID, state.identityChecked = pull.RepositoryID, pull.PullID, false
			w.byAttempt[id] = state
		}
	}
	return nil
}

// rebindBranchPull binds a's pull request again after a's report changed in this read
// (bindBranchPulls): RecordTaskDecision calls it, so the rest of the write reads the pull request
// of the report it recorded.
func (w *TaskWorkflow) rebindBranchPull(ctx context.Context, q store.Queryer, a *TaskAttempt) error {
	delete(w.branchPullChoices, a.ID)
	if a.BranchPull != nil {
		a.BranchPull = nil
		state := w.byAttempt[a.ID]
		state.pullRepositoryID, state.pullRequestID, state.identityChecked = 0, 0, true
		w.byAttempt[a.ID] = state
	}
	return w.bindBranchPulls(ctx, q, []*TaskAttempt{a})
}

// BranchPullChoices names the pull requests that the branch of a's task holds at a's reported commit
// where more than one does, so none of them binds a's report (bindBranchPulls). The architect has to
// choose one; the notice of a waiting tester names them.
func (w *TaskWorkflow) BranchPullChoices(a *TaskAttempt) []report.ResultPullRequest {
	return w.branchPullChoices[a.ID]
}

// resultFromBranch reports whether a's result pull request (ResultPullRequest) is the one that
// Dispatch reads from a's task branch (bindBranchPulls): neither a's report nor the launch that
// filed it names a pull request, and the branch holds one at the reported commit.
func resultFromBranch(a *TaskAttempt) bool {
	if a.BranchPull == nil || a.Report == nil || a.Report.PullRequest != nil {
		return false
	}
	placement := reportPlacement(a)
	return placement == nil || placement.PullRequest <= 0
}

// branchPullSubject reports whether a pull request can bind a's report (bindBranchPulls): a producing
// task's report at an exact commit, where neither the report nor its launch names a pull request.
func (w *TaskWorkflow) branchPullSubject(a *TaskAttempt) bool {
	receipt := a.Report
	if receipt == nil || receipt.PullRequest != nil || !PlanTask(a.Definition).ProducesWork() ||
		!commitid.Valid(receipt.Commit) || commitid.Zero(receipt.Commit) {
		return false
	}
	placement := reportPlacement(a)
	return placement == nil || placement.PullRequest <= 0
}

// reportPlacement is the placement of the launch that filed a's report, as ResultPullRequest reads it.
func reportPlacement(a *TaskAttempt) *report.Placement {
	for _, launch := range slices.Backward(a.Launches) {
		if uint64(launch.Number) == a.Report.Launch && launch.Placement != nil {
			return launch.Placement
		}
	}
	return nil
}

// branchPullRepository names the repository of a's report: its launch's, else its task's, else the
// issue's, with GitHub's id of it where the launch recorded one.
func (w *TaskWorkflow) branchPullRepository(a *TaskAttempt) (string, int64) {
	var repository string
	var repositoryID int64
	if placement := reportPlacement(a); placement != nil {
		repository, repositoryID = placement.Repository, placement.RepositoryID
	}
	repository = cmp.Or(repository, a.Definition.Repository)
	if repository == "" && w.Repository != nil {
		repository = *w.Repository
	}
	return repository, repositoryID
}

// branchPullPlaces names where the pull request of a's report can stand, as the daemon chooses a
// task's branch (packages/daemon/internal/taskbranch.Choose) from what Dispatch holds. A branch of
// the issue (report.IsIssueBranch) that the reporting launch was placed on is the task's branch
// alone. Else it is the branch that the launches of the issue's tasks give a's task in its plan
// (report.TaskBranches): the first branch that the daemon named for a launch of the task
// (AttemptLaunch.Branch), or else, in the order the launches started, the one that the task's first
// launch got, which a rename, a later launch and a task added later do not move. A launch started
// when Dispatch confirmed it (ConfirmedAt), as an attempt can be taken long before its first launch;
// a launch with no time, confirmed before Dispatch kept one or brought by an import, came before each
// launch with one, in the order of the attempts. And a pull request that an earlier attempt of the
// task in its plan reported can hold the work, as the daemon places a later attempt on the newest one
// still open.
func (w *TaskWorkflow) branchPullPlaces(a *TaskAttempt, repository string, generations map[string]int64) (branches []string, pulls []int) {
	if placement := reportPlacement(a); placement != nil && report.IsIssueBranch(w.Issue, placement.PlaceKey) {
		return []string{placement.PlaceKey}, nil
	}
	type timedStart struct {
		start report.TaskBranchStart
		at    *time.Time
	}
	var timed []timedStart
	var earlier []*TaskAttempt
	before := true
	for i := range w.Attempts {
		other := &w.Attempts[i]
		if other.ID == a.ID {
			before = false
		} else if before && other.TaskKey == a.TaskKey && other.PlanID == a.PlanID {
			earlier = append(earlier, other)
		}
		for _, launch := range other.Launches {
			start := report.TaskBranchStart{TaskKey: other.TaskKey, Plan: other.PlanID, ID: cmp.Or(other.Definition.ID, other.Task),
				Generation: generations[other.PlanID], Produces: PlanTask(other.Definition).ProducesWork(), Branch: launch.Branch}
			if placement := launch.Placement; placement != nil {
				start.Place, start.PullRequest = placement.PlaceKey, placement.PullRequest > 0
			}
			timed = append(timed, timedStart{start, launch.ConfirmedAt})
		}
	}
	slices.SortStableFunc(timed, func(x, y timedStart) int {
		switch {
		case x.at == nil || y.at == nil:
			return cmp.Compare(timeKnown(x.at), timeKnown(y.at))
		default:
			return x.at.Compare(*y.at)
		}
	})
	starts := make([]report.TaskBranchStart, len(timed))
	for i, t := range timed {
		starts[i] = t.start
	}
	for _, attempt := range slices.Backward(earlier) {
		if r := attempt.Report; r != nil && r.PullRequest != nil && strings.EqualFold(r.PullRequest.Repository, repository) &&
			!slices.Contains(pulls, r.PullRequest.Number) {
			pulls = append(pulls, r.PullRequest.Number)
		}
	}
	branch, named := report.TaskBranches(w.Issue, starts)[report.TaskBranchOwner{TaskKey: a.TaskKey, Plan: a.PlanID}]
	if !named {
		branch = report.TaskBranch(w.Issue, cmp.Or(a.Definition.ID, a.Task), generations[a.PlanID])
	}
	return []string{branch}, pulls
}

// timeKnown is 1 for a time and 0 for none, so a launch with no time sorts first (branchPullPlaces).
func timeKnown(at *time.Time) int {
	if at == nil {
		return 0
	}
	return 1
}

// planGenerations reads the generation of each plan that an attempt of the issue belongs to.
func (w *TaskWorkflow) planGenerations(ctx context.Context, q store.Queryer) (map[string]int64, error) {
	var plans []string
	for i := range w.Attempts {
		if id := w.Attempts[i].PlanID; id != "" && !slices.Contains(plans, id) {
			plans = append(plans, id)
		}
	}
	generations := make(map[string]int64, len(plans))
	if len(plans) == 0 {
		return generations, nil
	}
	rows, err := q.Query(ctx, `
		select id, (attributes->>'`+AttributeGeneration+`')::bigint from workflow_nodes
		where kind = '`+KindPlan+`' and id = any($1) and attributes->>'`+AttributeGeneration+`' ~ '^[0-9]{1,18}$'`, plans)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var generation int64
		if err := rows.Scan(&id, &generation); err != nil {
			return nil, err
		}
		generations[id] = generation
	}
	return generations, rows.Err()
}

// readOtherPullObservations reads the issue's attributed occurrences of its pulls that
// readTaskPulls does not keep: a spelling of a pull's name without ids beside its latest one, or
// another name with the immutable IDs of an accepted report. namedDeliveryPull, DeliveryPull and
// PullRequestsForClose read them, so two spellings stay ambiguous and a renamed pull still delivers.
func (w *TaskWorkflow) readOtherPullObservations(ctx context.Context, q store.Queryer) error {
	var seenRepos, namedRepos, heldNames []string
	var seenNumbers, namedNumbers, heldNumbers []int
	var heldRepositories, heldPulls []int64
	hold := func(repository string, number int, repositoryID, pullID int64) {
		if repositoryID > 0 && pullID > 0 {
			heldNames, heldNumbers = append(heldNames, strings.ToLower(repository)), append(heldNumbers, number)
			heldRepositories, heldPulls = append(heldRepositories, repositoryID), append(heldPulls, pullID)
		}
	}
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		seenRepos, seenNumbers = append(seenRepos, pull.Repository), append(seenNumbers, pull.Number)
		namedRepos, namedNumbers = append(namedRepos, strings.ToLower(pull.Repository)), append(namedNumbers, pull.Number)
		facts := w.pullFacts(pull)
		hold(pull.Repository, pull.Number, facts.repositoryID, facts.pullRequestID)
	}
	for _, pull := range w.namedPullObservations {
		seenRepos, seenNumbers = append(seenRepos, pull.Repository), append(seenNumbers, pull.Number)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		state := w.byAttempt[attempt.ID]
		if reported := ResultPullRequest(attempt); reported != nil {
			namedRepos, namedNumbers = append(namedRepos, strings.ToLower(reported.Repository)), append(namedNumbers, reported.Number)
			if state.pullRepositoryID == 0 && state.pullRequestID == 0 {
				hold(reported.Repository, reported.Number, reported.RepositoryID, reported.PullID)
			} else {
				hold(reported.Repository, reported.Number, state.pullRepositoryID, state.pullRequestID)
			}
		} else {
			hold("", 0, state.pullRepositoryID, state.pullRequestID)
		}
	}
	if len(namedRepos) == 0 && len(heldRepositories) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, taskPullOtherObservationsQuery, w.Issue, seenRepos, seenNumbers,
		namedRepos, namedNumbers, heldRepositories, heldPulls, heldNames, heldNumbers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		var facts taskPullState
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.unownedJoin, &facts.joinedReceipts, &facts.landedReceipts,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.mergedAt); err != nil {
			return err
		}
		p.RepositoryID, p.PullID = facts.repositoryID, facts.pullRequestID
		// The query leaves out every current (repo, number), so this key names only this occurrence.
		if w.pullState == nil {
			w.pullState = make(map[taskPullID]taskPullState)
		}
		w.pullState[taskPullID{p.Repository, p.Number}] = facts
		w.otherPullObservations = append(w.otherPullObservations, p)
	}
	return rows.Err()
}

// readOpenPullsForClose includes open pulls attributed to the issue before any task names them.
// It also keeps current open pulls from task evidence, including ones with pending attribution.
func (w *TaskWorkflow) readOpenPullsForClose(ctx context.Context, q store.Queryer) error {
	var repositories []string
	var numbers []int
	for pull := range w.pullObservations() {
		if pull.State == "open" {
			repositories = append(repositories, pull.Repository)
			numbers = append(numbers, pull.Number)
		}
	}
	rows, err := q.Query(ctx, openPullsForCloseQuery, w.Issue, repositories, numbers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		pull := TaskPull{State: "open"}
		if err := rows.Scan(&pull.Repository, &pull.Number); err != nil {
			return err
		}
		w.closeOpenPulls = append(w.closeOpenPulls, pull)
	}
	return rows.Err()
}

// Choose the latest observation of each name before checking its owner or state. A current
// attributed merge can retire an open observation under another name only for the same GitHub pull.
const openPullsForCloseQuery = `
	with projected as (
		select * from unnest($2::text[], $3::integer[]) p(repo, number)
	), subjects as (
		select lower(repo) as repo, number from pull_request_heads
		where issue_key = $1 and attribution_complete
		union
		select lower(repo), number from projected
	), latest as (
		select h.*, (h.issue_key = $1 and h.attribution_complete) is true as attributed
		from subjects s cross join lateral (
			select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1
		) h
	)
	select h.repo, h.number from latest h
	where h.state = 'open'
	  and (h.attributed or exists (select from projected p where p.repo = h.repo and p.number = h.number))
	  and not exists (
		select from latest m
		where m.attributed and m.state = 'merged' and m.merge_commit_sha <> ''
		  and h.pull_repository_id > 0 and h.pull_request_id > 0
		  and m.pull_repository_id = h.pull_repository_id and m.pull_request_id = h.pull_request_id)
	order by h.repo, h.number`

//carry:part task_pull_readiness.go

const taskPullUnownedJoin = `proof.own and exists (
	select from pull_request_heads terminal
	where terminal.repo = j.repo and terminal.number = j.number and j.delivered_merge <> ''
	  and terminal.issue_key is null and terminal.attribution_complete
	  and terminal.pull_repository_id = h.pull_repository_id
	  and terminal.pull_request_id > 0 and terminal.pull_request_id <> h.pull_request_id
	  and not exists (
	      select from pull_request_heads observed
	      where observed.number = terminal.number and observed.pull_repository_id = terminal.pull_repository_id
	        and observed.pull_request_id = terminal.pull_request_id and observed.issue_key is not null))`

const taskPullApprovalHeldAtMerge = `h.state = 'merged' and exists (
	select from jsonb_to_recordset(c.joined_approvals)
	  as a(verification uuid[], confirmed_at timestamptz, ended_at timestamptz, observed_merge text)
	where joined_approval_holds_at(a.confirmed_at, a.ended_at, h.merged_at, a.observed_merge = h.merge_commit_sha)
	  and not exists (select from check_result_retractions retracted
	    where retracted.result_id = any(a.verification) and retracted.created_at < h.merged_at))`

func taskPullJoinedScopes(carried string) string {
	return carried + `.joined_scopes is not null and (h.state <> 'merged' or h.merged_at is null or exists (
	select from jsonb_to_recordset(` + carried + `.joined_approvals) as a(confirmed_at timestamptz)
	where a.confirmed_at < h.merged_at))`
}

// taskPullEvidenceQuery reads every stored observation of the issue's pulls. A subject's name
// reaches each spelling that carries GitHub's ids, and the latest spelling that carries none; GitHub's
// ids then reach the issue's attributed observations under another name (a rename). Each stored row
// is one observation; DeliveryPull and PullRequestsForClose decide which observations are one pull by
// their ids (pull_repository_id, pull_request_id).
var taskPullEvidenceQuery = `
	with requested as (
		select repo, number, min(nullif(repository_id, 0)) as repository_id, min(nullif(pull_id, 0)) as pull_id,
			count(distinct nullif(repository_id, 0)) > 1 or count(distinct nullif(pull_id, 0)) > 1 as conflicting,
			bool_or(reported) as reported
		from unnest($2::text[], $3::integer[], $6::bigint[], $7::bigint[], $8::boolean[]) r(repo, number, repository_id, pull_id, reported)
		group by repo, number
	), known_subjects as (
		select b.repo, b.number, b.original_author, b.original_branch, true as bound,
			coalesce(b.original_repository_id, r.repository_id) as repository_id,
			coalesce(b.original_pull_request_id, r.pull_id) as pull_id,
			coalesce(r.reported, false) as reported
		from workflow_task_pull_requests b left join requested r on r.repo = b.repo and r.number = b.number
		where b.issue_key = $1 and r.conflicting is not true
		  and (b.original_repository_id is null or r.repository_id is null or r.repository_id = b.original_repository_id)
		  and (b.original_pull_request_id is null or r.pull_id is null or r.pull_id = b.original_pull_request_id)
		union all
		select r.repo, r.number, null::text, null::text, false, r.repository_id, r.pull_id, r.reported
		from requested r
		where not r.conflicting
		  and not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
	), subjects as (
		select known_subjects.*, false as needs_issue from known_subjects
		union all
		select distinct r.repo, r.number, null::text, null::text, false, null::bigint, null::bigint, false, true
		from unnest($4::text[], $5::integer[]) r(repo, number)
		where not exists (select from requested s where s.repo = r.repo and s.number = r.number)
		  and not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
	)
	select distinct on (h.repo, h.number) h.repo, h.number,
	       case when s.bound and not proof.own and not observation.named_only then '' else h.head_sha end,
	       coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
	       case when (not s.bound or proof.own)
	                 and not h.base_sha_unordered
	                 and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at
	            then coalesce(h.base_sha, '') else '' end,
	       proof.own and coalesce(` + store.ProtectedPullRequestMerge + `, false),
	       coalesce(case when not observation.named_only and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.issue_key is distinct from h.issue_key
	                     then j.delivered_merge end, ''),
	       coalesce(case when not observation.named_only and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       ` + taskPullUnownedJoin + `,
	       case when proof.own then h.repo else '' end,
	       coalesce(s.original_author, ''), coalesce(s.original_branch, ''),
	       case when pull_request_head_in_repo(h.repo, h.number) then coalesce(h.head_ref, '') else '' end,
	       coalesce(h.read_via, h.repo),
	       array(select c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and proof.own and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (h.state = 'merged' and (not c.joined_withdrawn or c.landed_sha = h.merge_commit_sha)
	                 or h.state = 'open' and not c.joined_withdrawn and ` + store.RepositoryDefaultBranch + ` = h.base_ref and c.base_sha = ` + store.RecordedDefaultBranchTip + `
	                   and not exists (
	                     select from workflow_task_carried_heads pending
	                     where (pending.issue_key, pending.repository, pending.pull_request, pending.base_ref, pending.head_sha, pending.base_sha) =
	                           (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
	                       and not pending.joined_withdrawn and pending.joined_scopes is not null
	                       and pending.joined_approvals -> -1 ->> 'confirmed_at' is null))),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (` + taskPullJoinedScopes("c") + ` or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.carry_kept
	               and h.state = 'open' and c.base_sha = ` + store.RecordedDefaultBranchTip + `),
	       array(select distinct proved.receipt_id::text from workflow_task_carried_heads proved
	             where proved.issue_key = $1 and proved.repository = lower(h.repo) and proved.pull_request = h.number
	               and proof.own and h.state = 'merged' and proved.base_ref = h.base_ref and proved.head_sha = h.head_sha
	               and (not proved.joined_withdrawn or proved.landed_sha = h.merge_commit_sha)
	               and (proved.base_sha = h.merge_commit_sha or proved.landed_sha = h.merge_commit_sha or exists (
	                 select from workflow_task_carried_heads approved
	                 where (approved.issue_key, approved.repository, approved.pull_request, approved.base_ref, approved.head_sha, approved.base_sha) =
	                       (proved.issue_key, proved.repository, proved.pull_request, proved.base_ref, proved.head_sha, proved.base_sha)
	                   and ` + taskPullJoinedScopes("approved") + `))),
	       w.github_readiness, w.github_readiness_invalidated_at, watched.repo is not null,
	       coalesce(w.github_readiness->>'base' = workflow_task_readiness_base_tip(
	           h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), false),
	       coalesce(w.github_readiness#>>'{rules,ref}' =
	          workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref), false),
	       coalesce(case when w.github_readiness->>'conflict' = 'CONFLICTING' then
	           h.repo = (select p.repo from pull_request_heads p
	                     where p.number = h.number and p.pull_repository_id = h.pull_repository_id
	                       and p.pull_request_id = h.pull_request_id
	                     order by p.event_at desc nulls last, p.checked_at desc nulls last,
	                       ((p.state, p.head_sha, p.base_ref) is distinct from (h.state, h.head_sha, h.base_ref)) desc,
	                       p.repo collate "C" limit 1)
	       end, false),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end,
	       case when h.state = 'merged' then h.merged_at end,
	       h.repo = (select p.repo from pull_request_heads p where lower(p.repo) = lower(h.repo) and p.number = h.number
	                 order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1),
	       observation.named_only
	from subjects s cross join lateral (
		select p.* from pull_request_heads p
		where p.number = s.number and p.pull_repository_id = s.repository_id and p.pull_request_id = s.pull_id
		union all
		select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		  and (s.repository_id is null or s.pull_id is null)
		  and (s.repository_id is null or p.pull_repository_id = s.repository_id)
		  and (s.pull_id is null or p.pull_request_id = s.pull_id)
		  and p.pull_repository_id > 0 and p.pull_request_id > 0
		union all (
		select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		  and s.repository_id is null and s.pull_id is null
		  and not (coalesce(p.pull_repository_id, 0) > 0 and coalesce(p.pull_request_id, 0) > 0)
		order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1)
		union all
		select p.* from pull_request_heads p
		where p.issue_key = $1 and p.attribution_complete and p.pull_repository_id > 0 and p.pull_request_id > 0
		  and (s.repository_id is null or s.pull_id is null)
		  and (s.repository_id is null or p.pull_repository_id = s.repository_id)
		  and (s.pull_id is null or p.pull_request_id = s.pull_id)
		  and exists (select from pull_request_heads n where lower(n.repo) = s.repo and n.number = s.number
		              and n.pull_repository_id = p.pull_repository_id and n.pull_request_id = p.pull_request_id)
		union all (
			select p.* from pull_request_heads p
			where s.reported and lower(p.repo) = s.repo and p.number = s.number
			  and ((s.repository_id is not null and p.pull_repository_id is distinct from s.repository_id)
			    or (s.pull_id is not null and p.pull_request_id is distinct from s.pull_id))
			  and p.attribution_complete and (p.issue_key = $1 or p.issue_key is null)
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1)
	) h` + store.PullRequestRepositoryProofJoins + `
	cross join lateral (select
		(s.repository_id is not null and h.pull_repository_id is distinct from s.repository_id) or
		(s.pull_id is not null and h.pull_request_id is distinct from s.pull_id) as named_only
	) observation
	cross join lateral (select not observation.named_only and (` + store.PullRequestRepositoryProof + `) is true as own) proof
	left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)
	` + store.PullRequestMergeTargetJoin + `
	left join pull_request_window_facts w on w.repo = lower(h.repo) and w.number = h.number
	left join workflow_task_readiness_base_tips tip on tip.repo = lower(h.repo) and tip.base_ref = h.base_ref
	left join workflow_task_readiness_repositories watched on watched.repo = lower(h.repo)
	where (s.bound or h.attribution_complete and (h.issue_key = $1 or not s.needs_issue and h.issue_key is null))
	  and (lower(h.repo) = s.repo or h.attribution_complete and h.issue_key = $1)
	  and (observation.named_only or s.repository_id is null or s.pull_id is null or not (` + taskPullSupersededByIncomplete + `))
	order by h.repo, h.number, observation.named_only, (lower(h.repo) = s.repo and h.number = s.number) desc, s.bound desc`

// taskPullOtherObservationsQuery reads the issue's attributed pull occurrences other than the
// current ones ($2, $3) that share a lowercased name ($4, $5) or both immutable IDs ($6, $7). Only
// an occurrence whose repository is proven carries a delivering merge, its own or a joined one;
// its head and merge still count against a conflicting occurrence of the same pull.
var taskPullOtherObservationsQuery = `
	with held as (
		select * from unnest($6::bigint[], $7::bigint[], $8::text[], $9::integer[]) s(repository_id, pull_id, repo, number)
	)
	select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
	       proof.own and coalesce(` + store.ProtectedPullRequestMerge + `, false),
	       case when proof.own then coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref
	            and j.issue_key is distinct from h.issue_key then j.delivered_merge end, '') else '' end,
	       coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       ` + taskPullUnownedJoin + `,
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (` + taskPullJoinedScopes("c") + ` or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end,
	       case when h.state = 'merged' then h.merged_at end
	from pull_request_heads h` + store.PullRequestRepositoryProofJoins + `
	cross join lateral (
		select (` + store.PullRequestRepositoryProof + `) is true and not exists (
			select from held s where s.repository_id = h.pull_repository_id and s.pull_id = h.pull_request_id
			  and (` + taskPullSupersededByIncomplete + `)
		) as own
	) proof
	` + store.PullRequestDefaultBranchJoins + `
	` + store.PullRequestMergeTargetJoin + `
	where h.issue_key = $1 and h.attribution_complete
	  and not exists (select from unnest($2::text[], $3::integer[]) seen(repo, number)
	                  where seen.repo = h.repo and seen.number = h.number)
	  and (exists (select from unnest($4::text[], $5::integer[]) named(repo, number)
	               where named.repo = lower(h.repo) and named.number = h.number)
	    or exists (select from held s where s.repository_id = h.pull_repository_id and s.pull_id = h.pull_request_id))
	order by h.repo, h.number`

// HasJoinedApproval reports whether the pull request's joined delivery holds an approval for the
// receipt: a carried row of the receipt with joined scopes, also one the gate withdrew, or, once
// the pull request merged, an approval of the receipt that held at the merge (joined_approval_holds_at)
// and none of whose Verification results was retracted before the recorded merge time, also where
// the gate or a plan change ended it before Dispatch recorded the merge. Once the pull request
// merged at a known time, a carried row counts only where the gate confirmed an approval of it
// before that time. Dispatch can hear of a merge after the gate approved the pull request it still
// read as open; that approval did not hold at the merge, and no landing can verify it, so the join
// stands as one the gate never approved and the post-merge proof decides (UnheldJoinedInputs). A
// retraction in the merge's recorded interval (GitHub records a merge to the second) leaves the
// approval held: the order is not known, and landing refuses an approval with a result retracted
// before the interval's end, so the delivery stays owed. Such an approval makes the delivery owed
// (JoinedDeliveryOwed); it delivers only once the landing of the approval verifies the merge's tree
// and Verification. A nil pull request holds none.
func (w *TaskWorkflow) HasJoinedApproval(pull *TaskPull, receipt string) bool {
	return pull != nil && slices.Contains(w.pullFacts(pull).joinedReceipts, receipt)
}

// JoinedDeliveryOwed reports whether the receipt's joined delivery is approved
// on the protected pull request but has not landed.
func (w *TaskWorkflow) JoinedDeliveryOwed(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && pull.Protected && receipt != nil &&
		w.HasJoinedApproval(pull, receipt.ID) && !slices.Contains(w.pullFacts(pull).landedReceipts, receipt.ID)
}

//carry:part task_legacy_pulls.go
