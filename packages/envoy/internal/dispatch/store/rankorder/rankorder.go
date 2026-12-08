// Package rankorder allocates fractional keys for Dispatch's ordered collections.
package rankorder

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// PriorityRankKey is a priority's order key as every read that orders or compares one takes it:
// ordered as bytes, which is the order rank.Between builds a key in. The `collate "C"` is there
// because the key is read out of `attributes`, a jsonb column, and text taken out of jsonb
// carries no collation of its own, so a comparison or an `order by` on it falls to the database's
// default collation — ICU en-US on this deployment's server and on its test databases, where `a`
// sorts before `Z`. Left to that collation, last answers `Z` once the seventh key (`a`, the one
// rank.Between writes after `Z`) is written, so the eighth create and every create after it
// takes `a` again and the listing's order is not the key's. The issue board's own key needs no
// clause of this kind only because its column is declared with one (`issues.rank`,
// store/migrations/0049_issue_rank_c_collation.up.sql). Take the clause out and the duplicate
// keys come back: TestEveryPriorityAppendedTakesADistinctKeyAndTheListingFollowsIt reads them.
const PriorityRankKey = `attributes->>'rank' collate "C"`

// A gone priority is not a neighbour a caller can see, but its key still occupies the gap.
// Leaving it out of a gap read could hand out a key already written.
var (
	boardSource = newKeySource(keySource{
		table: "issues", id: "key", key: "rank",
		rows: "project_key = $n", neighbours: "project_key = $n",
	})
	prioritySource = newKeySource(keySource{
		table: "priority_nodes", id: "id", key: PriorityRankKey,
		rows: "kind = 'priority'", neighbours: "kind = 'priority' and state = 'live'",
		refuseUnkeyed: true,
	})
)

type keySource struct {
	table, id, key, rows, neighbours string
	next, previous, last, neighbour  string
	scoped, refuseUnkeyed            bool
}

// Compile the statements once for each source. The project argument, if present, follows the
// other arguments to each statement. No caller supplies SQL fragments.
func newKeySource(s keySource) keySource {
	s.scoped = strings.Contains(s.rows, "$n")
	key, id := s.key, s.id
	gap := `select ` + key + ` from ` + s.table + ` where ` + id + ` <> $1 and `
	order := ` order by ` + key
	s.next = gap + strings.ReplaceAll(s.rows, "$n", "$4") +
		` and ` + key + ` > $2::text and ($3::text = '' or ` + key + ` < $3::text)` + order + ` limit 1`
	s.previous = gap + strings.ReplaceAll(s.rows, "$n", "$3") +
		` and ` + key + ` < $2::text` + order + ` desc limit 1`
	s.last = gap + strings.ReplaceAll(s.rows, "$n", "$2") +
		` and ` + key + ` is not null` + order + ` desc limit 1`
	// Look for an eligible neighbour first. Only on a miss, check for a row of the same id
	// outside the collection. The priority lookup uses its (kind, id) primary key on a hit.
	s.neighbour = `select coalesce(` + key + `, ''), ` + id + ` is not null,
		case when ` + id + ` is null then exists (select 1 from ` + s.table + ` where ` + id + ` = $1) else false end
		from (values (1)) as input(dummy)
		left join ` + s.table + ` on ` + id + ` = $1 and ` + strings.ReplaceAll(s.neighbours, "$n", "$2")
	return s
}

// Collection is the key source and advisory lock for one ordered collection.
type Collection struct {
	source  *keySource
	name    string
	project string
}

// Board is one project's issue board.
func Board(project string) Collection {
	return Collection{source: &boardSource, name: "project", project: project}
}

// PriorityList is the single priority order, which is shared by all projects.
func PriorityList() Collection {
	return Collection{source: &prioritySource, name: "priority"}
}

// Held proves that Lock acquired the collection's advisory lock in tx.
type Held struct {
	collection Collection
	tx         pgx.Tx
}

// Lock takes the collection's advisory lock until the transaction ends.
func Lock(ctx context.Context, tx pgx.Tx, collection Collection) (Held, error) {
	if collection.source == nil {
		return Held{}, errors.New("rank allocation requires a collection")
	}
	var take advisorystore.Take
	if collection.source == &boardSource {
		take = advisorystore.LockIssueRank(collection.project)
	} else {
		take = advisorystore.LockPriorityRank()
	}
	if _, err := take.Exec(ctx, tx); err != nil {
		return Held{}, fmt.Errorf("lock %s rank allocation: %w", collection.name, err)
	}
	return Held{collection: collection, tx: tx}, nil
}

// Queryer reads a rank without changing rows or acquiring locks.
type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Place names the neighbours a row should land before and after. Nil means no bound on that
// side; an empty string is an invalid neighbour id, not an omitted one.
type Place struct {
	Before, After *string
}

var (
	ErrNeighbourIsSelf  = errors.New("rank neighbour must name another row")
	ErrNoNeighbour      = errors.New("rank neighbour does not exist")
	ErrNeighbourOutside = errors.New("rank neighbour is outside the collection")
	ErrNeighbourUnkeyed = errors.New("rank neighbour has no key")
	ErrNotOrdered       = errors.New("rank neighbours are not ordered")
)

// NeighbourError identifies which named neighbour was refused. Err is one of the neighbour
// errors above; an ordering error applies to both neighbours and is returned separately.
type NeighbourError struct {
	ID  string
	Err error
}

func (e *NeighbourError) Error() string { return fmt.Sprintf("%s: %q", e.Err, e.ID) }
func (e *NeighbourError) Unwrap() error { return e.Err }

// CheckNeighbours checks only the named neighbours and their order. It does not lock the
// collection or read the gap; Allocate reads the neighbours again under the lock.
func CheckNeighbours(ctx context.Context, q Queryer, collection Collection, self string, place Place) error {
	if collection.source == nil {
		return errors.New("rank allocation requires a collection")
	}
	_, _, err := bounds(ctx, q, collection, self, place)
	return err
}

// Allocate reads the gap and returns a key between its bounds. The caller must pass the
// transaction in which Lock returned held. Allocate does not take any locks of its own.
func Allocate(ctx context.Context, q Queryer, held Held, self string, place Place) (string, error) {
	if held.tx == nil || q != held.tx {
		return "", errors.New("rank allocation requires the transaction holding the collection lock")
	}
	c := held.collection
	previous, following, err := bounds(ctx, q, c, self, place)
	if err != nil {
		return "", err
	}
	switch {
	case previous != "":
		following, err = next(ctx, q, c, self, previous, following)
	case following != "":
		previous, err = previousKey(ctx, q, c, self, following)
	default:
		previous, err = last(ctx, q, c, self)
	}
	if err != nil {
		return "", err
	}
	return rank.Between(previous, following), nil
}

func bounds(ctx context.Context, q Queryer, c Collection, self string, place Place) (previous, following string, err error) {
	if place.After != nil {
		previous, err = neighbour(ctx, q, c, self, *place.After)
		if err != nil {
			return "", "", err
		}
	}
	if place.Before != nil {
		following, err = neighbour(ctx, q, c, self, *place.Before)
		if err != nil {
			return "", "", err
		}
	}
	if previous != "" && following != "" && previous >= following {
		return "", "", ErrNotOrdered
	}
	return previous, following, nil
}

// queryRow drops the project argument when the collection is not scoped to a project.
func (c Collection) queryRow(ctx context.Context, q Queryer, sql string, args ...any) pgx.Row {
	if !c.source.scoped {
		args = args[:len(args)-1]
	}
	return q.QueryRow(ctx, sql, args...)
}

func next(ctx context.Context, q Queryer, c Collection, self, lower, upper string) (string, error) {
	return gapKey(c.queryRow(ctx, q, c.source.next, self, lower, upper, c.project), upper)
}

func previousKey(ctx context.Context, q Queryer, c Collection, self, upper string) (string, error) {
	return gapKey(c.queryRow(ctx, q, c.source.previous, self, upper, c.project), "")
}

func last(ctx context.Context, q Queryer, c Collection, self string) (string, error) {
	return gapKey(c.queryRow(ctx, q, c.source.last, self, c.project), "")
}

func gapKey(row pgx.Row, fallback string) (string, error) {
	var key string
	err := row.Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	return key, err
}

func neighbour(ctx context.Context, q Queryer, c Collection, self, id string) (string, error) {
	if id == "" || id == self {
		return "", &NeighbourError{ID: id, Err: ErrNeighbourIsSelf}
	}
	var key string
	var inCollection, outside bool
	if err := c.queryRow(ctx, q, c.source.neighbour, id, c.project).Scan(&key, &inCollection, &outside); err != nil {
		return "", err
	}
	switch {
	case outside:
		return "", &NeighbourError{ID: id, Err: ErrNeighbourOutside}
	case !inCollection:
		return "", &NeighbourError{ID: id, Err: ErrNoNeighbour}
	case key == "" && c.source.refuseUnkeyed:
		return "", &NeighbourError{ID: id, Err: ErrNeighbourUnkeyed}
	default:
		return key, nil
	}
}

// AllocateNewIssue puts a new issue last on its board or below its parent's subtree. Once
// the board lock is held, the caller can queue independent reads after the rank read.
func AllocateNewIssue(ctx context.Context, tx pgx.Tx, held Held, parent string, queueReads func(*store.WriteBatch)) (string, error) {
	if held.tx == nil || tx != held.tx || held.collection.source != &boardSource {
		return "", errors.New("a new issue rank requires the transaction holding the board lock")
	}
	var key string
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if parent == "" {
			b.Queue("", held.collection.source.last, "", held.collection.project).QueryRow(func(row pgx.Row) error {
				after, err := gapKey(row, "")
				if err != nil {
					return err
				}
				key = rank.Between(after, "")
				return nil
			})
		} else {
			b.Queue("", belowParentStatement, parent, held.collection.project).QueryRow(func(row pgx.Row) error {
				var after, next string
				if err := row.Scan(&after, &next); err != nil {
					return fmt.Errorf("read the rank under parent %s and of the issue after it: %w", parent, err)
				}
				key = rank.Between(after, next)
				return nil
			})
		}
		if queueReads != nil {
			queueReads(b)
		}
		return nil
	})
	return key, err
}

// belowParentStatement puts a child right after the lowest-ranked open (not done) issue of its
// parent's subtree in the project, else right after the parent, and before the issue that
// followed that place. The walk goes through done issues, so an open issue under a done one
// still anchors; only the anchor skips them. No issue already ranked moves.
//
// Keep this read to one statement: it runs inside create's xid window, which
// TestXidWindowsUnderTheParentStatusRule bounds at 12 statements.
const belowParentStatement = `
		with recursive under (key, project_key, status, rank) as (
			select key, project_key, status, rank from issues where parent_key = $1
			union
			select i.key, i.project_key, i.status, i.rank from issues i join under u on i.parent_key = u.key
		), anchor (rank) as materialized (
			select coalesce((
				select max(u.rank) from under u where u.project_key = $2 and u.status <> 'done'
			), p.rank)
			from issues p
			where p.key = $1 and p.project_key = $2
		)
		select coalesce((select rank from anchor), ''), coalesce((
			select n.rank from issues n join anchor a on n.rank > a.rank
			where n.project_key = $2
			order by n.rank
			limit 1
		), '')
	`
