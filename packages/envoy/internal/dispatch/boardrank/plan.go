package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var neighboursStatement = `with writer as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
	select n.key, n.project_key, n.rank, n.created_at from issues n cross join writer
	where n.key = any($1::text[]) and (n.project_key = $2 or ` + access.IssueProjectClause("n.key", "writer.arg") + `)`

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

// NamedNeighbourKeys returns the distinct keys that can name neighbours of self.
func NamedNeighbourKeys(self string, after, before *string) []string {
	var keys []string
	for _, key := range []*string{after, before} {
		if key != nil && *key != "" && *key != self && !slices.Contains(keys, *key) {
			keys = append(keys, *key)
		}
	}
	return keys
}

func namedNeighbours(ctx context.Context, q Queryer, caller model.Actor, self Position, after, before *string) (map[string]*Position, error) {
	keys := NamedNeighbourKeys(self.Key, after, before)
	positions := make(map[string]*Position, len(keys))
	if len(keys) > 0 {
		credential, err := access.CredentialArgument(caller)
		if err != nil {
			return nil, err
		}
		defer access.Span(ctx)()
		rows, err := q.Query(ctx, neighboursStatement, keys, self.Project, credential)
		if err != nil {
			return nil, err
		}
		var position Position
		if _, err := pgx.ForEachRow(rows, []any{&position.Key, &position.Project, &position.Rank, &position.CreatedAt}, func() error {
			positions[position.Key] = new(position)
			return nil
		}); err != nil {
			return nil, err
		}
		if len(positions) != len(keys) {
			return nil, ErrMissingNeighbour
		}
	}
	for _, key := range []*string{after, before} {
		if key != nil && positions[*key] == nil {
			return nil, ErrSelfNeighbour
		}
	}
	return positions, nil
}

func PlanMove(ctx context.Context, q Queryer, caller model.Actor, self string, after, before *string) (Plan, error) {
	selfAt, err := scanPosition(q.QueryRow(ctx, selfStatement, self))
	if err != nil {
		return Plan{}, fmt.Errorf("read the moved issue %s: %w", self, err)
	}
	positions, err := namedNeighbours(ctx, q, caller, selfAt, after, before)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{self: selfAt, namedAfter: after, namedBefore: before, RankProjects: []string{selfAt.Project}}
	if after != nil {
		plan.After = positions[*after]
	}
	if before != nil {
		plan.Before = positions[*before]
	}
	switch {
	case plan.After != nil && plan.Before != nil:
		if !plan.After.before(*plan.Before) {
			return Plan{}, ErrUnordered
		}
	case plan.After != nil:
		if plan.Before, err = adjacent(ctx, q, nextStatement, selfAt.Key, *plan.After); err != nil {
			return Plan{}, err
		}
	case plan.Before != nil:
		if plan.After, err = adjacent(ctx, q, previousStatement, selfAt.Key, *plan.Before); err != nil {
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

func adjacent(ctx context.Context, q Queryer, statement, self string, from Position) (*Position, error) {
	p, err := scanPosition(q.QueryRow(ctx, statement, self, from.Rank, from.CreatedAt, from.Key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the issue next to %s in the board order: %w", from.Key, err)
	}
	return &p, nil
}

func readRun(ctx context.Context, q Queryer, self string, from Position) ([]Position, error) {
	rows, err := q.Query(ctx, runStatement, self, from.Rank, from.CreatedAt, from.Key)
	if err != nil {
		return nil, fmt.Errorf("read the issues of rank %q from %s on: %w", from.Rank, from.Key, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Position, error) { return scanPosition(row) })
}

func scanPosition(row pgx.Row) (Position, error) {
	var p Position
	err := row.Scan(&p.Key, &p.Project, &p.Rank, &p.CreatedAt)
	return p, err
}
