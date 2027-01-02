package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

const runWrite = `update issues set rank = w.rank, updated_at = greatest(issues.updated_at, clock_timestamp())
	from unnest($1::text[], $2::text[]) as w(key, rank)
	where issues.key = w.key`

func Allocate(ctx context.Context, tx pgx.Tx, visibility []byte, plan Plan) (Placed, error) {
	self := plan.self.Key
	now, err := PlanMove(ctx, tx, visibility, self, plan.namedAfter, plan.namedBefore)
	if errors.Is(err, ErrSelfNeighbour) || errors.Is(err, ErrMissingNeighbour) || errors.Is(err, ErrUnordered) {
		return Placed{}, ErrPlanChanged
	}
	if err != nil {
		return Placed{}, err
	}
	if now.Equal != plan.Equal || (now.Equal && (now.Before.Rank != plan.Before.Rank || !sameIssues(now.Run, plan.Run))) {
		return Placed{}, ErrPlanChanged
	}
	if now.Equal {
		return placeRun(ctx, tx, self, now)
	}
	board := boardRanks{q: tx, self: self}
	var after, before string
	if plan.namedAfter == nil && plan.namedBefore == nil {
		board.project = plan.self.Project
	} else if plan.namedAfter == nil || plan.namedBefore == nil {
		if positionKey(now.After) != positionKey(plan.After) || positionKey(now.Before) != positionKey(plan.Before) {
			return Placed{}, ErrPlanChanged
		}
	}
	if now.After != nil {
		after = now.After.Rank
	}
	if now.Before != nil {
		before = now.Before.Rank
	}
	placed, err := rank.Place(ctx, board, after, before)
	return Placed{Rank: placed}, err
}

func placeRun(ctx context.Context, tx pgx.Tx, self string, plan Plan) (Placed, error) {
	made, err := rank.PlaceRun(ctx, boardRanks{q: tx, self: self}, plan.Before.Rank, "", 1+len(plan.Run))
	if err != nil {
		return Placed{}, err
	}
	placed := Placed{Rank: made[0], Rewritten: slices.Clone(plan.Run)}
	for i := range placed.Rewritten {
		placed.Rewritten[i].Rank = made[1+i]
	}
	return placed, nil
}

// Restore is the rank that puts the issue self of project back where rank stood: rank itself, or where
// another issue of the project took that rank since, the place right after that issue.
func Restore(ctx context.Context, tx pgx.Tx, project, self, stood string) (string, error) {
	var taken bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where project_key = $1 and key <> $2 and rank = $3)`, project, self, stood).Scan(&taken); err != nil {
		return "", fmt.Errorf("read whether another issue of project %s has the rank %q: %w", project, stood, err)
	}
	if !taken {
		return stood, nil
	}
	return rank.Place(ctx, boardRanks{q: tx, self: self, project: project}, stood, "")
}

func WriteRun(ctx context.Context, tx pgx.Tx, rewritten []Position) error {
	if len(rewritten) == 0 {
		return nil
	}
	keys, ranks := make([]string, len(rewritten)), make([]string, len(rewritten))
	for i, issue := range rewritten {
		keys[i], ranks[i] = issue.Key, issue.Rank
	}
	if _, err := tx.Exec(ctx, runWrite, keys, ranks); err != nil {
		return fmt.Errorf("write the ranks of the run %v: %w", keys, err)
	}
	return nil
}

func sameIssues(a, b []Position) bool {
	return slices.EqualFunc(a, b, func(x, y Position) bool { return x.Key == y.Key && x.Project == y.Project })
}

func positionKey(p *Position) string {
	if p == nil {
		return ""
	}
	return p.Key
}
