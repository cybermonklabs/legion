package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskPullHead holds the current recorded head and whether its repository was verified at that revision.
type TaskPullHead struct {
	Repository, Head, Branch, Issue, Author string
	State                                   string
	EventAt, FactsAt                        *time.Time
	InRepository                            *bool
	AttributionComplete, Ambiguous          bool
	LegacyOwnRepositoryObservation          bool
	// RepositoryID and PullRequestID are GitHub's ids of the pull request, 0 where none is stored.
	RepositoryID, PullRequestID int64
}

// Identified reports whether the head holds GitHub's ids of its pull request (R34).
func (h TaskPullHead) Identified() bool {
	return h.RepositoryID > 0 && h.PullRequestID > 0
}

// TaskPullBinding answers the issue and the task a pull request is bound to, and pgx.ErrNoRows where it has no binding.
func TaskPullBinding(ctx context.Context, q store.Queryer, repository string, number int) (issue, task string, err error) {
	err = q.QueryRow(ctx, `select issue_key, task_key from workflow_task_pull_requests where repo = $1 and number = $2`,
		repository, number).Scan(&issue, &task)
	return issue, task, err
}

func TaskBoundPullIdentity(ctx context.Context, q store.Queryer, issue, task, repository string, number int) (ReportPullIdentity, error) {
	var identity ReportPullIdentity
	err := q.QueryRow(ctx, `select coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3 and task_key = $4`,
		strings.ToLower(repository), number, issue, task).Scan(&identity.RepositoryID, &identity.PullID)
	return identity, err
}

// ReadTaskPullHead reads the original pull's current head and its repository evidence together.
func ReadTaskPullHead(ctx context.Context, q store.Queryer, repository string, number int) (TaskPullHead, error) {
	return scanTaskPullHead(q.QueryRow(ctx, taskPullHeadFields+`,
		exists (select from pull_request_heads other
			where lower(other.repo) = $1 and other.number = $2 and other.repo <> h.repo)`+taskPullHeadIdentityFields+`
		where lower(h.repo) = $1 and h.number = $2
		order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C" limit 1`,
		strings.ToLower(repository), number))
}

// ReadTaskPullHeadForPull uses immutable pull IDs when the binding records them.
func ReadTaskPullHeadForPull(ctx context.Context, q store.Queryer, pull report.ResultPullRequest) (TaskPullHead, error) {
	if pull.RepositoryID == 0 && pull.PullID == 0 {
		return ReadTaskPullHead(ctx, q, pull.Repository, pull.Number)
	}
	if pull.RepositoryID <= 0 || pull.PullID <= 0 {
		return TaskPullHead{}, nil
	}
	return readIdentifiedTaskPullHead(ctx, q, pull)
}

func readIdentifiedTaskPullHead(ctx context.Context, q store.Queryer, pull report.ResultPullRequest) (TaskPullHead, error) {
	return scanTaskPullHead(q.QueryRow(ctx, taskPullHeadFields+`, false`+taskPullHeadIdentityFields+`
		cross join (select $1::integer as number, $2::bigint as repository_id, $3::bigint as pull_id, $4::text as repo) s
		where h.number = s.number and h.pull_repository_id = s.repository_id and h.pull_request_id = s.pull_id
		  and not (`+taskPullSupersededByIncomplete+`)
		order by h.event_at desc nulls last,
			((`+store.PullRequestRepositoryProof+`) is false) desc,
			h.checked_at desc nulls last, h.repo collate "C" limit 1`,
		pull.Number, pull.RepositoryID, pull.PullID, strings.ToLower(pull.Repository)))
}

var taskPullSupersededByIncomplete = `exists (
	select from pull_request_heads n
	where lower(n.repo) = s.repo and n.number = s.number
	  and (` + commitReadMarked("n") + ` or (
	    (nullif(n.pull_repository_id, 0) is null or nullif(n.pull_request_id, 0) is null)
	    and (nullif(n.pull_repository_id, 0) is null or n.pull_repository_id = s.repository_id)
	    and (nullif(n.pull_request_id, 0) is null or n.pull_request_id = s.pull_id)
	  ))
	  and (coalesce(n.event_at, '-infinity'), coalesce(n.checked_at, '-infinity')) >
	      (coalesce(h.event_at, '-infinity'), coalesce(h.checked_at, '-infinity'))
)`

const taskPullHeadFields = `
		select h.repo, h.head_sha, h.head_ref, coalesce(h.issue_key, ''), h.event_at, h.facts_at, ` + store.PullRequestRepositoryProof + `,
		       coalesce(h.pull_request_author, ''), h.state, h.attribution_complete,
		       coalesce(lower(h.verified_head_repository) = lower(h.repo)
		         and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
		         and h.verified_repository_pull_repository_id is null and h.verified_repository_pull_request_id is null, false)`

var taskPullHeadIdentityFields = `,
		       case when ` + commitReadMarked("h") + ` then 0 else coalesce(h.pull_repository_id, 0) end,
		       case when ` + commitReadMarked("h") + ` then 0 else coalesce(h.pull_request_id, 0) end
		from pull_request_heads h` + store.PullRequestRepositoryProofJoins

func scanTaskPullHead(row pgx.Row) (TaskPullHead, error) {
	var current TaskPullHead
	err := row.Scan(&current.Repository, &current.Head, &current.Branch, &current.Issue,
		&current.EventAt, &current.FactsAt, &current.InRepository, &current.Author, &current.State, &current.AttributionComplete,
		&current.LegacyOwnRepositoryObservation, &current.Ambiguous,
		&current.RepositoryID, &current.PullRequestID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return current, err
}

// ReadOpeningGitHubReference reads the immutable opening subject and any later verification of that subject.
func ReadOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string, repository *string) (*model.OpeningGitHubReference, error) {
	reference, _, err := readOpeningGitHubReference(ctx, q, issue, repository)
	return reference, err
}

func readOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string, repository *string) (*model.OpeningGitHubReference, bool, error) {
	event := model.Event{Type: model.IssueCreated.Type()}
	var stored []byte
	err := q.QueryRow(ctx, `select id, payload, created_at from events where issue_key = $1 and type = $2 order by seq limit 1`, issue, event.Type).Scan(&event.ID, &stored, &event.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if event.Payload, err = model.DecodeEventPayload(event.Type, stored); err != nil {
		return nil, false, fmt.Errorf("decode event %d (%s) of issue %s: %w", event.ID, event.Type, issue, err)
	}
	opened, err := model.IssueCreated.Payload(event)
	if err != nil {
		return nil, false, err
	}
	reference := opened.OpeningGitHubReference
	if reference == nil {
		reference = nativeGitHubOpening(opened.ExternalLinks)
	}
	inIssueRepository := reference != nil && (repository != nil && strings.EqualFold(*repository, reference.Repository) ||
		opened.ResolvedRepo != nil && strings.EqualFold(*opened.ResolvedRepo, reference.Repository))
	if reference == nil || reference.Kind == "issue" || reference.RepositoryID != 0 || reference.PullID != 0 {
		return reference, inIssueRepository, nil
	}
	var verified model.OpeningGitHubReference
	err = q.QueryRow(ctx, `
		select payload->'opening_github_reference'
		from events where issue_key = $1 and type = 'issue.updated'
		  and payload->'opening_github_reference'->>'repository' = $2
		  and payload->'opening_github_reference'->>'number' = $3
		  and payload->'opening_github_reference'->>'kind' in ('issue', 'pull_request')
		order by (payload->'opening_github_reference' ? 'pull_id') desc, seq limit 1`,
		issue, reference.Repository, strconv.Itoa(reference.Number)).Scan(&verified)
	if err == nil {
		reference.Kind, reference.RepositoryID, reference.PullID = verified.Kind, verified.RepositoryID, verified.PullID
		return reference, inIssueRepository, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	if reference.Kind == "pull_request" || !inIssueRepository {
		return reference, inIssueRepository, nil
	}
	head, err := ReadTaskPullHead(ctx, q, reference.Repository, reference.Number)
	if err != nil {
		return nil, false, err
	}
	if head.InRepository != nil && *head.InRepository && commitid.Valid(head.Head) && head.Branch != "" &&
		(head.Issue == "" || head.Issue == issue) &&
		(opened.OpeningGitHubReference == nil || head.FactsAt != nil && head.FactsAt.After(event.CreatedAt)) {
		reference.Kind = "pull_request"
	}
	return reference, inIssueRepository, nil
}

func nativeGitHubOpening(links []model.ExternalLink) *model.OpeningGitHubReference {
	if len(links) != 1 || (links[0].Kind != "github_issue" && links[0].Kind != "github_pr") {
		return nil
	}
	kind, separator := "", "/issues/"
	if links[0].Kind == "github_pr" {
		kind, separator = "pull_request", "/pull/"
	}
	path, github := strings.CutPrefix(links[0].URL, "https://github.com/")
	repository, numberText, nativePath := strings.Cut(path, separator)
	if !github || !nativePath {
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(repository)
	number, numberErr := strconv.ParseUint(numberText, 10, 31)
	if err != nil || numberErr != nil || number == 0 {
		return nil
	}
	return &model.OpeningGitHubReference{Repository: refs.ExternalRepo(owner, name), Number: int(number), Kind: kind}
}

func (w *TaskWorkflow) taskOpeningReference() *model.OpeningGitHubReference {
	if !w.openingInIssueRepo {
		return nil
	}
	return w.OpeningGitHubReference
}

// TaskOpeningPull returns the issue's opening pull when the selected default plan checks that pull.
// It refuses an implicit check of a pull that belongs to neither of the issue's repositories.
func (w *TaskWorkflow) TaskOpeningPull(task PlanTask) (*report.ResultPullRequest, error) {
	check := task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "review" || task.Type == "reviewing"
	if w.OpeningGitHubReference == nil || task.Type == "production" || !check || !w.checkOnlyDefaultPlan() {
		return nil, nil
	}
	if reference := w.OpeningGitHubReference.PullRequest(); reference != nil {
		if task.PullRequest > 0 && task.PullRequest != reference.Number ||
			task.Repository != "" && !strings.EqualFold(task.Repository, reference.Repository) {
			return nil, nil
		}
		if w.taskOpeningReference() == nil {
			if task.Repository != "" || task.PullRequest > 0 {
				return nil, nil
			}
			return nil, ErrTaskStale
		}
		return reference, nil
	}
	if task.PullRequest == 0 && task.Repository == "" {
		if pull := w.OpeningTaskPull(); pull != nil {
			return &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}, nil
		}
	}
	return nil, nil
}

func (w *TaskWorkflow) checkOnlyDefaultPlan() bool {
	return w.Plan != nil && w.Plan.Source == "default" && !slices.ContainsFunc(w.Plan.Tasks, PlanTask.ProducesWork)
}

// OpeningTaskPull is the single assigned subject of a selected check-only opening-pull default.
func (w *TaskWorkflow) OpeningTaskPull() *TaskPull {
	opening := w.taskOpeningReference()
	if opening == nil || !w.checkOnlyDefaultPlan() {
		return nil
	}
	for _, task := range w.Plan.Tasks {
		if task.Checking() && task.PullRequest == opening.Number &&
			(task.Repository == "" || strings.EqualFold(task.Repository, opening.Repository)) {
			return w.Pull(opening.Repository, task.PullRequest)
		}
	}
	return nil
}

func (w *TaskWorkflow) readTaskPulls(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return w.readLegacyTaskPulls(ctx, q)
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
		if slot != nil && !slot.Cancelled && PlanTask(attempt.Definition).ProducesWork() {
			if pull := ResultPullRequest(attempt); pull != nil {
				subject := *pull
				state := w.byAttempt[attempt.ID]
				if state.pullRepositoryID != 0 && state.pullRequestID != 0 {
					subject.RepositoryID, subject.PullID = state.pullRepositoryID, state.pullRequestID
				} else if w.legacyReceipt(attempt) && subject.RepositoryID == 0 && subject.PullID == 0 {
					subject.RepositoryID, subject.PullID = launchAnchor(attempt)
				}
				if !selected {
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
	type taskPullRow struct {
		p                     TaskPull
		facts                 taskPullState
		readiness             *taskPullWindowReadiness
		conflictInvalidatedAt *time.Time
		rulesRef              string

		configured, baseCurrent, rulesRefCurrent, hand, latestIdentity bool
	}
	var read []taskPullRow
	for rows.Next() {
		var r taskPullRow
		p, facts := &r.p, &r.facts
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.BaseCommit, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.unownedJoin,
			&p.HeadRepository, &p.OriginalAuthor, &p.OriginalBranch, &facts.applicabilityBranch, &facts.applicabilityRepository,
			&facts.carriedReceipts, &facts.joinedReceipts, &facts.landedReceipts, &facts.keptReceipts, &facts.unprovedReceipts,
			&r.readiness, &r.conflictInvalidatedAt, &r.configured, &r.baseCurrent, &r.rulesRefCurrent, &r.hand, &r.rulesRef, &r.latestIdentity,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.latest, &facts.namedObservationOnly); err != nil {
			return err
		}
		read = append(read, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	hands := map[string]mergewindow.HandTopology{}
	for i := range read {
		r := &read[i]
		if r.facts.namedObservationOnly || !r.hand || r.rulesRef == "" {
			continue
		}
		repo := strings.ToLower(r.p.Repository)
		topology, ok := hands[repo]
		if !ok {
			if topology, err = mergewindow.ReadHandTopology(ctx, q, repo); err != nil {
				return err
			}
			hands[repo] = topology
		}
		want := topology.TrunkOf(mergewindow.PullRequest{Number: r.p.Number, BaseRef: r.p.Base, StackKnown: true})
		if want == "" {
			want = r.p.Base
		}
		r.rulesRefCurrent = r.rulesRef == want
	}
	for _, r := range read {
		p, facts, readiness := r.p, r.facts, r.readiness
		if facts.namedObservationOnly {
			w.addPull(p, facts)
			continue
		}
		sameReadinessSubject := facts.latest && r.configured && readiness != nil &&
			readiness.Head == p.Head && readiness.BaseRef == p.Base && !readiness.ReadAt.IsZero() &&
			facts.repositoryID > 0 && facts.pullRequestID > 0 &&
			readiness.RepositoryID == facts.repositoryID && readiness.PullID == facts.pullRequestID
		p.GitHubReadiness = readiness.forPull(p, r.configured, sameReadinessSubject, r.baseCurrent, r.rulesRefCurrent)
		facts.currentConflict = sameReadinessSubject && r.latestIdentity && r.baseCurrent &&
			(r.conflictInvalidatedAt == nil || readiness.ReadAt.After(*r.conflictInvalidatedAt)) && readiness.Conflict == "CONFLICTING"
		if sameReadinessSubject && r.rulesRefCurrent &&
			readiness.Rules != nil && readiness.Rules.Checks.Read {
			facts.reviewCheckPolicy = readiness
		}
		w.addPull(p, facts)
	}
	return w.readOtherPullObservations(ctx, q)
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
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt); err != nil {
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

type taskPullWindowReadiness struct {
	Head                string                `json:"head"`
	BaseRef             string                `json:"base_ref"`
	Review              string                `json:"review"`
	Conflict            string                `json:"conflict"`
	RepositoryID        int64                 `json:"repository_id"`
	PullID              int64                 `json:"pull_id"`
	ReadAt              time.Time             `json:"read_at"`
	NonCandidate        bool                  `json:"non_candidate"`
	HeadApprovals       int                   `json:"head_approvals"`
	AllApprovalsCurrent bool                  `json:"all_approvals_current"`
	OpenReviewRequests  *int                  `json:"open_review_requests"`
	Rules               *taskPullReviewPolicy `json:"rules"`
	HeadChecks          *struct {
		Commit   string          `json:"commit"`
		Contexts []taskPullCheck `json:"contexts"`
	} `json:"head_checks"`
}

type taskPullReviewPolicy struct {
	Required []string `json:"required"`
	Checks   struct {
		Read      bool
		CheckApps map[string][]int64
	} `json:"checks"`
	Reviews *struct {
		Approvals                                      int
		CodeOwners, LastPushApproval, ThreadResolution bool
		RequiredReviewers                              bool
	} `json:"reviews"`
}

type taskPullCheck struct {
	Name  string    `json:"name"`
	App   int64     `json:"app"`
	Run   int64     `json:"run"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (o *taskPullWindowReadiness) forPull(p TaskPull, configured, sameSubject, baseCurrent, policyCurrent bool) *report.GitHubReadiness {
	if !configured {
		return nil
	}
	if o == nil {
		return &report.GitHubReadiness{State: report.GitHubReadinessUnknown}
	}
	fact := &report.GitHubReadiness{Head: o.Head, State: report.GitHubReadinessUnknown}
	switch {
	case o.Head != p.Head || o.BaseRef != p.Base:
		fact.State = report.GitHubReadinessStale
	case sameSubject && (o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED" ||
		o.OpenReviewRequests != nil && *o.OpenReviewRequests > 0 || baseCurrent && o.Conflict == "CONFLICTING"):
		fact.State = report.GitHubReadinessNo
	case sameSubject && !o.NonCandidate && baseCurrent && policyCurrent && o.Conflict == "MERGEABLE" &&
		o.OpenReviewRequests != nil && *o.OpenReviewRequests == 0 && o.reviewPolicyMet() && o.requiredChecksEnded():
		fact.State = report.GitHubReadinessYes
	}
	return fact
}

func (o *taskPullWindowReadiness) reviewPolicyMet() bool {
	if o.Rules == nil || !o.Rules.Checks.Read || o.Rules.Reviews == nil {
		return false
	}
	reviews := o.Rules.Reviews
	if o.Review == "NONE" {
		return reviews.Approvals == 0 && !reviews.CodeOwners && !reviews.LastPushApproval &&
			!reviews.ThreadResolution && !reviews.RequiredReviewers
	}
	if (reviews.CodeOwners || reviews.RequiredReviewers || reviews.LastPushApproval) && !o.AllApprovalsCurrent {
		return false
	}
	return o.Review == "APPROVED" && o.HeadApprovals >= max(1, reviews.Approvals)
}

func (o *taskPullWindowReadiness) requiredChecksEnded() bool {
	return len(o.unfinishedRequiredChecks(nil)) == 0
}

func (o *taskPullWindowReadiness) unfinishedRequiredChecks(observed []taskPullCheck) []string {
	checks := observed
	if o.HeadChecks != nil && o.HeadChecks.Commit == o.Head {
		checks = append(slices.Clone(observed), o.HeadChecks.Contexts...)
	}
	var unfinished []string
	for _, name := range o.Rules.Required {
		if !checknames.DispatchWritten(name) && !requiredCheckEnded(name, o.Rules.Checks.CheckApps[name], checks) {
			unfinished = append(unfinished, name)
		}
	}
	return unfinished
}

func requiredCheckEnded(name string, pins []int64, checks []taskPullCheck) bool {
	type source struct {
		app    int64
		status bool
	}
	latest := make(map[source]taskPullCheck)
	for _, check := range checks {
		if check.Name != name || len(pins) != 0 && (check.Run == 0 || !slices.Contains(pins, check.App)) {
			continue
		}
		key := source{check.App, check.Run == 0}
		if prior, ok := latest[key]; !ok || check.Run > prior.Run || key.status && check.At.After(prior.At) {
			latest[key] = check
		}
	}
	if len(latest) < max(1, len(pins)) {
		return false
	}
	for _, check := range latest {
		switch check.State {
		case "COMPLETED", "SUCCESS", "FAILURE", "ERROR":
		default:
			return false
		}
	}
	return true
}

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
	                 or h.state = 'open' and not c.joined_withdrawn and ` + store.RepositoryDefaultBranch + ` = h.base_ref and c.base_sha = r.base_sha
	                   and not exists (
	                     select from workflow_task_carried_heads pending
	                     where (pending.issue_key, pending.repository, pending.pull_request, pending.base_ref, pending.head_sha, pending.base_sha) =
	                           (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
	                       and not pending.joined_withdrawn and pending.joined_scopes is not null
	                       and pending.joined_approvals -> -1 ->> 'confirmed_at' is null))),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (c.joined_scopes is not null or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.carry_kept
	               and h.state = 'open' and c.base_sha = r.base_sha),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and proof.own and h.state = 'merged' and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and not c.joined_withdrawn
	               and not exists (
	                 select from workflow_task_carried_heads proved
	                 where (proved.issue_key, proved.repository, proved.pull_request, proved.base_ref, proved.head_sha, proved.receipt_id) =
	                       (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id)
	                   and (not proved.joined_withdrawn or proved.landed_sha = h.merge_commit_sha)
	                   and (proved.base_sha = h.merge_commit_sha or proved.landed_sha = h.merge_commit_sha or exists (
	                     select from workflow_task_carried_heads approved
	                     where (approved.issue_key, approved.repository, approved.pull_request, approved.base_ref, approved.head_sha, approved.base_sha) =
	                           (proved.issue_key, proved.repository, proved.pull_request, proved.base_ref, proved.head_sha, proved.base_sha)
	                       and approved.joined_scopes is not null)))),
	       w.github_readiness, w.github_readiness_invalidated_at, watched.repo is not null,
	       coalesce(w.github_readiness->>'base' = workflow_task_readiness_base_tip(
	           h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), false),
	       coalesce(w.github_readiness#>>'{rules,ref}' =
	          workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref), false),
	       coalesce(h.state = 'open' and w.stack_head = h.head_sha and w.stack_base = h.base_ref
	          and w.stack_number is null and w.stack_base_ref is null and h.base_ref is distinct from r.default_branch, false),
	       coalesce(w.github_readiness#>>'{rules,ref}', ''),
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
	               and (c.joined_scopes is not null or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end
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
// the gate or a plan change ended it before Dispatch recorded the merge. A retraction in the merge's
// recorded interval (GitHub records a merge to the second) leaves the approval held: the order is
// not known, and landing refuses an approval with a result retracted before the interval's end, so
// the delivery stays owed. Such an approval makes the delivery owed (JoinedDeliveryOwed); it
// delivers only once the landing of the approval verifies the merge's tree and Verification. A nil
// pull request holds none.
func (w *TaskWorkflow) HasJoinedApproval(pull *TaskPull, receipt string) bool {
	return pull != nil && slices.Contains(w.pullFacts(pull).joinedReceipts, receipt)
}

// JoinedDeliveryOwed reports whether the receipt's joined delivery is approved
// on the protected pull request but has not landed.
func (w *TaskWorkflow) JoinedDeliveryOwed(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && pull.Protected && receipt != nil &&
		w.HasJoinedApproval(pull, receipt.ID) && !slices.Contains(w.pullFacts(pull).landedReceipts, receipt.ID)
}

func (w *TaskWorkflow) readLegacyTaskPulls(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		with subjects as (
			select distinct lower(repo) as repo, number
			from pull_request_heads where issue_key = $1 and attribution_complete
		)
		select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
		       coalesce(`+store.ProtectedPullRequestMerge+`, false),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.issue_key is distinct from h.issue_key
		                     then j.delivered_merge end, ''),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
		                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
		       (`+store.PullRequestRepositoryProof+`) is true,
		       array(select carried.receipt_id::text from workflow_task_carried_heads carried
		             where carried.issue_key = h.issue_key and carried.repository = lower(h.repo) and carried.pull_request = h.number
		               and carried.base_ref = h.base_ref and carried.head_sha = h.head_sha
		               and (h.state = 'merged' or h.state = 'open' and `+store.RepositoryDefaultBranch+` = h.base_ref and carried.base_sha = r.base_sha)),
		       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
		       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end
		from subjects s cross join lateral (
			select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1
		) h`+store.PullRequestRepositoryProofJoins+`
		left join merge_window_repositories r on r.repo = lower(h.repo)
		left join repository_default_branches b on b.repo = lower(h.repo)
		`+store.PullRequestMergeTargetJoin+`
		where h.issue_key = $1 and h.attribution_complete order by h.repo, h.number`, func(row pgx.Rows) error {
		var p TaskPull
		var facts taskPullState
		var confirmed bool
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &confirmed, &facts.carriedReceipts,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt); err != nil {
			return err
		}
		if w.Plan != nil {
			p.Protected = p.Protected && confirmed && commitid.Valid(p.Head) && !commitid.Zero(p.Head)
		}
		w.addPull(p, facts)
		return nil
	})
}

// UndeliveredPositionalMerges reports selected tasks with a pull but no merge
// at the head their current positional run passed.
func (w *TaskWorkflow) UndeliveredPositionalMerges() []string {
	if w.Plan == nil || w.Plan.TaskForm() {
		return nil
	}
	var missing []string
	for _, task := range w.Plan.Tasks {
		var roles []string
		for _, word := range task.Steps {
			for _, name := range JoinedSteps(word) {
				role, _, _ := strings.Cut(name, ":")
				roles = append(roles, role)
			}
		}
		var latest *StepRead
		for i := range w.positionalSteps {
			step := &w.positionalSteps[i]
			if step.Generation != w.Plan.Generation || step.Task != task.ID || step.Kind != StepKindStep ||
				!step.madeByDaemonSession() || step.Place < 1 || step.Place > len(roles) || step.Role != roles[step.Place-1] {
				continue
			}
			if latest != nil || step.PullRequest != nil {
				latest = step
			}
		}
		if latest == nil {
			continue
		}
		head, passed := AcceptedCommit(latest.Step)
		pull := latest.PullRequest
		if latest.MadeByDaemon() && passed && pull != nil {
			if merged := w.Pull(pull.Repo, pull.Number); merged != nil && merged.Protected && strings.EqualFold(merged.Head, head) {
				continue
			}
		}
		missing = append(missing, task.ID)
	}
	return missing
}

// LegacyMergedPull is the pull assigned before import. Head is empty until the merge is verified.
type LegacyMergedPull struct {
	Claim      string `json:"claim"`
	Launch     int64  `json:"launch"`
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
}

// ReadLegacyMergedPulls reads the assigned pulls of the session's still-current imported implementer launches.
func (w *TaskWorkflow) ReadLegacyMergedPulls(ctx context.Context, q store.Queryer, session string) ([]LegacyMergedPull, error) {
	var pulls []LegacyMergedPull
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch := a.LatestLaunch()
		if !a.Current || a.Definition.Role != "implementer" || launch == nil || launch.Retired ||
			launch.Session != session || launch.Agent == "" || launch.Placement == nil {
			continue
		}
		p := launch.Placement
		if p.PullRequest <= 0 || p.Repository == "" || p.PlaceKey == "" {
			continue
		}
		var imported bool
		var bound report.ResultPullRequest
		err := q.QueryRow(ctx, `select exists (
			select from workflow_task_imports i where i.issue_key = $1 and i.plan_id::text = $2
			and i.contents->'attempts' @> jsonb_build_array(jsonb_build_object(
				'id', $3::text, 'launches', jsonb_build_array(jsonb_build_object(
					'number', $4::bigint, 'session', $5::text, 'agent_key', $6::text, 'placement', $7::jsonb))))
		), coalesce(b.original_repository_id, 0), coalesce(b.original_pull_request_id, 0)
		from (select 1) request
		left join workflow_task_pull_requests b on b.repo = lower($8) and b.number = $9 and b.issue_key = $1`,
			w.Issue, a.PlanID, a.ID, launch.Number, session, launch.Agent, p, p.Repository, p.PullRequest).
			Scan(&imported, &bound.RepositoryID, &bound.PullID)
		if err != nil {
			return nil, err
		}
		if !imported {
			continue
		}
		assigned := LegacyMergedPull{Claim: launch.Agent, Launch: launch.Number, Repository: p.Repository,
			Number: p.PullRequest, Branch: p.PlaceKey}
		identity := report.ResultPullRequest{Repository: p.Repository, Number: p.PullRequest, RepositoryID: p.RepositoryID, PullID: p.PullID}
		opening := w.OpeningGitHubReference.PullRequest()
		if !mergeTaskPullIdentity(&identity, bound) ||
			opening != nil && opening.Number == p.PullRequest && strings.EqualFold(opening.Repository, p.Repository) &&
				!mergeTaskPullIdentity(&identity, *opening) {
			pulls = append(pulls, assigned)
			continue
		}
		var pull TaskPullHead
		if identity.RepositoryID > 0 && identity.PullID > 0 {
			pull, err = readIdentifiedTaskPullHead(ctx, q, identity)
		} else {
			pull, err = ReadTaskPullHead(ctx, q, p.Repository, p.PullRequest)
		}
		if err != nil {
			return nil, err
		}
		identityMatches := identity.MatchesIdentity(pull.RepositoryID, pull.PullRequestID)
		if pull.Issue == w.Issue && pull.Branch == p.PlaceKey && pull.State == "merged" &&
			pull.AttributionComplete && !pull.Ambiguous && pull.InRepository != nil && *pull.InRepository &&
			identityMatches &&
			commitid.Valid(pull.Head) {
			assigned.Head = pull.Head
		}
		pulls = append(pulls, assigned)
	}
	return pulls, nil
}

func mergeTaskPullIdentity(pull *report.ResultPullRequest, known report.ResultPullRequest) bool {
	if known.RepositoryID != 0 && pull.RepositoryID != 0 && known.RepositoryID != pull.RepositoryID ||
		known.PullID != 0 && pull.PullID != 0 && known.PullID != pull.PullID {
		return false
	}
	if pull.RepositoryID == 0 {
		pull.RepositoryID = known.RepositoryID
	}
	if pull.PullID == 0 {
		pull.PullID = known.PullID
	}
	return true
}
