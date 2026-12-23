package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestURLPattern is a pull request's own URL as an issue's external link names it,
// https://github.com/<owner>/<repo>/pull/<n>, with the owner and the name held to GitHub's
// patterns (GitHubOwnerPattern, GitHubNamePattern) and the number to nine digits, so the cast of
// a number a person typed cannot fail. PostgreSQL's and Go's regular expressions read its text
// alike, so a statement matches it in SQL and Go matches it from the same text. The scheme and
// host match without case. A name of `.` or `..` matches it and is no repository; each reader
// refuses those two names.
const PullRequestURLPattern = `^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/(` + GitHubOwnerPattern + `)/(` + GitHubNamePattern + `)/pull/([1-9][0-9]{0,8})$`

// projectRepositoriesQueryOver is the read of every issue of one project, of every status, with
// the pull requests of those issues, over repo, a term that answers each issue's nearest
// repository and whether its walk ran out of depth in issueRepoAnswer's columns (key, owned,
// too_deep): each row a key, a repository in lower case (null where an issue resolves to none) and
// whether the issue's walk ran out of depth. The first arm is each issue and the repository it
// resolves to, by IssueRepoResolved and IssueRepoTooDeep; the others name no issue, and are each
// pull request a stored row attributes to an issue of the project, of any state
// (pull_request_heads, every one Dispatch has seen, but a pull request of a fork's parent read
// through the fork, read_via, whose repository the App is installed on nowhere and the project does
// not own; and delivery_pull_requests, the merged ones), and each one an issue of the project links
// (PullRequestURLPattern). An issue's key is answered only where its walk ran out of depth, so
// `union` answers each repository once.
//
// The project's keys are read once, from issues_project_keys alone (subjects), and every other
// table only at those keys: each by a scan of its covering index whose condition is `= any` of the
// keys in one array (projectIssueKeys), issue_resolved through issue_resolved_repo,
// pull_request_heads through pull_request_heads_issue_repo, delivery_pull_requests through
// delivery_pull_requests_issue_repo and issue_external_links through its primary key. Each is
// index-only but pull_request_heads', which reads each of its rows for read_via, a column its
// index does not hold. PostgreSQL sorts such an array by the index's order and walks the index
// from leaf to leaf through it, descending again only past a gap, so a scan reads the entries of
// the project's issues and not one descent for each issue, and its pages follow the project's
// rows, not the tables' sizes. A join of a table to the project's keys can instead probe the table
// once for each issue, as each page of a probe costs the planner little once it counts the page
// cached: on the corpus of production's counts, with 10,000 head rows, 8,000 merged pull requests
// and 12,000 links written over it, a statement that joins issues to each table and walks each
// chain from issues, probing issues' index for each issue it walked and each row it joined,
// touched 24,006 pages for the largest project. The project's row, whose default every issue of
// the read falls back to, is read once (project_default).
//
// A link's URL is matched once, by `~`, which computes no submatch, and its owner and name are its
// fourth and fifth `/`-separated parts, as its match to PullRequestURLPattern makes them.
// regexp_match computes the pattern's submatches, some 65 µs a link, and the planner pulls a
// lateral term up into each use of its answer, so a statement that takes the parts from a lateral
// regexp_match evaluates it up to four times a link: on that corpus that took 1.1 to 1.7 s for the
// largest project's 5,171 links, most of the read's time, and this form 0.13 s.
func projectRepositoriesQueryOver(repo string) string {
	return `
	with recursive subjects as materialized (
		select i.key, i.project_key from issues i where i.project_key = $1
	),
	project_default as materialized (
		select p.default_repo from projects p where p.key = $1
	),
	` + repo + `
	select case when ` + IssueRepoTooDeep + ` then i.key else '' end, lower(` + IssueRepoResolved + `), ` + IssueRepoTooDeep + `
	from subjects i
		left join repo on repo.key = i.key
		left join project_default repo_default on true
	union
	select '', lower(h.repo), false
	from pull_request_heads h
	where h.issue_key = any(` + projectIssueKeys + `) and h.issue_key is not null and h.read_via is null
	union
	select '', lower(d.repo), false
	from delivery_pull_requests d
	where d.issue_key = any(` + projectIssueKeys + `) and d.issue_key is not null
	union
	select '', lower(split_part(l.url, '/', 4) || '/' || split_part(l.url, '/', 5)), false
	from issue_external_links l
	where l.issue_key = any(` + projectIssueKeys + `) and l.url ~ '` + PullRequestURLPattern + `'
		and split_part(l.url, '/', 5) not in ('.', '..')`
}

// projectIssueKeys is the keys of the project's issues as one array, empty for a project with
// none, which `= any` then matches nothing against. It is an array constructor, not a scalar
// subquery: `= any` of a subquery compares with each row the subquery answers.
const projectIssueKeys = `array(select s.key from subjects s)`

// projectRepositoriesStoredQuery takes each issue's walk from its row of issue_resolved, which
// the walk's rule wrote (issue_resolved_recompute keeps a row's repo and repo_too_deep to
// IssueRepoTerms' owned and too_deep), read at the project's keys; projectRepositoriesWalkQuery
// walks each issue's chain (IssueRepoTerms).
var (
	projectRepositoriesStoredQuery = projectRepositoriesQueryOver(`repo as materialized (
		select r.issue_key as key, r.repo as owned, r.repo_too_deep as too_deep
		from issue_resolved r
		where r.issue_key = any(` + projectIssueKeys + `)
	)`)
	projectRepositoriesWalkQuery = projectRepositoriesQueryOver(IssueRepoTerms)
)

// The bound of the read (ProjectRepositories), the one long statement of its route's read-only
// transaction, which reads the project's row by its key before it: ProjectRepositoriesBound is its
// statement_timeout, which PostgreSQL ends it at (SQLSTATE 57014), and projectRepositoriesDeadline
// the client's deadline, past it, so PostgreSQL's answer comes first, and far enough short of 5 s
// that the route's begin and its read of the project's row fit beside it in the 5 s every
// transaction of the server keeps. The stored read's pages follow the project's own rows, not the
// tables' sizes: on that corpus it touched 254 pages for the largest project, 7,621 issues with
// some 12,000 pull request and link rows (0.17 s at 0.687 ms a page), under either plan, and 14 or
// 15 for a project of a single issue, so a project ten times the largest would read about 2,500
// (1.7 s); the statement that probes touched 24,006 for the largest (16.5 s). The bound ends a read
// that runs past it, the walk on a database whose fill of issue_resolved has not finished among
// them, and the route answers 500; the broker reads the list again on its next call, and finds in
// memory the pages the ended read read. projectRepositoriesTransactionBound is the
// transaction_timeout of the route's whole transaction, which ends it whatever holds it, a
// statement or its client stalled between two, within the 5 s.
const (
	ProjectRepositoriesBound            = 3500 * time.Millisecond
	projectRepositoriesDeadline         = 4500 * time.Millisecond
	projectRepositoriesTransactionBound = 4500 * time.Millisecond
)

// ProjectRepositoriesBegin is the BEGIN of the read's route transaction (pgx.TxOptions.BeginQuery):
// REPEATABLE READ and READ ONLY, with projectRepositoriesTransactionBound its transaction_timeout
// and ProjectRepositoriesBound the statement_timeout of each of its statements, in the one message
// pgx sends for a statement with no argument. So the bounds are in force before the transaction
// reads the project's row, which, and the read after it, PostgreSQL parses waiting for the lock of
// each table it names: on a connection that has not prepared a statement, pgx sends its parse in a
// round trip before the one that runs it, and under REPEATABLE READ that parse fixes the
// transaction's snapshot, held from then on across each client round trip. transaction_timeout is
// set to 0 first: PostgreSQL leaves running the timer a session default armed at the begin when a
// positive value replaces it, and arms one anew only from 0.
var ProjectRepositoriesBegin = strings.Join([]string{
	"begin isolation level repeatable read read only",
	"set local transaction_timeout = 0",
	"set local transaction_timeout = " + strconv.FormatInt(projectRepositoriesTransactionBound.Milliseconds(), 10),
	store.StatementTimeoutSetting(ProjectRepositoriesBound),
}, "; ")

// ProjectRepositories is every repository an issue of project resolves to, read through q by the
// rule IssueRepository reads one issue by, and every repository of a pull request of those
// issues, attributed to one or linked from one, but a pull request of a fork's parent read through
// the fork (read_via), which the attribution does not add: each in lower case and once, sorted byte by byte,
// and an empty list, never nil, where there is none, as for a key no project has. The pull
// requests are in it because a role is given the repositories of its issue's pull requests, which
// can be another repository than the issue's own, and the broker holds a credential's
// repositories to this list (GET /api/v2/access/projects/{key}/repositories). One issue whose
// chain the walk could not finish makes the whole read an error with no list: a shorter one would
// be a wrong answer about what the project owns.
//
// filled says whether the fill of issue_resolved has recorded itself done (api's
// issueResolvedFilled): then every issue's row there holds its walk's answer, which the read
// takes (projectRepositoriesStoredQuery), as the listing does; until then it walks each issue's
// chain (projectRepositoriesWalkQuery). q is a transaction begun by ProjectRepositoriesBegin,
// whose bound (ProjectRepositoriesBound) the read runs under from its parse on, as its route reads.
func ProjectRepositories(ctx context.Context, q batchSender, project string, filled bool) ([]string, error) {
	statement := projectRepositoriesWalkQuery
	if filled {
		statement = projectRepositoriesStoredQuery
	}
	ctx, cancel := context.WithTimeout(ctx, projectRepositoriesDeadline)
	defer cancel()
	batch := &pgx.Batch{}
	batch.Queue(statement, project)
	results := q.SendBatch(ctx, batch)
	repositories := []string{}
	rows, err := results.Query()
	if err == nil {
		var key string
		var resolved *string
		var tooDeep bool
		_, err = pgx.ForEachRow(rows, []any{&key, &resolved, &tooDeep}, func() error {
			if tooDeep {
				return errIssueRepoTooDeep(key)
			}
			if resolved != nil {
				repositories = append(repositories, *resolved)
			}
			return nil
		})
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	slices.Sort(repositories)
	return slices.Compact(repositories), nil
}
