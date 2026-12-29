package store

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// PullRequestSight says which pull requests of one repository a viewer may read, by the same rules as the policies of
// the rows about that repository.
type PullRequestSight struct {
	Server     bool
	Everything bool
	Numbers    []int32
	Readable   bool
	NoNumbers  bool
}

var pullRequestSightQuery = sync.OnceValue(func() string {
	viewer := requestRowViewer
	viewer.ClosedRepositories = "(select case when source then '{}'::text[] else array[lower($1)] end from repository)"
	viewer.HiddenNamedRepositories = "(select case when unread then '{}'::text[] else array[lower($1)] end from repository)"
	var records []string
	for _, record := range []struct {
		table, repository string
		predicate         func(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error)
	}{
		{"pull_request_items", "p.repo", RowSecurityTargetPredicate},
		{"pull_request_heads", "lower(p.repo)", RowSecurityPredicate},
		{"delivery_pull_requests", "lower(p.repo)", RowSecurityPredicate},
	} {
		predicate, err := record.predicate(RowSecurityClasses, record.table, "p", viewer)
		if err != nil {
			panic(err)
		}
		records = append(records, fmt.Sprintf("select p.number, (%s) is true as readable, %t as stored from public.%s p where %s = lower($1)",
			predicate, record.table == "pull_request_items", record.table, record.repository))
	}
	return `with repository as materialized (
		select opened.source, opened.source and not lower($1) = any(public.` + viewerHiddenNamedRepositories + `()) as unread
		from (select public.dispatch_viewer_open() and not lower($1) = any(public.` + viewerClosedRepositories + `()) as source offset 0) opened
	), judged as (
		select number, bool_and(readable) as readable, bool_or(stored) as stored from (
			` + strings.Join(records, "\n\t\t\tunion all\n\t\t\t") + `
		) records group by number
	)
	select source, not unread, array(select number from judged where case when unread then not readable else readable and stored end)
	from repository`
})

func asRequest(ctx context.Context, q Queryer) (request bool, err error) {
	switch q := q.(type) {
	case *Pool:
		return q.IsRequest(), nil
	case pgx.Tx:
		return requestRoleOf(q) != nil, nil
	case ownerReads, ownerStatements:
		return false, nil
	}
	var role string
	err = q.QueryRow(ctx, `select current_user::text`).Scan(&role)
	return IsRequestRole(role), err
}

// ReadPullRequestSight reads, in the snapshot of q, which pull requests of repo the viewer of q may read. A row that
// lists many of them can then be judged without keys of its own.
func ReadPullRequestSight(ctx context.Context, q Queryer, rule OwnerRule, repo string) (PullRequestSight, error) {
	request, err := asRequest(ctx, q)
	if err != nil || !request {
		return PullRequestSight{Server: true, Everything: true}, err
	}
	var sight PullRequestSight
	if err := q.QueryRow(ctx, `select not public.dispatch_request_role() or public.dispatch_viewer_sees_every_project()`).Scan(&sight.Everything); err != nil || sight.Everything {
		return sight, err
	}
	if err := AsOwnerIn(ctx, q, rule, func(q Queryer) error {
		return q.QueryRow(ctx, pullRequestSightQuery(), repo).Scan(&sight.NoNumbers, &sight.Readable, &sight.Numbers)
	}); err != nil {
		return PullRequestSight{}, fmt.Errorf("read which pull requests of %s the reader may read: %w", repo, err)
	}
	return sight, nil
}

func listedNumbers(numbers, where string) string {
	return "exists (select from jsonb_array_elements(" + numbers + ") listed(number) where listed.number not in ('0', 'null')" + where + ")"
}

// Admits is the condition under which the viewer may read a row that lists the pull requests of numbers, SQL of a jsonb
// array over the row: that it may read each of them, and a row of the repository that lists none. first is the number of
// the first of its parameters, whose values it returns.
func (s PullRequestSight) Admits(numbers string, first int) (string, []any) {
	hidden := fmt.Sprintf(" and (coalesce(%s, -1) in (select unnest($%d::integer[]))) <> $%d::boolean", listedPullRequestNumber, first, first+1)
	return fmt.Sprintf("not %s and ($%d::boolean or %s)", listedNumbers(numbers, hidden), first+2, listedNumbers(numbers, "")),
		[]any{s.Numbers, s.Readable, s.NoNumbers}
}
