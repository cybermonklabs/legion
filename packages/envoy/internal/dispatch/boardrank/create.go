package boardrank

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

// ErrMadeLater refuses a new issue that would take the rank of an issue of its project made after
// its create began: the board orders issues of one rank by creation time, a create's begins with
// its transaction, and the new issue would stand before the issue it goes after. An issue of
// another project of that rank stands after that issue either way, so it refuses nothing. The
// caller runs the create again in a new transaction.
var ErrMadeLater = errors.New("an issue of the project and of the rank a new issue would take was made after its create began")

// NewIssueRank answers the rank of a new issue of project: after the project's last issue, or with
// parent, after whichever of the parent and its open descendants of the project stands last, and
// before the project's next rank above them. Where no key fits between those two ranks (rank.Fits),
// the new issue takes the rank it goes after: the board orders issues of one rank by their
// creation, so it still stands after them and before the next rank, and no other issue's rank
// changes; where an issue of the project and of that rank was made after the create began, it
// answers ErrMadeLater. That guard reads created_at >= now(), so it holds only while the insert of
// an issue leaves created_at to its column default, now(), the start of the inserting transaction:
// an insert that sets created_at itself, or a default of clock_timestamp(), would let an issue
// made after this create began read as made before it.
func NewIssueRank(ctx context.Context, q Queryer, project, parent string) (string, error) {
	if parent == "" {
		last, err := readRank(q.QueryRow(ctx, lastStatement, project, ""), "")
		if err != nil {
			return "", fmt.Errorf("read the last rank of project %s: %w", project, err)
		}
		return rank.Between(last, ""), nil
	}
	var after, next string
	if err := q.QueryRow(ctx, `
		with recursive under (key, project_key, status, rank) as (
			select key, project_key, status, rank from issues where parent_key = $1
			union
			select i.key, i.project_key, i.status, i.rank from issues i join under u on i.parent_key = u.key
		), anchor (rank) as materialized (
			select greatest(p.rank, (
				select max(u.rank) from under u where u.project_key = $2 and u.status <> 'done'
			))
			from issues p
			where p.key = $1 and p.project_key = $2
		)
		select a.rank, coalesce((
			select n.rank from issues n
			where n.project_key = $2 and n.rank > a.rank
			order by n.rank
			limit 1
		), '')
		from anchor a
	`, parent, project).Scan(&after, &next); err != nil {
		return "", fmt.Errorf("read the rank under parent %s and of the issue after it: %w", parent, err)
	}
	if !rank.Fits(after, next) {
		var later bool
		if err := q.QueryRow(ctx, `select exists (select from issues where project_key = $2 and rank = $1 and created_at >= now())`, after, project).Scan(&later); err != nil {
			return "", fmt.Errorf("read whether an issue of rank %q was made after this create began: %w", after, err)
		}
		if later {
			return "", ErrMadeLater
		}
		return after, nil
	}
	return rank.Between(after, next), nil
}
