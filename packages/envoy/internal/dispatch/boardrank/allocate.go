package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		upper, err = readGlobalRank(ctx, tx, now.Before.Rank, self, lower, now.Before.Rank)
	default:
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

func placeRun(ctx context.Context, tx pgx.Tx, self string, plan Plan) (Placed, error) {
	value := plan.Before.Rank
	limit, err := readGlobalRank(ctx, tx, "", self, value, "")
	if err != nil {
		return Placed{}, fmt.Errorf("read the rank above %q: %w", value, err)
	}
	placed := Placed{Rewritten: slices.Clone(plan.Run)}
	bound := value
	for i := range placed.Rewritten {
		bound = rank.Between(bound, limit)
		placed.Rewritten[i].Rank = bound
	}
	placed.Rank = rank.Between(value, placed.Rewritten[0].Rank)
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
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		store.QueueAsOwner(b, store.OwnerPlacesIssueRanks, func(b *store.WriteBatch) {
			b.Queue("", runWrite, keys, ranks)
		})
		return nil
	}); err != nil {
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

func readGlobalRank(ctx context.Context, q store.Queryer, none, self, lower, upper string) (string, error) {
	var value string
	err := store.AsOwnerIn(ctx, q, store.OwnerPlacesIssueRanks, func(q store.Queryer) error {
		var err error
		value, err = readRank(q.QueryRow(ctx, gapStatement, self, lower, upper), none)
		return err
	})
	return value, err
}
