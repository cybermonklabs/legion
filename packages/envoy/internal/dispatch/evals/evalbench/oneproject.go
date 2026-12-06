package evalbench

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The one-project fixture (Spec.OneProject) is the one the Evals tab's checks k22 and k24 read
// beside the base, main at the commit this head last merged from main (dispatch://INFRA-2918,
// T27, and the architect's ruling of comment 7465bc2b-36d2-436d-8910-110cc0e116d3). The base's delivery timeline and
// measures answer the whole deployment, and this head's project routes answer one project, so the
// two agree only where everything the base reads counts for one project: INFRA alone, one deploy
// repository, and every pull request, deploy and run in the base's population (an author of the
// population rule, a repository it does not exclude, every run in the deploy repository) and
// counting for INFRA by root R27 (a pull request through its issue, or naming none through its
// repository as INFRA's default; a run through the pull requests it ships, or shipping none
// through the deploy source that reads its repository). The pull requests are in two
// repositories, the deploy repository and one other, so the Repository facet has a value whose
// number differs from the unfiltered one.

// OneProjectRepos are the two repositories the one-project fixture's pull requests are in: the
// deploy repository, INFRA's default, and one other.
var OneProjectRepos = Repos[:2]

// oneProjectRepo is the repository the one-project fixture writes a pull request to, given chain,
// the repository its issue's chain names ("" where neither the issue nor an ancestor names one),
// and issue ("" for none). The attribution counts a pull request for its issue's project only
// where that issue's chain names the pull request's own repository, or names none and the pull
// request is in the project's default repository (delivery.ResolvedCandidate's Owned and
// OwnedHere, evals' attributionListOf): a candidate whose issue names another repository is
// passed over, as Dispatch's attribution passes it over before it writes an issue_key. So a pull
// request naming an issue goes where that issue's chain names, the second of Repos where it names
// the second (the issues of the third fold into it, planIssues), and the deploy repository, INFRA's
// default, otherwise; and one that names no issue goes to the deploy repository too, since it
// counts for the project whose default repository is its repository (root R27).
func oneProjectRepo(chain, issue string) string {
	if issue != "" && chain == Repos[1] {
		return Repos[1]
	}
	return Repos[0]
}

// oneProjectWindows are the windows CheckOneProject holds to merged pull requests of both
// repositories: the tab's presets that k22 and k24 read, each ending at the history's end.
var oneProjectWindows = []int{7, 28, 84}

// OneProjectChecks is what CheckOneProject read of a loaded one-project fixture: each count is
// one of its rules, and a rule holds where its count of rows breaking it is 0 (Failed).
type OneProjectChecks struct {
	// Projects is how many projects the database holds, and Infra whether INFRA is one of them
	// with the deploy repository as its default.
	Projects int64
	Infra    bool
	// PullRequests is how many pull requests it holds; OutsideRepos how many are in neither of
	// OneProjectRepos, OutsideAuthors how many an author outside the population rule wrote, and
	// NotCounting how many count for no project or for another: one naming no issue outside
	// INFRA's default repository, one naming an issue of no INFRA issue, and one whose issue's
	// chain names another repository than its own, or names none while it is outside INFRA's
	// default repository, which the attribution passes over (oneProjectRepo).
	PullRequests, OutsideRepos, OutsideAuthors, NotCounting int64
	// Runs is how many runs it holds; OutsideDeployRepo how many are in another repository,
	// DeploysOffMain how many deploy runs are not on main, which the base reads deploys from, and
	// ChecksOfNoPullRequest how many pull-request runs name no pull request of the fixture.
	Runs, OutsideDeployRepo, DeploysOffMain, ChecksOfNoPullRequest int64
	// Merged is, for each of oneProjectWindows, how many pull requests of each of OneProjectRepos
	// merged in it.
	Merged map[int]map[string]int64
}

// CheckOneProject reads the one-project fixture's rules off the database a load wrote, its
// history ending at now. It reads only the tables both heads hold.
func CheckOneProject(ctx context.Context, pool *store.Pool, now time.Time) (OneProjectChecks, error) {
	var checks OneProjectChecks
	if err := pool.QueryRow(ctx, `
		select (select count(*) from projects),
		       exists (select 1 from projects where key = $1 and default_repo = $2),
		       (select count(*) from delivery_pull_requests),
		       (select count(*) from delivery_pull_requests where repo <> all($3::text[])),
		       (select count(*) from delivery_pull_requests where author <> all($4::text[])),
		       (select count(*) from delivery_pull_requests p
		         where case when p.issue_key is null then p.repo <> $2
		                    else not exists (
		                      with recursive chain (repo, parent, depth) as (
		                        select i.repo, i.parent_key, 0 from issues i where i.key = p.issue_key and i.project_key = $1
		                        union all
		                        select a.repo, a.parent_key, c.depth + 1 from chain c
		                        join issues a on a.key = c.parent and a.project_key = $1
		                        where c.repo is null and c.depth < 32)
		                      select 1 from chain c
		                      where c.repo = p.repo or (c.repo is null and c.parent is null and p.repo = $2)) end),
		       (select count(*) from delivery_runs),
		       (select count(*) from delivery_runs where repo <> $2),
		       (select count(*) from delivery_runs where kind = $5 and head_branch <> 'main'),
		       (select count(*) from delivery_runs r
		         where r.kind = $6 and not exists (
		           select 1 from delivery_pull_requests p where p.repo = r.repo and p.number = r.pr_number))
	`, Project, Repos[0], OneProjectRepos, authors, string(delivery.DeliveryRunKindDeploy),
		string(delivery.DeliveryRunKindPRChecks)).Scan(&checks.Projects, &checks.Infra, &checks.PullRequests,
		&checks.OutsideRepos, &checks.OutsideAuthors, &checks.NotCounting, &checks.Runs, &checks.OutsideDeployRepo,
		&checks.DeploysOffMain, &checks.ChecksOfNoPullRequest); err != nil {
		return OneProjectChecks{}, fmt.Errorf("read the one-project fixture's rules: %w", err)
	}
	checks.Merged = map[int]map[string]int64{}
	end := now.UTC().Truncate(24 * time.Hour)
	for _, days := range oneProjectWindows {
		merged := map[string]int64{}
		for _, repo := range OneProjectRepos {
			var count int64
			if err := pool.QueryRow(ctx, `
				select count(*) from delivery_pull_requests where repo = $1 and merged_at >= $2 and merged_at < $3
			`, repo, end.AddDate(0, 0, -days), end).Scan(&count); err != nil {
				return OneProjectChecks{}, fmt.Errorf("count the pull requests of %s merged in the %d days before %s: %w", repo, days, end.Format(time.DateOnly), err)
			}
			merged[repo] = count
		}
		checks.Merged[days] = merged
	}
	return checks, nil
}

// Failed names each rule the fixture breaks, none where it holds them all.
func (c OneProjectChecks) Failed() []string {
	var failed []string
	if c.Projects != 1 || !c.Infra {
		failed = append(failed, fmt.Sprintf("the database holds %d projects, not %s alone with %s as its default repository", c.Projects, Project, Repos[0]))
	}
	broken := []struct {
		count int64
		rule  string
	}{
		{c.OutsideRepos, "pull requests outside " + fmt.Sprint(OneProjectRepos)},
		{c.OutsideAuthors, "pull requests by an author outside the population rule"},
		{c.NotCounting, "pull requests that count for no project or for another"},
		{c.OutsideDeployRepo, "runs outside the deploy repository " + Repos[0]},
		{c.DeploysOffMain, "deploy runs not on main"},
		{c.ChecksOfNoPullRequest, "pull-request runs of no pull request of the fixture"},
	}
	for _, one := range broken {
		if one.count > 0 {
			failed = append(failed, fmt.Sprintf("%d %s", one.count, one.rule))
		}
	}
	if c.PullRequests == 0 || c.Runs == 0 {
		failed = append(failed, fmt.Sprintf("the fixture holds %d pull requests and %d runs, so it examined nothing", c.PullRequests, c.Runs))
	}
	for _, days := range oneProjectWindows {
		for _, repo := range OneProjectRepos {
			if c.Merged[days][repo] == 0 {
				failed = append(failed, fmt.Sprintf("no pull request of %s merged in the %d-day window, so the Repository facet's %s reads the unfiltered number", repo, days, repo))
			}
		}
	}
	return failed
}

// Lines is the checks as the lines the generator prints, one a rule.
func (c OneProjectChecks) Lines() []string {
	lines := []string{
		fmt.Sprintf("projects=%d infra_with_default=%t", c.Projects, c.Infra),
		fmt.Sprintf("pull_requests=%d outside_repos=%d outside_authors=%d not_counting_for_%s=%d", c.PullRequests, c.OutsideRepos, c.OutsideAuthors, Project, c.NotCounting),
		fmt.Sprintf("runs=%d outside_deploy_repo=%d deploys_off_main=%d checks_of_no_pull_request=%d", c.Runs, c.OutsideDeployRepo, c.DeploysOffMain, c.ChecksOfNoPullRequest),
	}
	for _, days := range oneProjectWindows {
		line := fmt.Sprintf("window_days=%d", days)
		for _, repo := range OneProjectRepos {
			line += fmt.Sprintf(" merged[%s]=%d", repo, c.Merged[days][repo])
		}
		lines = append(lines, line)
	}
	return lines
}
