// Package rankorder allocates fractional keys for Dispatch's ordered collections.
package rankorder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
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

// The issue board is one order across every project: rank (bytes, the column's collation "C"),
// then created_at, then key. Its gap reads take every project, since a move lands between
// neighbours of any project; only the read of the last issue keeps to the board's own project,
// because a create, and a move that names no neighbour, put the issue after the last issue of its
// own project. A gone priority is not a neighbour a caller can see, but its key still occupies the
// gap. Leaving it out of a gap read could hand out a key already written.
var (
	boardSource = newKeySource(keySource{
		table: "issues", id: "key", key: "rank", ties: []string{"created_at", "key"},
		own: "project_key = $n",
	})
	prioritySource = newKeySource(keySource{
		table: "priority_nodes", id: "id", key: PriorityRankKey,
		rows: "kind = 'priority'", neighbours: "kind = 'priority' and state = 'live'",
		refuseUnkeyed: true,
	})
)

type keySource struct {
	table, id, key string
	// ties are the columns that order rows of one key after it, in the collection's order.
	ties []string
	// rows narrows every read of the gap to the collection's rows, and is empty for every row of
	// the table. own narrows the read of the last row further, $n standing for the project, and
	// is rows where it is empty. neighbours is the rows a named neighbour may be.
	rows, own, neighbours           string
	next, previous, last, neighbour string
	scoped, refuseUnkeyed           bool
}

// Compile the statements once for each source. Only last takes the project argument, after the
// row to leave out. No caller supplies SQL fragments.
func newKeySource(s keySource) keySource {
	key, id := s.key, s.id
	ascending, descending := key, key+" desc"
	for _, tie := range s.ties {
		ascending += ", " + tie
		descending += ", " + tie + " desc"
	}
	within := func(rows string) string {
		if rows == "" {
			return ""
		}
		return rows + " and "
	}
	own := cmp.Or(s.own, s.rows)
	s.scoped = strings.Contains(own, "$n")
	gap := `select ` + key + ` from ` + s.table + ` where ` + id + ` <> $1 and `
	s.next = gap + within(s.rows) + key + ` > $2::text and ($3::text = '' or ` + key + ` < $3::text) order by ` + ascending + ` limit 1`
	s.previous = gap + within(s.rows) + key + ` < $2::text order by ` + descending + ` limit 1`
	s.last = gap + within(strings.ReplaceAll(own, "$n", "$2")) + key + ` is not null order by ` + descending + ` limit 1`
	// Look for an eligible neighbour first. Only on a miss, check for a row of the same id
	// outside the collection. The priority lookup uses its (kind, id) primary key on a hit.
	joined := ""
	if s.neighbours != "" {
		joined = ` and ` + s.neighbours
	}
	s.neighbour = `select coalesce(` + key + `, ''), ` + id + ` is not null,
		case when ` + id + ` is null then exists (select 1 from ` + s.table + ` where ` + id + ` = $1) else false end
		from (values (1)) as input(dummy)
		left join ` + s.table + ` on ` + id + ` = $1` + joined
	return s
}

// The reads only a board move makes. Each takes every project and compares rows in the one order,
// so a row of another project with the same rank keeps its place by created_at and key; each read
// of the gap and of a run leaves the moved issue ($1) out.
const (
	// boardNeighboursStatement reads the two neighbours a move names, of any project, $1 after and
	// $2 before: whether each has a row, its rank, and whether after comes before before in the one
	// order.
	boardNeighboursStatement = `
		select a.key is not null, coalesce(a.rank, ''), b.key is not null, coalesce(b.rank, ''),
			coalesce((a.rank, a.created_at, a.key) < (b.rank, b.created_at, b.key), false)
		from (values (1)) as input(dummy)
		left join issues a on a.key = $1
		left join issues b on b.key = $2`
	// boardRunStatement reads an equal run: every issue of rank $2, from the issue $3 on in the one
	// order where $4 is true, and after it where $4 is false.
	boardRunStatement = `
		select i.key, i.project_key from issues i
		join issues u on u.key = $3
		where i.key <> $1 and i.rank = $2::text
			and ((i.rank, i.created_at, i.key) > (u.rank, u.created_at, u.key) or ($4::boolean and i.key = u.key))
		order by i.rank, i.created_at, i.key`
	// boardEqualBeforeStatement reads whether an issue of $2's rank comes before $2 in the one order.
	boardEqualBeforeStatement = `
		select exists (
			select 1 from issues i join issues u on u.key = $2
			where i.key <> $1 and i.rank = u.rank and (i.rank, i.created_at, i.key) < (u.rank, u.created_at, u.key)
		)`
	// boardRunWrite writes each run issue's new rank: $1 the keys, $2 their ranks.
	boardRunWrite = `
		update issues set rank = w.rank
		from unnest($1::text[], $2::text[]) as w(key, rank)
		where issues.key = w.key`
)

// Collection is the key source and advisory lock for one ordered collection.
type Collection struct {
	source  *keySource
	name    string
	project string
}

// Board is the issue board of one project: its own rank lock, and the place a new issue takes
// after the project's last issue. A move on it reads the one order of every project.
func Board(project string) Collection {
	return Collection{source: &boardSource, name: "project", project: project}
}

// PriorityList is the single priority order, which is shared by all projects.
func PriorityList() Collection {
	return Collection{source: &prioritySource, name: "priority"}
}

// Held proves that Lock or LockPlacement acquired the collection's advisory locks in tx. projects
// are the projects whose board rank locks it holds: the board's own, and on the equal path each
// project of the run.
type Held struct {
	collection Collection
	tx         pgx.Tx
	projects   []string
}

// Lock takes the collection's advisory lock until the transaction ends.
func Lock(ctx context.Context, tx pgx.Tx, collection Collection) (Held, error) {
	if collection.source == nil {
		return Held{}, errors.New("rank allocation requires a collection")
	}
	var take advisorystore.Take
	var projects []string
	if collection.source == &boardSource {
		take = advisorystore.LockIssueRank(collection.project)
		projects = []string{collection.project}
	} else {
		take = advisorystore.LockPriorityRank()
	}
	if _, err := take.Exec(ctx, tx); err != nil {
		return Held{}, fmt.Errorf("lock %s rank allocation: %w", collection.name, err)
	}
	return Held{collection: collection, tx: tx, projects: projects}, nil
}

// Queryer reads ranks without changing rows or acquiring locks: a transaction or a pool.
type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Place names the neighbours a row should land before and after. Nil means no bound on that
// side; an empty string is an invalid neighbour id, not an omitted one.
type Place struct {
	Before, After *string
}

var (
	ErrNeighbourIsSelf = errors.New("rank neighbour must name another row")
	ErrNoNeighbour     = errors.New("rank neighbour does not exist")
	// ErrNeighbourOutside is a neighbour the priority list does not hold. A board's neighbour may
	// be an issue of any project, so the board never answers it.
	ErrNeighbourOutside = errors.New("rank neighbour is outside the collection")
	ErrNeighbourUnkeyed = errors.New("rank neighbour has no key")
	ErrNotOrdered       = errors.New("rank neighbours are not ordered")
	// ErrPlacementChanged is AllocateMove's answer when the case or the equal run it reads under
	// the locks is not the placement its caller took the locks for: an issue joined or left the
	// run, or a neighbour's rank changed, between the read before the locks and the locks. The
	// caller rolls its transaction back and starts the move again from PlaceOnBoard.
	ErrPlacementChanged = errors.New("the move's placement changed before its rank locks were held")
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
	if collection.source == &boardSource {
		_, _, err := boardNeighbours(ctx, q, self, place)
		return err
	}
	_, _, err := bounds(ctx, q, collection, self, place)
	return err
}

// Allocate reads the gap and returns a key between its bounds. The caller must pass the
// transaction in which Lock returned held. Allocate does not take any locks of its own. On a
// board it writes self alone (AllocateMove with no run): a move whose neighbours share a rank,
// which rewrites their run, is ErrPlacementChanged here, and takes PlaceOnBoard, LockPlacement and
// AllocateMove instead.
func Allocate(ctx context.Context, q Queryer, held Held, self string, place Place) (string, error) {
	if held.tx == nil || q != held.tx {
		return "", errors.New("rank allocation requires the transaction holding the collection lock")
	}
	c := held.collection
	if c.source == &boardSource {
		if err := CheckNeighbours(ctx, q, c, self, place); err != nil {
			return "", err
		}
		move, err := AllocateMove(ctx, q, held, self, place, Placement{project: c.project})
		return move.Rank, err
	}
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

func next(ctx context.Context, q Queryer, c Collection, self, lower, upper string) (string, error) {
	return gapKey(q.QueryRow(ctx, c.source.next, self, lower, upper), upper)
}

func previousKey(ctx context.Context, q Queryer, c Collection, self, upper string) (string, error) {
	return gapKey(q.QueryRow(ctx, c.source.previous, self, upper), "")
}

func last(ctx context.Context, q Queryer, c Collection, self string) (string, error) {
	args := []any{self}
	if c.source.scoped {
		args = append(args, c.project)
	}
	return gapKey(q.QueryRow(ctx, c.source.last, args...), "")
}

func gapKey(row pgx.Row, fallback string) (string, error) {
	var key string
	err := row.Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	return key, err
}

// refuseSelf refuses a neighbour id that names no row other than self.
func refuseSelf(self, id string) error {
	if id == "" || id == self {
		return &NeighbourError{ID: id, Err: ErrNeighbourIsSelf}
	}
	return nil
}

func neighbour(ctx context.Context, q Queryer, c Collection, self, id string) (string, error) {
	if err := refuseSelf(self, id); err != nil {
		return "", err
	}
	var key string
	var inCollection, outside bool
	if err := q.QueryRow(ctx, c.source.neighbour, id).Scan(&key, &inCollection, &outside); err != nil {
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

// RunIssue is one issue of an equal run, and the project whose rank lock its rewrite takes.
type RunIssue struct {
	Key, Project string
}

// Placement is where a board move lands, as PlaceOnBoard reads it before the move's locks. Run is
// empty for a move that writes its own rank alone. On the equal path - two named neighbours of one
// rank, or one named neighbour whose issue next to it in the one order shares its rank - Run is
// every issue of that rank from the run's first issue on, in the one order and in every project,
// projects the writer may not see included, and the move rewrites each of their ranks.
type Placement struct {
	project string
	// value is the rank the run shares, and empty off the equal path.
	value string
	Run   []RunIssue
}

// Equal reports whether the move takes the equal path, rewriting the ranks of Run.
func (p Placement) Equal() bool { return len(p.Run) > 0 }

// Projects are the projects whose rank locks the move takes: the moved issue's own and each run
// issue's, each once, sorted by name. LockPlacement takes their keys in the order of the keys.
func (p Placement) Projects() []string {
	projects := make([]string, 1, 1+len(p.Run))
	projects[0] = p.project
	for _, issue := range p.Run {
		projects = append(projects, issue.Project)
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

// Rewrite is a run issue's new rank.
type Rewrite struct {
	Key, Project, Rank string
}

// Move is what a board move writes: the moved issue's rank, and on the equal path each run issue's
// new rank, in the run's order (WriteRun).
type Move struct {
	Rank string
	Run  []Rewrite
}

// gapRead is the read that bounds the moved issue's new rank.
type gapRead uint8

const (
	// gapLast is a move that names no neighbour: after the last issue of the board's own project.
	gapLast gapRead = iota
	// gapAfter is between lower and the smallest rank above it, below upper where upper is set.
	gapAfter
	// gapBefore is between the greatest rank below upper and upper.
	gapBefore
	// gapEqual is the equal path: between the run's rank and its first issue's new rank.
	gapEqual
)

// boardCase is the case of a board move, as one read of it finds it: before the locks
// (PlaceOnBoard) and again under them (AllocateMove).
type boardCase struct {
	Placement
	gap          gapRead
	lower, upper string
}

// placeBoard reads a board move's case. A move between neighbours of different ranks lands in the
// gap between them; one that names after alone lands after it, and one that names before alone
// before it, unless the issue next to that neighbour in the one order shares its rank. Then, as
// for two named neighbours of one rank, the move rewrites the run of that rank from before, or
// from the issue after the one named after, so that its issue lands directly next to the
// neighbours it names and every other issue keeps its place.
func placeBoard(ctx context.Context, q Queryer, project, self string, place Place) (boardCase, error) {
	c := boardCase{Placement: Placement{project: project}}
	if place.After == nil && place.Before == nil {
		return c, nil
	}
	after, before, err := boardNeighbours(ctx, q, self, place)
	if err != nil {
		return c, err
	}
	switch {
	case place.After != nil && place.Before != nil:
		// The neighbours are in the one order, so after's rank is at most before's.
		if after != before {
			c.gap, c.lower, c.upper = gapAfter, after, before
			return c, nil
		}
		c.value = after
		c.Run, err = boardRun(ctx, q, self, after, *place.Before, true)
	case place.After != nil:
		c.Run, err = boardRun(ctx, q, self, after, *place.After, false)
		if err == nil && len(c.Run) == 0 {
			c.gap, c.lower = gapAfter, after
			return c, nil
		}
		c.value = after
	default:
		var equal bool
		if err := q.QueryRow(ctx, boardEqualBeforeStatement, self, *place.Before).Scan(&equal); err != nil {
			return c, err
		}
		if !equal {
			c.gap, c.upper = gapBefore, before
			return c, nil
		}
		c.value = before
		c.Run, err = boardRun(ctx, q, self, before, *place.Before, true)
	}
	c.gap = gapEqual
	if err == nil && len(c.Run) == 0 {
		return c, ErrPlacementChanged
	}
	return c, err
}

// boardNeighbours reads the ranks of the neighbours place names, of any project, and refuses them
// in the order a move answers its refusals: after naming no other issue, after missing, before
// naming no other issue, before missing, and the two not in the one order.
func boardNeighbours(ctx context.Context, q Queryer, self string, place Place) (after, before string, err error) {
	if place.After == nil && place.Before == nil {
		return "", "", nil
	}
	var afterID, beforeID string
	if place.After != nil {
		afterID = *place.After
		if err := refuseSelf(self, afterID); err != nil {
			return "", "", err
		}
	}
	if place.Before != nil {
		beforeID = *place.Before
	}
	var afterFound, beforeFound, ordered bool
	if err := q.QueryRow(ctx, boardNeighboursStatement, afterID, beforeID).
		Scan(&afterFound, &after, &beforeFound, &before, &ordered); err != nil {
		return "", "", err
	}
	if place.After != nil && !afterFound {
		return "", "", &NeighbourError{ID: afterID, Err: ErrNoNeighbour}
	}
	if place.Before != nil {
		if err := refuseSelf(self, beforeID); err != nil {
			return "", "", err
		}
		if !beforeFound {
			return "", "", &NeighbourError{ID: beforeID, Err: ErrNoNeighbour}
		}
	}
	if place.After != nil && place.Before != nil && !ordered {
		return "", "", ErrNotOrdered
	}
	return after, before, nil
}

// boardRun reads the issues of rank value from the issue from on (from itself included) or after
// it, in the one order.
func boardRun(ctx context.Context, q Queryer, self, value, from string, including bool) ([]RunIssue, error) {
	rows, err := q.Query(ctx, boardRunStatement, self, value, from, including)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RunIssue])
}

// PlaceOnBoard reads, before any lock, where a move of self on project's board lands: the case,
// and on the equal path the run it rewrites (Placement). The caller takes the run's owner locks
// with its own, then LockPlacement's rank locks, and allocates under them (AllocateMove). It
// refuses what Allocate refuses, but a neighbour of another project.
func PlaceOnBoard(ctx context.Context, q Queryer, project, self string, place Place) (Placement, error) {
	c, err := placeBoard(ctx, q, project, self, place)
	return c.Placement, err
}

// ContendedError names the first unavailable rank key in ascending numeric key order.
// The caller must roll back the entire attempt before passing it to WaitRankLock.
type ContendedError struct {
	Project string
	Key     int64
}

func (e *ContendedError) Error() string {
	return fmt.Sprintf("rank lock %d of project %s is contended", e.Key, e.Project)
}

// LockPlacement takes the last advisory locks of a move. Ordinary moves keep Lock's blocking
// take. Equal-rank rewrites try the distinct numeric keys in ascending order, stop at the first
// one not granted, and return Held only when every key is granted. They never wait for rank locks
// while holding issue owners. On contention, roll back owners, dependency locks, granted rank
// locks and queued writes before waiting separately for the contended key. An attempt so holds
// only keys below the one it waits for: of two moves whose keys meet, the one that gets the
// lowest shared key gets each key after it, and the other waits for that key until the first
// ends, so each move finishes. The early older-process probe is a rollout refusal, not this
// safety rule.
func LockPlacement(ctx context.Context, tx pgx.Tx, placement Placement) (Held, error) {
	board := Board(placement.project)
	if !placement.Equal() {
		return Lock(ctx, tx, board)
	}
	projects := placement.Projects()
	rows, err := advisorystore.TryLockIssueRanks(projects).Query(ctx, tx)
	if err != nil {
		return Held{}, fmt.Errorf("try the rank allocation of projects %s: %w", strings.Join(projects, ", "), err)
	}
	defer rows.Close()
	var contended *ContendedError
	for rows.Next() {
		var project string
		var key int64
		var granted bool
		if err := rows.Scan(&project, &key, &granted); err != nil {
			return Held{}, err
		}
		if !granted && contended == nil {
			contended = &ContendedError{Project: project, Key: key}
		}
	}
	if err := rows.Err(); err != nil {
		return Held{}, err
	}
	if contended != nil {
		return Held{}, contended
	}
	return Held{collection: board, tx: tx, projects: projects}, nil
}

// WaitRankLock waits only for contended's existing issue-rank key in its own transaction, with
// no owner or dependency locks. The write attempt must already have rolled back. The request
// context bounds the wait; rollback releases the waiting transaction before the caller retries.
func WaitRankLock(ctx context.Context, pool *store.Pool, contended *ContendedError) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := advisorystore.LockIssueRank(contended.Project).Exec(ctx, tx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}

// AllocateMove reads the move's case again under held, the locks LockPlacement took for planned,
// and answers the moved issue's new rank and, on the equal path, each run issue's. A case or a run
// that is not planned's is ErrPlacementChanged. On the equal path, with v the run's rank and g the
// smallest rank above it ("" for none), the run takes Between(v, g), then each next issue
// Between(the one before, g), and the moved issue Between(v, the run's first new rank): every
// other issue keeps its place. It takes no lock of its own.
func AllocateMove(ctx context.Context, q Queryer, held Held, self string, place Place, planned Placement) (Move, error) {
	if held.tx == nil || q != held.tx || held.collection.source != &boardSource {
		return Move{}, errors.New("a board move requires the transaction holding the board's rank locks")
	}
	board := held.collection
	if planned.project != board.project {
		return Move{}, fmt.Errorf("a move planned on project %s allocates on project %s's board", planned.project, board.project)
	}
	c, err := placeBoard(ctx, q, board.project, self, place)
	if err != nil {
		var neighbour *NeighbourError
		if errors.As(err, &neighbour) || errors.Is(err, ErrNotOrdered) {
			return Move{}, ErrPlacementChanged
		}
		return Move{}, err
	}
	if c.value != planned.value || !slices.Equal(c.Run, planned.Run) {
		return Move{}, ErrPlacementChanged
	}
	for _, issue := range c.Run {
		if err := held.holds(issue.Project, issue.Key); err != nil {
			return Move{}, err
		}
	}
	var lower, upper string
	switch c.gap {
	case gapLast:
		lower, err = last(ctx, q, board, self)
	case gapAfter:
		lower = c.lower
		upper, err = next(ctx, q, board, self, c.lower, c.upper)
	case gapBefore:
		upper = c.upper
		lower, err = previousKey(ctx, q, board, self, c.upper)
	case gapEqual:
		var limit string
		if limit, err = next(ctx, q, board, self, c.value, ""); err != nil {
			return Move{}, err
		}
		move := Move{Run: make([]Rewrite, len(c.Run))}
		bound := c.value
		for i, issue := range c.Run {
			bound = rank.Between(bound, limit)
			move.Run[i] = Rewrite{Key: issue.Key, Project: issue.Project, Rank: bound}
		}
		move.Rank = rank.Between(c.value, move.Run[0].Rank)
		return move, nil
	}
	if err != nil {
		return Move{}, err
	}
	return Move{Rank: rank.Between(lower, upper)}, nil
}

// holds refuses the run issue key of project when held does not hold project's rank lock.
func (held Held) holds(project, key string) error {
	if !slices.Contains(held.projects, project) {
		return fmt.Errorf("rank allocation holds no rank lock of project %s, whose issue %s the move would rewrite", project, key)
	}
	return nil
}

// WriteRun writes each run issue's new rank (AllocateMove), in the transaction whose rank locks
// held names. It refuses a run issue of a project whose rank lock held does not hold.
func WriteRun(ctx context.Context, tx pgx.Tx, held Held, run []Rewrite) error {
	if held.tx == nil || tx != held.tx || held.collection.source != &boardSource {
		return errors.New("a run's ranks are written in the transaction holding the board's rank locks")
	}
	if len(run) == 0 {
		return nil
	}
	keys, ranks := make([]string, len(run)), make([]string, len(run))
	for i, rewrite := range run {
		keys[i], ranks[i] = rewrite.Key, rewrite.Rank
		if err := held.holds(rewrite.Project, rewrite.Key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, boardRunWrite, keys, ranks); err != nil {
		return fmt.Errorf("write the ranks of the run %s: %w", strings.Join(keys, ", "), err)
	}
	return nil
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
			order by n.rank, n.created_at, n.key
			limit 1
		), '')
	`
