package treelocks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const (
	// RoundLimit is how often a write looks for its trees before another write's changes refuse it.
	RoundLimit = 3

	treeLimit = 1024

	deploymentMode = advisorystore.Shared
)

// Write names the trees a write changes and reads, by an issue of each. NewRoots are issues that the
// write leaves with no parent: each becomes the root of a tree of its own. TreesAlone is a write that
// changes what a tree's readers read and no edge of the graph, so it takes no deployment lock. Walk
// reads all that the write's checks will read. It runs once without locks and once in each round. The
// locks of its last run stay, so only what that run read may decide the write. Again is for a write
// that takes the issues it names from the graph and not from its request: it reads them once more, in
// each round before the walk.
type Write struct {
	Exclusive, Shared []string
	NewRoots          []string
	TreesAlone        bool
	Again             func(ctx context.Context, tx pgx.Tx) (Write, error)
	Walk              func(ctx context.Context, tx pgx.Tx, holder Holder) error
}

// ConflictError is a write that found the graph changed under it: in each of its rounds, or by an
// issue that its last round looked for and did not find. Trees are the trees that it did not hold as
// it must, each by its root or by the issue that it did not find, and for a last round over the limit
// the trees that its two readings do not share. Needed is how many trees a next round would have taken.
type ConflictError struct {
	Rounds int
	Trees  []string
	Needed int
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("the issue trees of a dependency write changed in each of %d rounds of locks: %s", e.Rounds, strings.Join(e.Trees, ", "))
}

// TooManyError is a write that would lock more issue trees than one write may. Rounds is the round
// that found so many.
type TooManyError struct {
	Rounds, Trees int

	locks map[int32]treeLock
}

func (e *TooManyError) Error() string {
	return fmt.Sprintf("a dependency write reads %d issue trees, more than %d", e.Trees, treeLimit)
}

// FailedError is a write that failed after a round had counted its trees: at the wait for one of them,
// at a read under them, or in Again or Walk. Rounds is the round that failed, Trees is the last count,
// and Err is the failure itself.
type FailedError struct {
	Rounds, Trees int
	Err           error
}

func (e *FailedError) Error() string {
	return fmt.Sprintf("round %d of the locks of %d issue trees: %v", e.Rounds, e.Trees, e.Err)
}

func (e *FailedError) Unwrap() error { return e.Err }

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

func (w Write) named(ctx context.Context) needs {
	named := shared(w.Shared)
	for _, issue := range w.Exclusive {
		named.add(issue, need{mode: changedMode(ctx, issue)})
	}
	for _, issue := range w.NewRoots {
		named.add(issue, need{mode: changedMode(ctx, issue), newRoot: true})
	}
	return named
}

func (w Write) readAgain(ctx context.Context, tx pgx.Tx) (needs, error) {
	if w.Again != nil {
		again, err := w.Again(ctx, tx)
		if err != nil {
			return nil, err
		}
		w = again
	}
	return w.named(ctx), nil
}

func (w Write) walk(ctx context.Context, tx pgx.Tx, holder Holder) error {
	if w.Walk == nil {
		return nil
	}
	return w.Walk(ctx, tx, holder)
}

func changedMode(ctx context.Context, issue string) advisorystore.Mode {
	if sharedByFault(ctx, issue) {
		return advisorystore.Shared
	}
	return advisorystore.Exclusive
}

// Lock takes the deployment's dependency lock and then the trees of write, and answers them held
// until the end of tx. An issue that the write names and that does not exist has no tree to take.
//
// It takes the locks in rounds, each in a savepoint: it reads which trees the issues are in, waits
// for those trees in the order of their lock ids, and reads the write's issues again under them. A
// tree that the second read needs and the round does not hold ends the round, which frees its
// locks. The next round takes the trees of all that this second read needed, held or not, and no
// others: a tree that the write no longer reads must not count towards the limit. So a write never
// waits for a tree while it holds a later one. The third miss is a ConflictError.
//
// The count of a round can mix two states of the graph, so a round over the limit reads all again
// without the locks of trees. The same trees are a TooManyError, and other trees are a miss.
func Lock(ctx context.Context, tx pgx.Tx, write Write) (*Trees, error) {
	if !write.TreesAlone && RoundLimit == 0 {
		if _, err := advisorystore.LockDeploymentIssueDependencies(deploymentMode).Exec(ctx, tx); err != nil {
			return nil, err
		}
	}
	wanted := write.named(ctx)
	if err := write.walk(ctx, tx, wanted); err != nil {
		return nil, err
	}
	counted, needed := false, 0
	for round := 1; ; round++ {
		trees, missed, err := runRound(ctx, tx, write, wanted)
		if trees != nil {
			counted, needed = true, trees.Count()
		}
		if many, ok := errors.AsType[*TooManyError](err); ok {
			many.Rounds, counted, needed = round, true, many.Trees
			missed, err = write.countAgain(ctx, tx, many)
			if err == nil && len(missed.roots) == 0 {
				return nil, many
			}
		}
		var next map[int32]treeLock
		if err == nil && len(missed.roots) != 0 && round == RoundLimit {
			next, _, err = locksOf(ctx, tx, missed.read)
		}
		switch {
		case err != nil && counted:
			return nil, &FailedError{Rounds: round, Trees: needed, Err: err}
		case err != nil:
			return nil, err
		case len(missed.roots) == 0:
			trees.tx, trees.Rounds = tx, round
			return trees, nil
		case round == RoundLimit:
			return nil, &ConflictError{Rounds: round, Trees: missed.trees(), Needed: len(next)}
		}
		wanted = missed.read
	}
}

func runRound(ctx context.Context, tx pgx.Tx, write Write, wanted needs) (*Trees, misses, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, misses{}, err
	}
	missed := misses{read: needs{}, roots: map[string]struct{}{}}
	trees, err := lockRound(ctx, savepoint, wanted)
	if err == nil {
		err = write.judge(ctx, savepoint, roundHolder{trees, missed})
	}
	if err != nil || len(missed.roots) != 0 {
		if undone := savepoint.Rollback(ctx); err == nil {
			err = undone
		}
		return trees, missed, err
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

func (w Write) countAgain(ctx context.Context, tx pgx.Tx, many *TooManyError) (misses, error) {
	wanted, err := w.readAgain(ctx, tx)
	if err != nil {
		return misses{}, err
	}
	if err := w.walk(ctx, tx, wanted); err != nil {
		return misses{}, err
	}
	locks, _, err := locksOf(ctx, tx, wanted)
	if err != nil {
		return misses{}, err
	}
	changed := misses{read: wanted, roots: map[string]struct{}{}}
	changed.unshared(locks, many.locks)
	changed.unshared(many.locks, locks)
	return changed, nil
}

type treeLock struct {
	root string
	mode advisorystore.Mode
}

func locksOf(ctx context.Context, tx pgx.Tx, wanted needs) (map[int32]treeLock, map[string]treeRoot, error) {
	roots, err := readRoots(ctx, tx, slices.Collect(maps.Keys(wanted)))
	if err != nil {
		return nil, nil, err
	}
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
	return locks, roots, nil
}

func lockRound(ctx context.Context, tx pgx.Tx, wanted needs) (*Trees, error) {
	locks, roots, err := locksOf(ctx, tx, wanted)
	if err != nil {
		return nil, err
	}
	if len(locks) > treeLimit {
		return nil, &TooManyError{Trees: len(locks), locks: locks}
	}
	trees := NoTrees(tx)
	for issue := range wanted {
		if _, exists := roots[issue]; !exists {
			trees.absent[issue] = struct{}{}
		}
	}
	var takes advisorystore.Batch
	batch := &pgx.Batch{}
	for _, id := range slices.Sorted(maps.Keys(locks)) {
		if RoundLimit == 0 {
			takes.Queue(batch, advisorystore.LockDependencyTree(locks[id].root, locks[id].mode))
		}
		trees.held[id] = locks[id].mode
	}
	if batch.Len() == 0 {
		return trees, nil
	}
	return trees, takes.Send(ctx, tx, batch).Close()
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
