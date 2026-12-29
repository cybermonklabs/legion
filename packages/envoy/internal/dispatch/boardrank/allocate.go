package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

const (
	gapStatement = `select rank from issues
		where key <> $1 and rank > $2::text and ($3::text = '' or rank < $3::text)
		order by rank
		limit 1`
	lastStatement = `select rank from issues where project_key = $1 and key <> $2 order by rank desc limit 1`
	runWrite      = `update issues set rank = w.rank, updated_at = greatest(issues.updated_at, clock_timestamp())
		from unnest($1::text[], $2::text[]) as w(key, rank)
		where issues.key = w.key`
)

// Allocate plans the move again under its locks and answers the ranks it writes. It answers
// ErrPlanChanged where the move now renumbers other issues than its plan locked, or where the
// neighbour PlanMove found for a lone named one is another issue.
func Allocate(ctx context.Context, tx pgx.Tx, visibility []byte, plan Plan) (Placed, error) {
	self := plan.self.Key
	now, err := PlanMove(ctx, tx, visibility, self, plan.namedAfter, plan.namedBefore)
	if errors.Is(err, ErrSelfNeighbour) || errors.Is(err, ErrMissingNeighbour) || errors.Is(err, ErrUnordered) {
		return Placed{}, ErrPlanChanged
	}
	if err != nil {
		return Placed{}, err
	}
	if now.Renumber != plan.Renumber || (now.Renumber && (now.Before.Rank != plan.Before.Rank || !sameIssues(now.Run, plan.Run))) {
		return Placed{}, ErrPlanChanged
	}
	if plan.namedAfter == nil && plan.namedBefore == nil {
		lower, err := readRank(tx.QueryRow(ctx, lastStatement, plan.self.Project, self), "")
		if err != nil {
			return Placed{}, fmt.Errorf("read the board gap of %s: %w", self, err)
		}
		return Placed{Rank: rank.Between(lower, "")}, nil
	}
	if (plan.namedAfter == nil || plan.namedBefore == nil) &&
		(positionKey(now.After) != positionKey(plan.After) || positionKey(now.Before) != positionKey(plan.Before)) {
		return Placed{}, ErrPlanChanged
	}
	placed := Placed{Rank: now.keys[0]}
	if now.Renumber {
		placed.Rewritten = slices.Clone(now.Run)
		for i := range placed.Rewritten {
			placed.Rewritten[i].Rank = now.keys[i+1]
		}
	}
	return placed, nil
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

func readRank(row pgx.Row, none string) (string, error) {
	var value string
	err := row.Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, nil
	}
	return value, err
}
