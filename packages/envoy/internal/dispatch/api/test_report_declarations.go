package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/testreport"
)

func testReportBranchScope(doc checkapply.Doc, block, repo string) func(string) bool {
	return func(branch string) bool {
		return slices.Contains(checkapply.ChecksForPR(doc, repo, branch), block)
	}
}

type testReportHeadKey struct {
	repo    string
	rowRepo string
	number  int
	commit  string
}

func reportHeadKey(head delivery.AttributedHead) testReportHeadKey {
	return testReportHeadKey{strings.ToLower(head.Repo), strings.ToLower(head.RowRepo()), head.Number, head.HeadSHA}
}

type testReportCandidate struct {
	head               testReportHeadKey
	repo, commit, kind string
	repositoryID       int64
	repositoryOwnerID  int64
	run                int64
	attempt            int
	headIndex          int
	former, headOpen   bool
	observed           time.Time
	mergeRank          int
}

func (c testReportCandidate) basis() testreport.Basis {
	switch c.kind {
	case "main":
		return testreport.MainAt(c.repo, c.commit)
	case "group":
		return testreport.Staging(c.repo, c.commit, c.run, c.attempt)
	default:
		return testreport.PullRequestHead(c.repo, c.commit)
	}
}

type testReportHeads []testReportCandidate

// Load candidates only for attributed pull requests, including those known to this read but not stored.
// Report receipt time cannot put an older push ahead of a newer one.
// Keep staging attempts separate because a newer attempt may be outside the report basis.
func loadTestReportHeads(ctx context.Context, q queryer, heads []delivery.AttributedHead, issue, project string) (testReportHeads, error) {
	if len(heads) == 0 {
		return nil, nil
	}
	repos := make([]string, len(heads))
	rowRepos := make([]string, len(heads))
	numbers := make([]int, len(heads))
	commits := make([]string, len(heads))
	open := make([]bool, len(heads))
	for i, head := range heads {
		repos[i], numbers[i], commits[i], open[i] = strings.ToLower(head.Repo), head.Number, head.HeadSHA, head.Open
		rowRepos[i] = strings.ToLower(head.RowRepo())
	}
	rows, err := q.Query(ctx, `
		with issue_default as (
			select pin.repo, pin.repo_id, pin.owner_id
			from issues i
			join projects p on p.key = i.project_key
			join project_default_repo_ids pin on pin.project = p.key and pin.repo = lower(p.default_repo)
			where i.key = $6
		), pulls as (
			select p.*, check_states_repo_spellings(p.row_repo) as row_spellings,
				coalesce(d.repo_id, 0) as repository_id, coalesce(d.owner_id, 0) as repository_owner_id
			from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $7::text[]) with ordinality
			  as p(repo, number, head, open, row_repo, idx)
			left join issue_default d on d.repo = p.repo
			where exists (
				select from test_reports r where lower(r.repository) = p.repo and ($5::text = '' or r.project = $5)
			)
		), candidates as (
			select p.idx, p.head as commit, 'pull_request' as kind, null::bigint as run, false as former, null::timestamptz as observed
			from pulls p
			union all
			select p.idx, f.head_sha, 'pull_request', null, true, f.event_at
			from pulls p join pull_request_former_heads f on lower(f.repo) = any(p.row_spellings) and f.number = p.number
			cross join lateral (
				select max(greatest(h.closed_at, h.opened_at)) as cutoff
				from pull_request_heads h where lower(h.repo) = any(p.row_spellings) and h.number = p.number
			) lifetime
			where p.open and (lifetime.cutoff is null or f.event_at > lifetime.cutoff)
			union all
			select p.idx, h.merge_commit_sha, 'main', null, false, h.merged_at
			from pulls p join pull_request_heads h on lower(h.repo) = any(p.row_spellings) and h.number = p.number
			where not p.open and h.state = 'merged' and h.head_sha = p.head and h.merge_commit_sha <> ''
				and `+delivery.HeadWinsItsSpellings+`
			union all
			select p.idx, st.sha, 'group', push.run, false, push.intended_at
			from pulls p
			join merge_bot_stagings st on lower(st.repo) = any(p.row_spellings)
				and st.members @> jsonb_build_array(jsonb_build_object('number', p.number, 'head', p.head))
			join merge_bot_staging_pushes push on push.repo = st.repo and push.staging = st.id
			where st.sha is not null and push.run is not null and push.sent_at is not null
		)
		select distinct c.idx, c.commit, c.kind, coalesce(c.run, 0),
			case when c.kind = 'group' then r.run_attempt else 0 end, c.former, c.observed, p.repository_id, p.repository_owner_id
		from candidates c join pulls p on p.idx = c.idx
		join test_reports r on lower(r.repository) = p.repo and r.commit_sha = c.commit
			and r.run_kind = c.kind and (c.run is null or c.run = r.run_id)
			and ($5 = '' or r.project = $5)
		left join project_default_repo_ids issuer on issuer.project = r.project and issuer.repo = p.repo and p.repository_id = 0
		where (r.repository_id, r.repository_owner_id) = (
			coalesce(nullif(p.repository_id, 0), issuer.repo_id, r.repository_id),
			coalesce(nullif(p.repository_owner_id, 0), issuer.owner_id, r.repository_owner_id)
		)`, repos, numbers, commits, open, project, issue, rowRepos)
	if err != nil {
		return nil, fmt.Errorf("read test report candidates: %w", err)
	}
	defer rows.Close()
	var candidates testReportHeads
	formerObserved := make([]time.Time, len(heads))
	for rows.Next() {
		var candidate testReportCandidate
		var idx int64
		var observed *time.Time
		if err := rows.Scan(&idx, &candidate.commit, &candidate.kind, &candidate.run, &candidate.attempt,
			&candidate.former, &observed, &candidate.repositoryID, &candidate.repositoryOwnerID); err != nil {
			return nil, fmt.Errorf("read test report candidate: %w", err)
		}
		head := heads[idx-1]
		candidate.head, candidate.repo, candidate.mergeRank = reportHeadKey(head), head.Repo, head.MergeRank
		candidate.headOpen = head.Open
		if observed == nil && !candidate.former {
			observed = head.EventAt
			if observed == nil {
				observed = head.CheckedAt
			}
		}
		if observed != nil {
			candidate.observed = *observed
		}
		if candidate.former && candidate.observed.After(formerObserved[idx-1]) {
			formerObserved[idx-1] = candidate.observed
		}
		candidate.headIndex = int(idx - 1)
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read test report candidates: %w", err)
	}
	for i := range candidates {
		c := &candidates[i]
		if newestFormer := formerObserved[c.headIndex]; c.kind == "pull_request" && !c.former && c.observed.Before(newestFormer) {
			c.observed = newestFormer
		}
	}
	slices.SortFunc(candidates, compareTestReportCandidates)
	return candidates, nil
}

func compareTestReportCandidates(a, b testReportCandidate) int {
	if a.kind != b.kind {
		if a.kind == "main" || b.kind == "pull_request" {
			return -1
		}
		return 1
	}
	if a.kind == "main" && a.mergeRank != b.mergeRank {
		return cmp.Compare(a.mergeRank, b.mergeRank)
	}
	if byTime := b.observed.Compare(a.observed); byTime != 0 {
		return byTime
	}
	if a.former != b.former {
		if a.former {
			return 1
		}
		return -1
	}
	if byRepo := cmp.Compare(a.head.repo, b.head.repo); byRepo != 0 {
		return byRepo
	}
	if byPull := cmp.Compare(b.head.number, a.head.number); byPull != 0 {
		return byPull
	}
	if byRun := cmp.Compare(b.run, a.run); byRun != 0 {
		return byRun
	}
	if byAttempt := cmp.Compare(b.attempt, a.attempt); byAttempt != 0 {
		return byAttempt
	}
	return cmp.Compare(a.commit, b.commit)
}

func testReportProject(ctx context.Context, q queryer, issue string) (string, error) {
	project, private, err := issueProject(ctx, q, issue)
	if err != nil || !private {
		return "", err
	}
	return project, nil
}

func testReportHeadsForIssue(ctx context.Context, q queryer, issue string, heads []delivery.AttributedHead) (testReportHeads, string, error) {
	if len(heads) == 0 {
		return nil, "", nil
	}
	project, err := testReportProject(ctx, q, issue)
	if err != nil {
		return nil, "", err
	}
	candidates, err := loadTestReportHeads(ctx, q, heads, issue, project)
	return candidates, project, err
}

// The predicate limits candidate heads, not whether the accepted list needs to mention a check.
func (candidates testReportHeads) declarations(ctx context.Context, q queryer, issue, project string, eligible func(testReportCandidate) bool, branchScope func(string) func(string) bool) (testReportCandidate, map[string][]string, error) {
	for _, candidate := range candidates {
		if eligible != nil && !eligible(candidate) {
			continue
		}
		basis := candidate.basis().WithProject(project).
			WithRepositoryIdentity(candidate.repositoryID, candidate.repositoryOwnerID)
		if branchScope != nil {
			basis = basis.WithBranchScope(branchScope(candidate.repo))
		}
		declared, err := testreport.SelectDeclarations(ctx, q, issue, []testreport.Basis{basis})
		if err != nil || declared != nil {
			return candidate, declared, err
		}
	}
	return testReportCandidate{}, nil, nil
}
