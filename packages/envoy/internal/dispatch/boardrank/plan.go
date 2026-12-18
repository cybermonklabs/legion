// Package boardrank places issues in the one board order across every project: rank in byte
// order, then created_at, then key in byte order. A project's board is that order over its own
// issues.
//
// It works on its caller's transaction and never owns one but WaitKey's, which waits with no
// transaction of the caller's open. The PATCH writer keeps its lock order, which every writer of
// issues keeps (the dependency locks, then the board rank lock, then one call for every owner
// lock): a plan read before any lock (PlanMove), the rank lock of an ordinary move (Lock), the rank
// keys of a move between equal neighbours tried after the owner locks (TryRankKeys) and waited for
// outside any transaction (WaitKey), and the allocation under them (Allocate).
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

// Queryer reads issues: the caller's transaction, or the pool for a read outside one.
type Queryer = store.Queryer

var (
	// ErrSelfNeighbour is a neighbour that names no issue, or the moved issue itself.
	ErrSelfNeighbour = errors.New("rank neighbour must name another issue")
	// ErrMissingNeighbour is a neighbour no issue holds, or one of a project of another issue's
	// that the writer may not see: both answer alike, so the answer shows no hidden issue.
	ErrMissingNeighbour = errors.New("rank neighbour does not exist")
	// ErrUnordered is a move whose after does not come before its before in the one order.
	ErrUnordered = errors.New("rank neighbours are not ordered")
	// ErrPlanChanged is a placement that the reads under the locks find changed from the plan read
	// before them: the writer rolls the attempt back and plans again.
	ErrPlanChanged = errors.New("the move's placement changed between its plan and its locks")
)

// Position is an issue's place in the one board order.
type Position struct {
	Key, Project, Rank string
	CreatedAt          time.Time
}

// before reports whether p comes before o in the one order.
func (p Position) before(o Position) bool {
	if p.Rank != o.Rank {
		return p.Rank < o.Rank
	}
	if !p.CreatedAt.Equal(o.CreatedAt) {
		return p.CreatedAt.Before(o.CreatedAt)
	}
	return p.Key < o.Key
}

// Plan is where a move lands, read before any lock. After and Before are the issues around the
// slot: the neighbours the move names, and the issue next to a lone named neighbour in the one
// order. Equal is a move whose After and Before share a rank: it rewrites Run, the issues of that
// rank from Before on, in the one order, projects the writer may not see included. Owners are the
// issues whose owner locks the writer adds to its own (the run, and an After or Before the move did
// not name), and RankProjects the projects whose rank keys it tries after them: the moved issue's
// own and each run issue's.
type Plan struct {
	Equal         bool
	After, Before *Position
	Run           []Position
	Owners        []string
	RankProjects  []string

	self                    Position
	namedAfter, namedBefore *string
}

// Placed is an allocation: the moved issue's new rank, and each run issue with its new rank.
type Placed struct {
	Rank      string
	Rewritten []Position
}

// The neighbour a move names is read through the writer's view: one of the moved issue's own
// project counts as seen, since the write gate has admitted the writer to that project, and the
// view decides one of another project ($3).
var neighbourStatement = `select n.key, n.project_key, n.rank, n.created_at from issues n
	where n.key = $1 and (n.project_key = $2 or ` + access.IssueProjectClause("n.key", "$3") + `)`

const (
	selfStatement = `select key, project_key, rank, created_at from issues where key = $1`
	// The issue directly after ($2, $3, $4) in the one order, and directly before it, of any
	// project and whoever may see it, leaving the moved issue ($1) out.
	nextStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and (rank, created_at, key collate "C") > ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank, created_at, key collate "C"
		limit 1`
	previousStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and (rank, created_at, key collate "C") < ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank desc, created_at desc, key collate "C" desc
		limit 1`
	// The run of an equal move: every issue of rank $2 from ($2, $3, $4) on in the one order, of
	// any project, leaving the moved issue ($1) out.
	runStatement = `select key, project_key, rank, created_at from issues
		where key <> $1 and rank = $2::text and (rank, created_at, key collate "C") >= ($2::text, $3::timestamptz, $4::text collate "C")
		order by rank, created_at, key collate "C"`
)

// neighbour reads the issue key that a move of self names as a neighbour, through the writer's
// view (neighbourStatement): visibility is access.VisibilityArgument of the writer's viewer. A key
// no issue holds and one the writer may not see are ErrMissingNeighbour.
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

// PlanMove reads, before any lock, where a move of self between after and before lands: each is
// nil where the move does not name it. It refuses as the move answers, in that order: after naming
// no other issue, after missing, before naming no other issue, before missing, and the two out of
// the one order. A move that names neither lands after its own project's last issue, as today.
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
	if plan.After == nil || plan.Before == nil || plan.After.Rank != plan.Before.Rank {
		// A move that names one neighbour lands next to the issue on that neighbour's other side,
		// which it did not name: its owner lock keeps that issue where this plan read it until the
		// move commits, so a move that is rewriting it at once finishes first.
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

// adjacent reads the issue next to from in the one order by statement (nextStatement or
// previousStatement), nil at an end of the order.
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
