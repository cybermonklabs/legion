//go:build testhooks

package treelocks

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (g graph) anotherServer() graph {
	g.t.Helper()
	opened, err := pgxpool.NewWithConfig(context.Background(), g.pool.Config())
	if err != nil {
		g.t.Fatalf("open the pool of another server: %v", err)
	}
	g.t.Cleanup(opened.Close)
	return graph{g.t, store.NewPool(opened)}
}

func (g graph) inTurn(writes ...Write) (pgx.Tx, error) {
	return g.pool.BeginInTurn(g.t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, write := range writes {
			if _, _, err := Lock(ctx, tx, write); err != nil {
				return err
			}
		}
		return nil
	})
}

type turnBegun struct {
	tx  pgx.Tx
	err error
}

func (g graph) startInTurn(writes ...Write) <-chan turnBegun {
	begun := make(chan turnBegun, 1)
	go func() {
		tx, err := g.inTurn(writes...)
		begun <- turnBegun{tx, err}
	}()
	return begun
}

func (g graph) hasTurn(begun <-chan turnBegun, what string) pgx.Tx {
	g.t.Helper()
	got := testwait.Receive(g.t, what, begun)
	if got.err != nil {
		g.t.Fatalf("%s: %v", what, got.err)
	}
	g.t.Cleanup(func() { _ = got.tx.Rollback(context.Background()) })
	return got.tx
}

func (g graph) awaitWaiting(inLine, inMemory int) {
	g.t.Helper()
	testwait.Until(g.t, fmt.Sprintf("%d writes to stand in Postgres's line and %d to wait in memory", inLine, inMemory), func() (string, bool) {
		line, memory := g.pool.WritersWaitingForTest()
		return fmt.Sprintf("%d in line, %d in memory", line, memory), line == inLine && memory == inMemory
	})
}

func TestWritesBehindOneTreeWaitWithOneConnection(t *testing.T) {
	t.Parallel()
	const writes = 12
	g := openGraph(t)
	root := g.byLock(1)[0]
	g.root(root)
	holder := g.holding(root)
	begun := make([]<-chan turnBegun, writes)
	for i := range begun {
		begun[i] = g.startInTurn(Write{Named: Named{Exclusive: []string{root}}})
	}
	g.awaitWaiting(1, writes-1)
	if held := g.pool.Stat().AcquiredConns(); held != 2 {
		t.Errorf("%d connections are in use, want the holder's and that of the one write in line", held)
	}
	g.commit(holder)
	var ended sync.WaitGroup
	for _, one := range begun {
		ended.Go(func() {
			got := <-one
			if got.err == nil {
				got.err = got.tx.Commit(t.Context())
			}
			if got.err != nil {
				t.Errorf("a write that waited for the tree: %v", got.err)
			}
		})
	}
	testwait.Returns(t, "each write to have its turn", ended.Wait)
}

func TestReadersOfOneTreeWorkTogether(t *testing.T) {
	t.Parallel()
	g := openGraph(t)
	root := g.byLock(1)[0]
	g.root(root)
	read := Write{Named: Named{Shared: []string{root}}}
	first := g.hasTurn(g.startInTurn(read), "the first reader of the tree")
	second := g.hasTurn(g.startInTurn(read), "the second reader, beside the first")
	changes := g.startInTurn(Write{Named: Named{Exclusive: []string{root}}})
	g.awaitWaiting(0, 1)
	g.commit(first)
	g.commit(second)
	g.commit(g.hasTurn(changes, "the write that changes the tree, once no reader works"))
}

func TestAWriteHoldsNoLaterTreeWhileItWaitsForAnEarlierOne(t *testing.T) {
	t.Parallel()
	g := openGraph(t)
	trees := g.byLock(2)
	g.root(trees...)
	earlier, later := trees[0], trees[1]
	holder := g.holding(earlier)
	waits := g.startInTurn(Write{Named: Named{Exclusive: []string{later}}}, Write{Named: Named{Exclusive: []string{earlier}}})
	g.awaitWaiting(1, 0)
	probe := g.begin()
	var free bool
	if err := probe.QueryRow(t.Context(), `select pg_try_advisory_xact_lock($1, hashtext($2))`, advisorystore.DependencyTreeLockNamespace, later).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Error("the write holds the later tree while it waits for the earlier one")
	}
	g.commit(probe)
	g.commit(holder)
	g.commit(g.hasTurn(waits, "the write of both trees"))
}

func TestServersThatLearnTheirTreesInOtherOrdersNeverStopEachOther(t *testing.T) {
	t.Parallel()
	g := openGraph(t)
	trees := g.byLock(4)
	g.root(trees...)
	var done sync.WaitGroup
	for server, on := range []graph{g.anotherServer(), g.anotherServer()} {
		for worker := range 4 {
			done.Go(func() {
				random := rand.New(rand.NewPCG(uint64(server), uint64(worker)))
				for range 25 {
					var picked []string
					var writes []Write
					for _, tree := range random.Perm(len(trees))[:3] {
						picked = append(picked, trees[tree])
						writes = append(writes, Write{Named: Named{Exclusive: []string{trees[tree]}}})
					}
					tx, err := on.inTurn(writes...)
					if err == nil {
						err = tx.Commit(t.Context())
					}
					if err != nil {
						t.Errorf("a write of the trees %v in server %d: %v", picked, server, err)
						return
					}
				}
			})
		}
	}
	testwait.Returns(t, "each write of both servers to end", done.Wait)
}
