package deliverystore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const openP0Predicate = `priority = 0 and status <> 'done'`
const doneP0Predicate = `priority = 0 and status = 'done'`
const openP0Rule = `status <> 'done'`
const unownedP0Rule = openP0Rule + ` and claimed_by is null and route is null`
const p0Columns = `c.key, c.project_key, c.number, c.title, c.status, c.claimed_by, c.route`
const openP0Descent = `with recursive p0 as (
	select ` + p0Columns + `, 0 as depth from issues c where ` + openP0Predicate + `
	union all
	select ` + p0Columns + `, 0 as depth from issues c where ` + doneP0Predicate + `
	union all
	select ` + p0Columns + `, d.depth + 1 from p0 d join issues c on c.parent_key = d.key
	where ` + refs.IssueInheritingDescentWhere + `
) `

var UnownedP0 = store.NewStatement("delivery.unownedP0", openP0Descent+`select key, title from p0 where `+unownedP0Rule+` order by project_key, number`, store.Read)
var ProjectUnownedP0 = store.NewStatement("delivery.projectUnownedP0", openP0Descent+`select key, title from p0 where project_key = $1 and `+unownedP0Rule+` order by number`, store.Read)
var ProjectUnownedP0Count = store.NewStatement("delivery.projectUnownedP0Count", openP0Descent+`select count(*) from p0 where project_key = $1 and `+unownedP0Rule, store.Read)
var OpenP0KeysStatement = store.NewStatement("delivery.openP0Keys", openP0Descent+`select key from p0 where `+openP0Rule, store.Read)
var issueAncestors = store.NewStatement("delivery.issueAncestors", `with recursive chain(key, parent_key, project_key, depth) as (
	select key, parent_key, project_key, 0 from issues where key = any($1)
	union select p.key, p.parent_key, c.project_key, c.depth + 1 from chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key where c.depth < $2
	) select distinct key from chain where depth > 0`, store.Read)

func ListUnownedP0(ctx context.Context, db store.Queryer, project string) ([]deliverydata.UnownedIssue, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.UnownedIssue, error) {
		var rows pgx.Rows
		var err error
		if project == "" {
			rows, err = UnownedP0.Query(ctx, tx)
		} else {
			rows, err = ProjectUnownedP0.Query(ctx, tx, project)
		}
		if err != nil {
			return nil, err
		}
		issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[deliverydata.UnownedIssue])
		if issues == nil && err == nil {
			issues = []deliverydata.UnownedIssue{}
		}
		return issues, err
	})
}

func CountUnownedP0(ctx context.Context, db store.Queryer, project string) (int, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int, error) {
		var count int
		err := ProjectUnownedP0Count.QueryRow(ctx, tx, project).Scan(&count)
		return count, err
	})
}

func OpenP0Keys(ctx context.Context, db *store.Pool) (map[string]struct{}, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (map[string]struct{}, error) {
		return collectIssueKeys(OpenP0KeysStatement.Query(ctx, tx))
	})
}

func IssueAncestors(ctx context.Context, db store.Queryer, keys []string, maxDepth int) (map[string]struct{}, error) {
	if len(keys) == 0 {
		return map[string]struct{}{}, nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[string]struct{}, error) {
		return collectIssueKeys(issueAncestors.Query(ctx, tx, keys, maxDepth))
	})
}

func collectIssueKeys(rows pgx.Rows, err error) (map[string]struct{}, error) {
	if err != nil {
		return nil, err
	}
	keys := map[string]struct{}{}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var key string
		if err := row.Scan(&key); err != nil {
			return struct{}{}, err
		}
		keys[key] = struct{}{}
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}
