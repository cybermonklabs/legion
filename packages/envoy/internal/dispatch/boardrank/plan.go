package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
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

// Plan is a board move as PlanMove reads it. Renumber marks a move that gives the issues of Run new
// ranks too: one between neighbours of equal rank, or one where fewer keys fit between the rank the
// moved issue goes above and the first rank it stays below than the move writes (rank.Spread). Run
// holds, in the board order, the issues of the neighbours' equal rank from Before on, and then the
// issues of each rank above that the move takes in until enough keys fit below the first rank it
// keeps. Their new ranks keep their order, above the moved issue's.
type Plan struct {
	Renumber      bool
	After, Before *Position
	Run           []Position
	Owners        []string
	RankProjects  []string

	self                    Position
	namedAfter, namedBefore *string
	// keys holds the moved issue's new rank, then each new rank of Run in its order.
	keys []string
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
	levelStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and rank = $2::text
		order by created_at, key collate "C"`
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
	if err := plan.readRoom(ctx, q); err != nil {
		return Plan{}, err
	}
	if !plan.Renumber {
		switch {
		case after == nil && plan.After != nil:
			plan.Owners = append(plan.Owners, plan.After.Key)
		case before == nil && plan.Before != nil:
			plan.Owners = append(plan.Owners, plan.Before.Key)
		}
		return plan, nil
	}
	for _, issue := range plan.Run {
		plan.Owners = append(plan.Owners, issue.Key)
		if !slices.Contains(plan.RankProjects, issue.Project) {
			plan.RankProjects = append(plan.RankProjects, issue.Project)
		}
	}
	if after == nil && plan.After != nil {
		plan.Owners = append(plan.Owners, plan.After.Key)
	}
	return plan, nil
}

// readRoom finds the ranks of the move: the moved issue goes above lower, the rank of After, and
// below limit, the first rank above lower other than the run's; between neighbours of equal rank the
// run is the issues of that rank from Before on. Where the run and the moved issue need more keys
// than fit below limit, the issues of rank limit join the run, and limit becomes the next rank above.
// With no rank above, any number of keys fit.
func (plan *Plan) readRoom(ctx context.Context, q Queryer) error {
	self := plan.self.Key
	var lower, limit string
	var err error
	if plan.After != nil {
		lower = plan.After.Rank
	}
	switch {
	case plan.Before == nil:
	case plan.After != nil && plan.After.Rank == plan.Before.Rank:
		if plan.Run, err = readPositions(ctx, q, runStatement, self, plan.Before.Rank, plan.Before.CreatedAt, plan.Before.Key); err != nil {
			return fmt.Errorf("read the issues of rank %q from %s on: %w", plan.Before.Rank, plan.Before.Key, err)
		}
		if len(plan.Run) == 0 {
			return ErrPlanChanged
		}
		limit, err = readRank(q.QueryRow(ctx, gapStatement, self, lower, ""), "")
	default:
		limit, err = readRank(q.QueryRow(ctx, gapStatement, self, lower, plan.Before.Rank), plan.Before.Rank)
	}
	if err != nil {
		return fmt.Errorf("read the rank above %q: %w", lower, err)
	}
	for {
		var fits bool
		if plan.keys, fits = rank.Spread(lower, limit, len(plan.Run)+1); fits {
			break
		}
		level, err := readPositions(ctx, q, levelStatement, self, limit)
		if err != nil {
			return fmt.Errorf("read the issues of rank %q: %w", limit, err)
		}
		plan.Run = append(plan.Run, level...)
		above, err := readRank(q.QueryRow(ctx, gapStatement, self, limit, ""), "")
		if err != nil {
			return fmt.Errorf("read the rank above %q: %w", limit, err)
		}
		limit = above
	}
	plan.Renumber = len(plan.Run) > 0
	return nil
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

func readPositions(ctx context.Context, q Queryer, statement string, args ...any) ([]Position, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Position, error) { return scanPosition(row) })
}

func scanPosition(row pgx.Row) (Position, error) {
	var p Position
	err := row.Scan(&p.Key, &p.Project, &p.Rank, &p.CreatedAt)
	return p, err
}
