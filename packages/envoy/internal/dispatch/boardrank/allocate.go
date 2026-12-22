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
	// gapStatement is the smallest rank of any project above $2, and below $3 where $3 is not
	// empty, leaving the moved issue ($1) out.
	gapStatement = `select rank from issues
		where key <> $1 and rank > $2::text and ($3::text = '' or rank < $3::text)
		order by rank
		limit 1`
	lastStatement = `select rank from issues where project_key = $1 and key <> $2 order by rank desc limit 1`
	runWrite      = `update issues set rank = w.rank, updated_at = greatest(issues.updated_at, clock_timestamp())
		from unnest($1::text[], $2::text[]) as w(key, rank)
		where issues.key = w.key`
)

// Allocate reads plan's placement again under the writer's locks, the locks plan asked for, and
// answers the moved issue's new rank. It only reads, so the writer's transaction takes no id here.
// A move between equal neighbours also answers the run's new ranks, which keep its
// order: with v the run's rank and g the smallest rank above it, the run takes Between(v, g), each
// next issue Between(the one before, g), and the moved issue Between(v, the run's first new rank),
// so every other issue keeps its place; the writer writes them in its write phase (WriteRun). A
// placement that is not plan's is ErrPlanChanged, and the writer plans again. It takes no lock of
// its own.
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
	var lower, upper string
	switch {
	case plan.namedAfter == nil && plan.namedBefore == nil:
		lower, err = readRank(tx.QueryRow(ctx, lastStatement, plan.self.Project, self), "")
	case plan.namedAfter != nil && plan.namedBefore != nil:
		lower = now.After.Rank
		upper, err = readRank(tx.QueryRow(ctx, gapStatement, self, lower, now.Before.Rank), now.Before.Rank)
	default:
		// The issue on a lone named neighbour's other side is locked as plan read it (Plan.Owners):
		// where another issue stands there now, the writer plans again and locks that one.
		if positionKey(now.After) != positionKey(plan.After) || positionKey(now.Before) != positionKey(plan.Before) {
			return Placed{}, ErrPlanChanged
		}
		if now.After != nil {
			lower = now.After.Rank
		}
		if now.Before != nil {
			upper = now.Before.Rank
		}
	}
	if err != nil {
		return Placed{}, fmt.Errorf("read the board gap of %s: %w", self, err)
	}
	return Placed{Rank: rank.Between(lower, upper)}, nil
}

// placeRun allocates the run of an equal move (Allocate): it reads the rank above the run and
// answers each run issue's new rank, and the moved issue's, without writing them.
func placeRun(ctx context.Context, tx pgx.Tx, self string, plan Plan) (Placed, error) {
	value := plan.Before.Rank
	limit, err := readRank(tx.QueryRow(ctx, gapStatement, self, value, ""), "")
	if err != nil {
		return Placed{}, fmt.Errorf("read the rank above %q: %w", value, err)
	}
	placed := Placed{Rewritten: slices.Clone(plan.Run)}
	bound := value
	for i := range placed.Rewritten {
		bound = rank.Between(bound, limit)
		placed.Rewritten[i].Rank = bound
	}
	placed.Rank = rank.Between(min(value, plan.self.Rank), placed.Rewritten[0].Rank)
	return placed, nil
}

// WriteRun writes the new ranks Allocate gave the run of an equal move, rewritten (Placed.Rewritten),
// in one statement, and writes nothing for a move with no run. It is a write, so the writer runs it
// in its write phase, with the moved issue's own update, under the owner locks of the run
// (Plan.Owners).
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

// sameIssues reports whether two runs hold the same issues of the same projects in one order.
func sameIssues(a, b []Position) bool {
	return slices.EqualFunc(a, b, func(x, y Position) bool { return x.Key == y.Key && x.Project == y.Project })
}

// positionKey is p's key, and "" for no issue: an end of the one order.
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
