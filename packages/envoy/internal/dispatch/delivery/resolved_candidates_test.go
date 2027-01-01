package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func resolvedCandidatesQuery() string {
	return `
		with recursive batch as (
			select pr.repo, pr.number, pr.url, pr.attribution_title_keys, pr.attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys, pr.attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys, pr.attribution_title_only_keys, pr.attribution_head_repo,
				pr.repo as held_name, null::text as kept_issue
			from unnest($1::text[], $2::int[]) as given(repo, number)
			join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			where pr.attribution_title_keys is not null
		), stored as (select null::text as key where false), ` + attributionRowTerms() + `
		select c.pr_repo, c.pr_number, c.key, i.project_key, coalesce(repo.owned, ''),
			coalesce(lower(repo.owned) = lower(c.pr_repo), false),
			` + refs.IssueRepoTooDeep + `,
			coalesce(c.rank in (` + declaredRanks + `), false) and ` + attributionProjectHeld("c.pr_repo", "c.pr_repo_id") + `
		from candidates c
			left join issues i on i.key = c.key
			` + refs.IssueRepoJoin + `
		order by c.pr_repo, c.pr_number, c.n, c.key collate "C"`
}

// ResolvedCandidate is one issue a stored pull request's sources name, as ResolvedCandidates
// answers it: the issue's key and its project ("" where no issue row holds the key); the
// repository the issue's own chain names (repo.owned of refs.IssueRepoTerms: itself or the
// nearest ancestor of its project that names one), as it is stored, "" where none does,
// so the issue resolves to its project's default repository; whether that repository is the pull
// request's, as attributionHeld compares them; whether the chain's walk ran out of depth,
// which every reader of a resolved repository refuses; and whether the candidate is an external
// link's, the head branch's or the title's single key that its project holds for the pull request
// whatever repository the issue resolves to (attributionProjectHeld), which holds it as OwnedHere
// does.
type ResolvedCandidate struct {
	Key, Project, Owned             string
	OwnedHere, TooDeep, ProjectHeld bool
}

// ResolvedCandidates reads through q, from the database alone, the ranked candidates of each of
// pulls whose attribution inputs are stored (resolvedCandidatesQuery), by pull request: every
// candidate the first of its sources that names an issue names, best first, with what its holding
// is made of (ResolvedCandidate). A pull request whose inputs name no issue has no candidate, and
// one whose inputs are not stored, or that no row holds, is not in the answer.
// AttributePullRequests picks an issue using the project's current default repository.
// ResolvedCandidates returns the information a caller needs to make the pick against a different
// set of project defaults, without rewriting stored attribution. A citation and a branch's or a
// mention's key are held before the first source is chosen, by the current defaults
// (attributionCitedHeld, attributionKeysHeld; a branch's and the title's single key by any repository
// id its project recorded too), so that pick is the caller's for the links and the
// trailers' keys alone. One statement, whatever the number of pull requests: one walk resolves
// every candidate's issue together, as the batch's does.
func (a *Attributor) ResolvedCandidates(ctx context.Context, q store.Queryer, pulls []PullRequestKey) (map[PullRequestKey][]ResolvedCandidate, error) {
	resolved := map[PullRequestKey][]ResolvedCandidate{}
	if len(pulls) == 0 {
		return resolved, nil
	}
	repos, numbers := make([]string, 0, len(pulls)), make([]int32, 0, len(pulls))
	named := make(map[PullRequestKey]bool, len(pulls))
	for _, pull := range pulls {
		if !named[pull] {
			named[pull] = true
			repos, numbers = append(repos, pull.Repo), append(numbers, int32(pull.Number))
		}
	}
	rows, err := q.Query(ctx, resolvedCandidatesQuery(), repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	defer rows.Close()
	for rows.Next() {
		var pull PullRequestKey
		var key, project *string
		var candidate ResolvedCandidate
		if err := rows.Scan(&pull.Repo, &pull.Number, &key, &project, &candidate.Owned, &candidate.OwnedHere, &candidate.TooDeep, &candidate.ProjectHeld); err != nil {
			return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
		}
		if key == nil {
			resolved[pull] = nil
			continue
		}
		candidate.Key = *key
		if project != nil {
			candidate.Project = *project
		}
		resolved[pull] = append(resolved[pull], candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	return resolved, nil
}
