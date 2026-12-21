package store

import (
	"context"
	"fmt"
	"strconv"
)

// IssueParentDepthCap bounds recursive issue-parent walks even when a concurrent reparent leaves a cycle.
const IssueParentDepthCap = 32

const LegionLabel = "legion"

// LegionLabelSQL uses the "C" collation to fold only ASCII A-Z, independent of the database locale.
const LegionLabelSQL = `lower(label collate "C") = '` + LegionLabel + `'`

var LegionManagedStatusSQL = LegionWalkSQL(`select i.key, i.parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

// LegionWalkSQL also accepts a proposed starting row for advice computed before that row is written.
func LegionWalkSQL(start string) string {
	return `with recursive chain as (
		select s.key, s.parent_key, s.labels collate "C" as labels, s.project_key, s.depth from (` + start + `) s
		union
		select p.key, p.parent_key, p.labels collate "C", c.project_key, c.depth + 1
		from issues p join chain c on p.key = c.parent_key and p.project_key = c.project_key
		where c.depth < ` + strconv.Itoa(IssueParentDepthCap) + `
	) select exists (
		select 1 from chain c, unnest(c.labels) as label where ` + LegionLabelSQL + `
	)`
}

func IsLegionManaged(ctx context.Context, q Queryer, issue string) (bool, error) {
	var managed bool
	if err := q.QueryRow(ctx, LegionManagedStatusSQL, issue).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", issue, err)
	}
	return managed, nil
}
