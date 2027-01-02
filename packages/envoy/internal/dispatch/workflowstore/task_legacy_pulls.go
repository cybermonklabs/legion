package workflowstore

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.repositoryConfirmed, &facts.carriedReceipts,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt); err != nil {
			return err
		}
		if w.Plan != nil {
			p.Protected = p.Protected && facts.repositoryConfirmed && commitid.Valid(p.Head) && !commitid.Zero(p.Head)
		}
		w.addPull(p, facts)
		return nil
	})
}

type UnplannedDelivery struct {
	Repository, Branch, Merge, Finalization      string
	PullRequest                                  int
	RepositoryID, PullID, SourceRepoID, SourceID int64
}

// UnplannedCloseDelivery verifies the current attribution and finalization without a task receipt.
func (w *TaskWorkflow) UnplannedCloseDelivery(ctx context.Context, q store.Queryer, pull *TaskPull) (*UnplannedDelivery, error) {
	facts := w.pullFacts(pull)
	if pull.State != "merged" || !facts.repositoryConfirmed || facts.repositoryID <= 0 || facts.pullRequestID <= 0 ||
		!commitid.Valid(pull.Head) || commitid.Zero(pull.Head) || w.DeliveryMerge(pull) == "" {
		return nil, nil
	}
	reader := dependencyResultsReader{q: q}
	delivery, err := reader.protectedPullFinalization(ctx, w, pull)
	if err != nil || delivery == nil {
		return nil, err
	}
	return &UnplannedDelivery{
		Repository: delivery.result.Repository, Branch: delivery.base, Merge: delivery.result.Revision,
		Finalization: delivery.result.Evidence, PullRequest: delivery.pull,
		RepositoryID: delivery.repositoryID, PullID: delivery.pullID,
		SourceRepoID: facts.repositoryID, SourceID: facts.pullRequestID,
	}, nil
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
