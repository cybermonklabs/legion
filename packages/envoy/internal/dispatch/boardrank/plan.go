package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Queryer = store.Queryer

var (
	ErrSelfNeighbour    = errors.New("rank neighbour must name another issue")
	ErrMissingNeighbour = errors.New("rank neighbour does not exist")
	ErrUnordered        = errors.New("rank neighbours are not ordered")
	ErrPlanChanged      = errors.New("the move's placement changed between its plan and its locks")
)

type Position struct {
	Key, Project, Rank string
	CreatedAt          time.Time
}

func (p Position) before(o Position) bool {
	if p.Rank != o.Rank {
		return p.Rank < o.Rank
	}
	if !p.CreatedAt.Equal(o.CreatedAt) {
		return p.CreatedAt.Before(o.CreatedAt)
	}
	return p.Key < o.Key
}

type Plan struct {
	Equal         bool
	After, Before *Position
	Run           []Position
	Owners        []string
	RankProjects  []string

	self                    Position
	namedAfter, namedBefore *string
}

type Placed struct {
	Rank      string
	Rewritten []Position
}

var neighbourStatement = `select n.key, n.project_key, n.rank, n.created_at from issues n
	where n.key = $1 and (n.project_key = $2 or ` + access.IssueProjectClause("n.key", "$3") + `)`

const (
	selfStatement = `select key, project_key, rank, created_at from issues where key = $1`
	nextStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and (rank, created_at, key collate "C") > ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank, created_at, key collate "C"
		limit 1`
	previousStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and (rank, created_at, key collate "C") < ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank desc, created_at desc, key collate "C" desc
		limit 1`
	runStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and rank = $2::text and (rank, created_at, key collate "C") >= ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank, created_at, key collate "C"`
)

func neighbour(ctx context.Context, q Queryer, visibility []byte, self Position, key string) (Position, error) {
	if key == "" || key == self.Key {
		return Position{}, ErrSelfNeighbour
	}
	p, err := scanPosition(q.QueryRow(ctx, neighbourStatement, key, self.Project, visibility))
	if errors.Is(err, pgx.ErrNoRows) {
		return Position{}, ErrMissingNeighbour
	}
	return p, err
}

func PlanMove(ctx context.Context, q Queryer, visibility []byte, self string, after, before *string) (Plan, error) {
	selfAt, err := scanPosition(q.QueryRow(ctx, selfStatement, self))
	if err != nil {
		return Plan{}, fmt.Errorf("read the moved issue %s: %w", self, err)
	}
	plan := Plan{self: selfAt, namedAfter: after, namedBefore: before, RankProjects: []string{selfAt.Project}}
	if after != nil {
		p, err := neighbour(ctx, q, visibility, selfAt, *after)
		if err != nil {
			return Plan{}, err
		}
		plan.After = &p
	}
	if before != nil {
		p, err := neighbour(ctx, q, visibility, selfAt, *before)
		if err != nil {
			return Plan{}, err
		}
		plan.Before = &p
	}
	switch {
	case plan.After != nil && plan.Before != nil:
		if !plan.After.before(*plan.Before) {
			return Plan{}, ErrUnordered
		}
	case plan.After != nil:
		if plan.Before, err = adjacent(ctx, q, true, selfAt.Key, *plan.After); err != nil {
			return Plan{}, err
		}
	case plan.Before != nil:
		if plan.After, err = adjacent(ctx, q, false, selfAt.Key, *plan.Before); err != nil {
			return Plan{}, err
		}
	default:
		return plan, nil
	}
	if plan.After == nil || plan.Before == nil || plan.After.Rank != plan.Before.Rank {
		switch {
		case after == nil && plan.After != nil:
			plan.Owners = append(plan.Owners, plan.After.Key)
		case before == nil && plan.Before != nil:
			plan.Owners = append(plan.Owners, plan.Before.Key)
		}
		return plan, nil
	}
	plan.Equal = true
	if plan.Run, err = readRun(ctx, q, selfAt.Key, *plan.Before); err != nil {
		return Plan{}, err
	}
	if len(plan.Run) == 0 {
		return Plan{}, ErrPlanChanged
	}
	for _, issue := range plan.Run {
		plan.Owners = append(plan.Owners, issue.Key)
		if !slices.Contains(plan.RankProjects, issue.Project) {
			plan.RankProjects = append(plan.RankProjects, issue.Project)
		}
	}
	if after == nil {
		plan.Owners = append(plan.Owners, plan.After.Key)
	}
	return plan, nil
}

func adjacent(ctx context.Context, q Queryer, next bool, self string, from Position) (*Position, error) {
	var p Position
	err := store.AsOwnerIn(ctx, q, store.OwnerPlacesIssueRanks, func(q store.Queryer) error {
		var row pgx.Row
		if next {
			row = q.QueryRow(ctx, nextStatement, self, from.Rank, from.CreatedAt, from.Key)
		} else {
			row = q.QueryRow(ctx, previousStatement, self, from.Rank, from.CreatedAt, from.Key)
		}
		var err error
		p, err = scanPosition(row)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the issue next to %s in the board order: %w", from.Key, err)
	}
	return &p, nil
}

func readRun(ctx context.Context, q Queryer, self string, from Position) ([]Position, error) {
	var run []Position
	err := store.AsOwnerIn(ctx, q, store.OwnerPlacesIssueRanks, func(q store.Queryer) error {
		rows, err := q.Query(ctx, runStatement, self, from.Rank, from.CreatedAt, from.Key)
		if err != nil {
			return err
		}
		run, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Position, error) { return scanPosition(row) })
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of rank %q from %s on: %w", from.Rank, from.Key, err)
	}
	return run, nil
}

func scanPosition(row pgx.Row) (Position, error) {
	var p Position
	err := row.Scan(&p.Key, &p.Project, &p.Rank, &p.CreatedAt)
	return p, err
}
