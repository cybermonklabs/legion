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
	roundLimit = 3
	treeLimit  = 1024

	deploymentMode = advisorystore.Shared
)

// Write names the trees a write changes and reads, by an issue of each. NewRoots are issues that the
// write leaves with no parent: each becomes the root of a tree of its own. TreesAlone is a write that
// changes what a tree's readers read and no edge of the graph, so it takes no deployment lock. Walk
// reads all that the write's checks will read. It runs once without locks and once in each round. The
// locks of its last run stay, so only what that run read may decide the write.
type Write struct {
	Exclusive, Shared []string
	NewRoots          []string
	TreesAlone        bool
	Again             func(ctx context.Context, tx pgx.Tx) (Write, error)
	Walk              func(ctx context.Context, tx pgx.Tx, holder Holder) error
}

// ConflictError is a write that found the graph changed under it: in each of its rounds, or by an
// issue that its last round looked for and did not find. Trees are the trees that it did not hold as
// it must, each by its root or by the issue that it did not find, and Needed is how many trees a next
// round would have taken.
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
type TooManyError struct{ Rounds, Trees int }

func (e *TooManyError) Error() string {
	return fmt.Sprintf("a dependency write reads %d issue trees, more than %d", e.Trees, treeLimit)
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
func Lock(ctx context.Context, tx pgx.Tx, write Write) (*Trees, error) {
	if !write.TreesAlone {
		if _, err := advisorystore.LockDeploymentIssueDependencies(deploymentMode).Exec(ctx, tx); err != nil {
			return nil, err
		}
	}
	named := write.named(ctx)
	wanted := maps.Clone(named)
	if write.Walk != nil {
		if err := write.Walk(ctx, tx, wanted); err != nil {
			return nil, err
		}
	}
	for round := 1; ; round++ {
		trees, missed, err := runRound(ctx, tx, write, named, wanted)
		if many, ok := errors.AsType[*TooManyError](err); ok {
			many.Rounds = round
		}
		if err != nil {
			return nil, err
		}
		if len(missed.needs) == 0 {
			trees.tx, trees.Rounds = tx, round
			return trees, nil
		}
		if round == roundLimit {
			next, _, err := locksOf(ctx, tx, missed.read)
			if err != nil {
				return nil, err
			}
			return nil, &ConflictError{Rounds: round, Trees: missed.trees(), Needed: len(next)}
		}
		wanted = missed.read
	}
}

func runRound(ctx context.Context, tx pgx.Tx, write Write, named, wanted needs) (*Trees, misses, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, misses{}, err
	}
	missed := misses{read: needs{}, needs: needs{}, roots: map[string]struct{}{}}
	trees, err := lockRound(ctx, savepoint, wanted)
	if err == nil {
		err = missed.judge(ctx, trees, named)
	}
	if err == nil && write.Walk != nil {
		err = write.Walk(ctx, savepoint, roundHolder{trees, missed})
	}
	if err != nil || len(missed.needs) != 0 {
		if undone := savepoint.Rollback(ctx); err == nil {
			err = undone
		}
		return nil, missed, err
	}
	return trees, missed, savepoint.Commit(ctx)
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
		return nil, &TooManyError{Trees: len(locks)}
	}
	trees := &Trees{tx: tx, held: make(map[int32]advisorystore.Mode, len(locks)), read: map[string]struct{}{}, absent: map[string]struct{}{}}
	for issue := range wanted {
		if _, exists := roots[issue]; !exists {
			trees.absent[issue] = struct{}{}
		}
	}
	var takes advisorystore.Batch
	batch := &pgx.Batch{}
	for _, id := range slices.Sorted(maps.Keys(locks)) {
		takes.Queue(batch, advisorystore.LockDependencyTree(locks[id].root, locks[id].mode))
		trees.held[id] = locks[id].mode
	}
	if batch.Len() == 0 {
		return trees, nil
	}
	return trees, takes.Send(ctx, tx, batch).Close()
}

type misses struct {
	read, needs needs
	roots       map[string]struct{}
}

func (m misses) trees() []string { return slices.Sorted(maps.Keys(m.roots)) }

func (m misses) judge(ctx context.Context, trees *Trees, wanted needs) error {
	m.read.addAll(wanted)
	unheld, err := trees.unheld(ctx, wanted)
	for issue, at := range unheld {
		m.needs.add(issue, wanted[issue])
		m.roots[at.root] = struct{}{}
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
