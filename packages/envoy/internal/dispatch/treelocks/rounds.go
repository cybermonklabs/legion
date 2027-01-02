package treelocks

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const (
	// RoundLimit is how often a write looks for its trees before another write's changes refuse it.
	RoundLimit = 3

	treeLimit = 1024
)

// Named are the issues whose trees a write takes: exclusive where it changes the tree, and shared
// where it only reads it. NewRoots are issues that the write leaves with no parent: each becomes the
// root of a tree of its own.
type Named struct {
	Exclusive, Shared []string
	NewRoots          []string
}

// Write is a write's trees. Walk reads all that the write's checks will read. It runs once without
// locks and once in each round. The locks of its last run stay, so only what that run read may decide
// the write. Again is for a write that takes the issues it names from the graph and not from its
// request: it reads them once more, in each round before the walk. Creates is a write that adds an issue
// to a tree and changes nothing else of it, so it can hold that tree shared.
type Write struct {
	Named
	Creates bool
	Again   func(ctx context.Context, tx pgx.Tx) (Named, error)
	Walk    func(ctx context.Context, tx pgx.Tx, holder Holder) error
}

// Cost is what the locks of a write took: the rounds that it ran, the one that ended it included, and
// how many trees it needed at its last count. A write that failed before its first count cost nothing.
type Cost struct{ Rounds, Trees int }

// ErrTooManyTrees is a write that would lock more issue trees than one write may.
var ErrTooManyTrees = fmt.Errorf("a dependency write reads more than %d issue trees", treeLimit)

// ConflictError is a write that found the graph changed under it: in each of its rounds, or by an
// issue that its last round looked for and did not find. Trees are the trees that it did not hold as
// it must, each by its root or by the issue that it did not find, and for a last round over the limit
// the trees that its two readings do not share.
type ConflictError struct {
	Rounds int
	Trees  []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the issue trees of a dependency write changed in each of %d rounds of locks: %s", e.Rounds, strings.Join(e.Trees, ", "))
}

type need struct {
	mode    advisorystore.Mode
	newRoot bool
}

type needs map[string]need

func (n needs) add(issue string, more need) {
	held := n[issue]
	if held.mode != advisorystore.Exclusive {
		held.mode = more.mode
	}
	held.newRoot = held.newRoot || more.newRoot
	n[issue] = held
}

func (n needs) addAll(more needs) {
	for issue, need := range more {
		n.add(issue, need)
	}
}

// Hold makes a walk that holds no lock yet note what it reads.
func (n needs) Hold(_ context.Context, issues []string) error {
	n.addAll(shared(issues))
	return nil
}

func shared(issues []string) needs {
	all := make(needs, len(issues))
	for _, issue := range issues {
		all[issue] = need{mode: advisorystore.Shared}
	}
	return all
}

func (n Named) needs(ctx context.Context) needs {
	named := shared(n.Shared)
	for _, issue := range n.Exclusive {
		named.add(issue, need{mode: changedMode(ctx, issue)})
	}
	for _, issue := range n.NewRoots {
		named.add(issue, need{mode: changedMode(ctx, issue), newRoot: true})
	}
	return named
}

func (w Write) readAgain(ctx context.Context, tx pgx.Tx) (needs, error) {
	if w.Again == nil {
		return w.needs(ctx), nil
	}
	named, err := w.Again(ctx, tx)
	if err != nil {
		return nil, err
	}
	return named.needs(ctx), nil
}

func (w Write) walk(ctx context.Context, tx pgx.Tx, holder Holder) error {
	if w.Walk == nil {
		return nil
	}
	return w.Walk(ctx, tx, holder)
}

func changedMode(ctx context.Context, issue string) advisorystore.Mode {
	return modeUnderFault(ctx, issue, advisorystore.Exclusive)
}

// Lock takes the trees of write, and answers them held until the end of tx, with what they cost,
// which a write that fails has too. An issue that the write names and that does not exist has no tree
// to take.
//
// It takes the locks in rounds, each in a savepoint: it reads which trees the issues are in, waits
// for those trees in the order of their lock ids, and reads the write's issues again under them. A
// tree that the second read needs and the round does not hold ends the round, which frees its
// locks. The next round takes the trees of all that this second read needed, held or not, and no
// others: a tree that the write no longer reads must not count towards the limit. So a write never
// waits for a tree while it holds a later one. The third miss is a ConflictError.
//
// It marks tx as Mark does once a round held all.
//
// The count of a round can mix two states of the graph, so a round over the limit reads all again
// without the locks of trees. The same trees are ErrTooManyTrees, and other trees are a miss.
func Lock(ctx context.Context, tx pgx.Tx, write Write) (*Trees, Cost, error) {
	var cost Cost
	wanted := write.needs(ctx)
	if err := write.walk(ctx, tx, wanted); err != nil {
		return nil, cost, err
	}
	for round := 1; ; round++ {
		roots, err := wanted.roots(ctx, tx)
		if err == nil || round > 1 {
			cost.Rounds = round
		}
		if err != nil {
			return nil, cost, err
		}
		locks := locksOf(wanted, roots)
		cost.Trees = len(locks)
		var trees *Trees
		var missed misses
		if len(locks) > treeLimit {
			if missed, err = write.countAgain(ctx, tx, locks); err == nil && len(missed.roots) == 0 {
				err = ErrTooManyTrees
			}
		} else {
			trees, missed, err = runRound(ctx, tx, write, wanted, roots, locks)
		}
		if err != nil {
			return nil, cost, err
		}
		if len(missed.roots) == 0 {
			if err := Mark(ctx, tx, write.Creates); err != nil {
				return nil, cost, err
			}
			trees.tx, trees.rounds = tx, round
			return trees, cost, nil
		}
		wanted = missed.read
		if round == RoundLimit {
			if roots, err = wanted.roots(ctx, tx); err != nil {
				return nil, cost, err
			}
			cost.Trees = len(locksOf(wanted, roots))
			return nil, cost, &ConflictError{Rounds: round, Trees: missed.trees()}
		}
	}
}

// Mark tells the database that the write of tx holds the issue trees that it changes: shared for one
// that only creates an issue, which can need no tree at all, and exclusive for any other. Its commit then
// stores what it changes for priority_members and issue_resolved beside the writes of other trees. The
// database tries those locks itself (dependency_trees_hold), and ends a write that lacks one with
// SQLSTATE 40001. A transaction that did both keeps the stronger mark.
func Mark(ctx context.Context, tx pgx.Tx, creates bool) error {
	_, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks',
		case when $1 and pg_catalog.current_setting('dispatch.dependency_locks', true) is distinct from 'tree' then 'created' else 'tree' end, true)`, creates)
	return err
}

func runRound(
	ctx context.Context, tx pgx.Tx, write Write, wanted needs, roots map[string]treeRoot, locks map[int32]treeLock,
) (*Trees, misses, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, misses{}, err
	}
	trees, missed := NoTrees(savepoint), misses{read: needs{}, roots: map[string]struct{}{}}
	for issue := range wanted {
		if _, exists := roots[issue]; !exists {
			trees.absent[issue] = struct{}{}
		}
	}
	if err = trees.take(ctx, locks); err == nil {
		err = write.judge(ctx, savepoint, roundHolder{trees, missed})
	}
	if err != nil || len(missed.roots) != 0 {
		if undone := savepoint.Rollback(ctx); err == nil {
			err = undone
		}
		return nil, missed, err
	}
	return trees, missed, savepoint.Commit(ctx)
}

func (w Write) judge(ctx context.Context, tx pgx.Tx, holder roundHolder) error {
	named, err := w.readAgain(ctx, tx)
	if err != nil {
		return err
	}
	if err := holder.missed.judge(ctx, holder.trees, named); err != nil {
		return err
	}
	return w.walk(ctx, tx, holder)
}

func (w Write) countAgain(ctx context.Context, tx pgx.Tx, before map[int32]treeLock) (misses, error) {
	wanted, err := w.readAgain(ctx, tx)
	if err != nil {
		return misses{}, err
	}
	if err := w.walk(ctx, tx, wanted); err != nil {
		return misses{}, err
	}
	roots, err := wanted.roots(ctx, tx)
	if err != nil {
		return misses{}, err
	}
	locks, changed := locksOf(wanted, roots), misses{read: wanted, roots: map[string]struct{}{}}
	changed.unshared(locks, before)
	changed.unshared(before, locks)
	return changed, nil
}

type treeLock struct {
	root string
	mode advisorystore.Mode
}

func (n needs) roots(ctx context.Context, tx pgx.Tx) (map[string]treeRoot, error) {
	return readRoots(ctx, tx, slices.Collect(maps.Keys(n)))
}

func locksOf(wanted needs, roots map[string]treeRoot) map[int32]treeLock {
	locks := map[int32]treeLock{}
	add := func(id int32, root string, mode advisorystore.Mode) {
		if locks[id].mode != advisorystore.Exclusive {
			locks[id] = treeLock{root, mode}
		}
	}
	for issue, at := range roots {
		add(at.id, at.root, wanted[issue].mode)
		if wanted[issue].newRoot {
			add(at.ownID, issue, wanted[issue].mode)
		}
	}
	return locks
}

func (t *Trees) take(ctx context.Context, locks map[int32]treeLock) error {
	takes := make([]store.DependencyTree, 0, len(locks))
	for _, id := range slices.Sorted(maps.Keys(locks)) {
		takes = append(takes, store.DependencyTree{ID: id, Root: locks[id].root, Mode: locks[id].mode})
		t.held[id] = locks[id].mode
	}
	return store.LockDependencyTrees(ctx, t.tx, takes)
}

type misses struct {
	read  needs
	roots map[string]struct{}
}

func (m misses) trees() []string { return slices.Sorted(maps.Keys(m.roots)) }

func (m misses) unshared(locks, others map[int32]treeLock) {
	for id, lock := range locks {
		if _, both := others[id]; !both {
			m.roots[lock.root] = struct{}{}
		}
	}
}

func (m misses) judge(ctx context.Context, trees *Trees, wanted needs) error {
	m.read.addAll(wanted)
	unheld, err := trees.unheld(ctx, wanted)
	for _, root := range rootsOf(unheld) {
		m.roots[root] = struct{}{}
	}
	return err
}

type roundHolder struct {
	trees  *Trees
	missed misses
}

func (h roundHolder) Hold(ctx context.Context, issues []string) error {
	return h.missed.judge(ctx, h.trees, shared(issues))
}
