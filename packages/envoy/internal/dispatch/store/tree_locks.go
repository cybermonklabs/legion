package store

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// DependencyTree is the lock of one issue tree. Root is the tree's root and ID the number of its lock.
type DependencyTree struct {
	ID   int32
	Root string
	Mode advisorystore.Mode
}

// LockDependencyGraph takes the deployment's lock of the dependency graph in mode. It waits in
// Postgres, and only tries while BeginInTurn opens the transaction.
func LockDependencyGraph(ctx context.Context, tx pgx.Tx, mode advisorystore.Mode) error {
	take := advisorystore.LockDeploymentIssueDependencies(mode)
	lock := AdvisoryLock{Key: "hashtext($1), 0", Arg: "dispatch-issue-dependencies-deployment"}
	return LockRegistered(ctx, tx, lock, take, mode)
}

// LockRegistered takes lock, the key of take, for tx's transaction: it sends take where BeginInTurn
// does not open the transaction, and there it only tries lock, and the registry notes take at its
// grant, timed from the write's first ask for it (advisorystore.Granted).
func LockRegistered(ctx context.Context, tx pgx.Tx, lock AdvisoryLock, take advisorystore.Take, mode advisorystore.Mode) error {
	takes := []advisorystore.Take{take}
	return lockTimed(ctx, tx, []turnLock{{advisory: lock}}, takes, takes, turnModeOf(mode), false)
}

// LockAdvisoriesLast takes the lock of key for each of args, exclusive, each of them Last. They are
// locks of the registry, which times and holds each one: as its take of waits where the write waits
// in Postgres, and as its take of tries where it only tries.
func LockAdvisoriesLast(ctx context.Context, tx pgx.Tx, key string, args []string, waits, tries []advisorystore.Take) error {
	return lockTimed(ctx, tx, advisoriesOf(AdvisoryLock{Key: key, Last: true}, args), waits, tries, turnExclusive, true)
}

func lockTimed(ctx context.Context, tx pgx.Tx, locks []turnLock, waits, tries []advisorystore.Take, mode turnMode, listed bool) error {
	turn := openingTurn(tx)
	if turn == nil {
		for _, take := range waits {
			if _, err := take.Exec(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	}
	return turn.takeTimed(ctx, tx, locks, tries, mode, listed)
}

// LockDependencyTrees takes the lock of each of trees, which stand in the order of their numbers. It
// waits as LockDependencyGraph does. A write that waits for trees takes all that it knows by then in
// the order of their numbers, so two writes that share trees never wait for each other.
func LockDependencyTrees(ctx context.Context, tx pgx.Tx, trees []DependencyTree) error {
	if len(trees) == 0 {
		return nil
	}
	turn := openingTurn(tx)
	if turn == nil {
		var takes advisorystore.Batch
		batch := &pgx.Batch{}
		for _, tree := range trees {
			takes.Queue(batch, advisorystore.LockDependencyTree(tree.Root, tree.Mode))
		}
		return takes.Send(ctx, tx, batch).Close()
	}
	for _, mode := range []turnMode{turnExclusive, turnShared} {
		var locks []turnLock
		var takes []advisorystore.Take
		for _, tree := range trees {
			if turnModeOf(tree.Mode) == mode {
				locks = append(locks, turnLock{advisory: AdvisoryLock{
					Space: advisorystore.DependencyTreeLockNamespace, Key: "$1::text::int4", Arg: strconv.Itoa(int(tree.ID)),
				}})
				takes = append(takes, advisorystore.LockDependencyTree(tree.Root, tree.Mode))
			}
		}
		if len(locks) == 0 {
			continue
		}
		if err := turn.takeTimed(ctx, tx, locks, takes, mode, true); err != nil {
			return err
		}
	}
	return nil
}

func (t *turnTx) takeTimed(ctx context.Context, tx pgx.Tx, locks []turnLock, takes []advisorystore.Take, mode turnMode, listed bool) error {
	w, now := t.writer, time.Now()
	if w.asked == nil {
		w.asked = map[turnLock]time.Time{}
	}
	for _, lock := range locks {
		if _, waited := w.asked[lock]; !waited {
			w.asked[lock] = now
		}
	}
	if err := t.take(ctx, tx, locks, mode, listed, nil); err != nil {
		return err
	}
	for index, lock := range locks {
		advisorystore.Granted(ctx, pgxConnOf(tx), w.asked[lock], takes[index])
		delete(w.asked, lock)
	}
	return nil
}

func turnModeOf(mode advisorystore.Mode) turnMode {
	if mode == advisorystore.Shared {
		return turnShared
	}
	return turnExclusive
}
