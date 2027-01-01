package treelocks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	exclusiveLock = "ExclusiveLock"
	sharedLock    = "ShareLock"
)

type graph struct {
	t    *testing.T
	pool *store.Pool
}

func openGraph(t *testing.T) graph {
	g := graph{t, storetest.Open(t).Pool}
	g.exec(`insert into projects (key, name, default_assignee) values ('LEG', 'LEG', 'alice') on conflict do nothing`)
	return g
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (g graph) exec(sql string, args ...any) { g.execOn(g.pool, sql, args...) }

func (g graph) execOn(q execer, sql string, args ...any) {
	g.t.Helper()
	if _, err := q.Exec(g.t.Context(), sql, args...); err != nil {
		g.t.Fatal(err)
	}
}

func (g graph) byLock(n int) []string {
	g.t.Helper()
	var keys []string
	if err := g.pool.QueryRow(g.t.Context(), `
		select array_agg(key order by pg_catalog.hashtext(key)) from (select 'LEG-' || n as key from generate_series(1, $1) n) free
	`, n).Scan(&keys); err != nil {
		g.t.Fatal(err)
	}
	return keys
}

func (g graph) root(keys ...string) {
	g.t.Helper()
	for _, key := range keys {
		g.child(key, "")
	}
}

func (g graph) child(key, parent string) {
	g.t.Helper()
	_, number, _ := strings.Cut(key, "-")
	g.exec(childSQL, key, number, parent)
}

const (
	childSQL = `insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		values ($1, 'LEG', $2::int, $1, 'todo', '{"kind":"user","id":"alice"}', 'U' || $2, nullif($3, ''))`
	moveSQL  = `update issues set parent_key = $2 where key = $1`
	blockSQL = `insert into issue_links (issue_key, target_key, kind) values ($1, $2, 'blocked_by')`
)

func walkBlockers(issue string) func(context.Context, pgx.Tx, Holder) error {
	return func(ctx context.Context, tx pgx.Tx, holder Holder) error {
		for level := []string{issue}; len(level) != 0; {
			if err := holder.Hold(ctx, level); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `select target_key from issue_links where issue_key = any($1) and kind = 'blocked_by'`, level)
			if err != nil {
				return err
			}
			if level, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
		}
		return nil
	}
}

func (g graph) begin() pgx.Tx {
	g.t.Helper()
	tx, err := g.pool.Begin(g.t.Context())
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (g graph) holding(roots ...string) pgx.Tx {
	g.t.Helper()
	tx := g.begin()
	for _, root := range roots {
		if _, err := advisorystore.LockDependencyTree(root, advisorystore.Exclusive).Exec(g.t.Context(), tx); err != nil {
			g.t.Fatal(err)
		}
	}
	return tx
}

func (g graph) commit(tx pgx.Tx) {
	g.t.Helper()
	if err := tx.Commit(g.t.Context()); err != nil {
		g.t.Fatal(err)
	}
}

type locked struct {
	trees *Trees
	err   error
}

type writer struct {
	graph
	tx       pgx.Tx
	pid      uint32
	answered chan locked
}

func (g graph) writer() writer {
	g.t.Helper()
	tx := g.begin()
	return writer{g, tx, store.BackendPID(tx), make(chan locked, 1)}
}

func (w writer) lock(write Write) {
	go func() {
		trees, err := Lock(w.t.Context(), w.tx, write)
		w.answered <- locked{trees, err}
	}()
}

func (w writer) waitsBehind(holder pgx.Tx) {
	w.t.Helper()
	if early, answered := storetest.WaitForQueuedBehind(w.t, holder, w.pid, w.answered); answered {
		w.t.Fatalf("the write took its trees (%+v, %v), want it to wait for a held one", early.trees, early.err)
	}
}

func (w writer) trees() *Trees {
	w.t.Helper()
	got := testwait.Receive(w.t, "the write's locks", w.answered)
	if got.err != nil {
		w.t.Fatal(got.err)
	}
	return got.trees
}

func (w writer) lockNow(write Write) *Trees {
	w.t.Helper()
	w.lock(write)
	return w.trees()
}

func (w writer) requireHeld(want map[string]string) {
	w.t.Helper()
	held := map[uint32]string{}
	rows, err := w.pool.Query(w.t.Context(), `
		select objid, mode from pg_locks
		where locktype = 'advisory' and classid = $1::bigint and objsubid = 2 and granted and pid = $2
	`, advisorystore.DependencyTreeLockNamespace, w.pid)
	if err != nil {
		w.t.Fatal(err)
	}
	var id uint32
	var mode string
	if _, err := pgx.ForEachRow(rows, []any{&id, &mode}, func() error {
		held[id] += mode
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	wanted := map[uint32]string{}
	for root, mode := range want {
		var id int32
		if err := w.pool.QueryRow(w.t.Context(), `select pg_catalog.hashtext($1)`, root).Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		wanted[uint32(id)] = mode
	}
	if !maps.Equal(held, wanted) {
		w.t.Fatalf("tree locks held = %v, want %v (%v)", held, wanted, want)
	}
}

func TestTheRoundsAnswerEachEvent(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(t *testing.T, g graph){
		"a held tree is waited for, with the trees before it held and those after it not": func(t *testing.T, g graph) {
			keys := g.byLock(4)
			g.root(keys[:3]...)
			g.child(keys[3], keys[1])
			holder, w := g.holding(keys[1]), g.writer()
			w.lock(Write{Exclusive: []string{keys[3]}, Shared: []string{keys[2], keys[0]}})
			w.waitsBehind(holder)
			w.requireHeld(map[string]string{keys[0]: sharedLock})
			g.commit(holder)
			if trees := w.trees(); trees.Rounds != 1 || trees.Count() != 3 {
				t.Fatalf("rounds = %d, trees = %d, want 1 and 3", trees.Rounds, trees.Count())
			}
			w.requireHeld(map[string]string{keys[0]: sharedLock, keys[1]: exclusiveLock, keys[2]: sharedLock})
		},
		"a changed issue that moves during the wait is locked in its new tree alone": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			g.child("LEG-3", "LEG-1")
			holder, w := g.holding("LEG-1", "LEG-2"), g.writer()
			w.lock(Write{Exclusive: []string{"LEG-3"}})
			w.waitsBehind(holder)
			g.execOn(holder, moveSQL, "LEG-3", "LEG-2")
			g.commit(holder)
			if trees := w.trees(); trees.Rounds != 2 {
				t.Fatalf("rounds = %d, want 2", trees.Rounds)
			}
			w.requireHeld(map[string]string{"LEG-2": exclusiveLock})
		},
		"a read issue that moves during the wait is locked in its new tree, with no walk": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			g.child("LEG-3", "LEG-1")
			holder, w := g.holding("LEG-1", "LEG-2"), g.writer()
			w.lock(Write{Shared: []string{"LEG-3"}})
			w.waitsBehind(holder)
			g.execOn(holder, moveSQL, "LEG-3", "LEG-2")
			g.commit(holder)
			if trees := w.trees(); trees.Rounds != 2 {
				t.Fatalf("rounds = %d, want 2", trees.Rounds)
			}
			w.requireHeld(map[string]string{"LEG-2": sharedLock})
		},
		"a link into a new tree during the wait is found, and the next round waits in the order of the ids": func(t *testing.T, g graph) {
			keys := g.byLock(3)
			added, changed, blocker := keys[0], keys[1], keys[2]
			g.root(keys...)
			g.exec(blockSQL, changed, blocker)
			holder, later, w := g.holding(blocker), g.holding(added), g.writer()
			w.lock(Write{Exclusive: []string{changed}, Walk: walkBlockers(changed)})
			w.waitsBehind(holder)
			g.execOn(holder, blockSQL, blocker, added)
			g.commit(holder)
			w.waitsBehind(later)
			w.requireHeld(nil)
			g.commit(later)
			if trees := w.trees(); trees.Rounds != 2 {
				t.Fatalf("rounds = %d, want 2", trees.Rounds)
			}
			w.requireHeld(map[string]string{added: sharedLock, changed: exclusiveLock, blocker: sharedLock})
		},
		"one tree changed and read is locked once, exclusive": func(t *testing.T, g graph) {
			g.root("LEG-1")
			g.child("LEG-2", "LEG-1")
			g.child("LEG-3", "LEG-1")
			w := g.writer()
			w.lockNow(Write{Exclusive: []string{"LEG-2"}, Shared: []string{"LEG-1", "LEG-3"}, Walk: walkBlockers("LEG-3")})
			w.requireHeld(map[string]string{"LEG-1": exclusiveLock})
		},
		"two trees of one lock id are locked once, exclusive": func(t *testing.T, g graph) {
			var one, other string
			if err := g.pool.QueryRow(t.Context(), `
				select min(key), max(key) from (select 'LEG-' || n as key from generate_series(1, 400000) n) free
				group by pg_catalog.hashtext(key) having count(*) > 1 limit 1
			`).Scan(&one, &other); err != nil {
				t.Fatal(err)
			}
			g.root(one, other)
			w := g.writer()
			if trees := w.lockNow(Write{Exclusive: []string{one}, Shared: []string{other}}); trees.Rounds != 1 || trees.Count() != 1 {
				t.Fatalf("rounds = %d, trees = %d, want 1 and 1", trees.Rounds, trees.Count())
			}
			w.requireHeld(map[string]string{one: exclusiveLock})
		},
		"an issue that becomes a root is locked in its tree and by its own key": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-4", "LEG-5")
			g.child("LEG-2", "LEG-1")
			g.child("LEG-3", "LEG-1")
			g.child("LEG-6", "LEG-5")
			w := g.writer()
			trees := w.lockNow(Write{NewRoots: []string{"LEG-2"}, Shared: []string{"LEG-4"}})
			w.requireHeld(map[string]string{"LEG-1": exclusiveLock, "LEG-2": exclusiveLock, "LEG-4": sharedLock})
			for _, later := range []struct {
				held    *Trees
				write   Write
				missing []string
				needed  int
			}{
				{trees, Write{NewRoots: []string{"LEG-2"}}, nil, 0},
				{trees, Write{Exclusive: []string{"LEG-3"}}, nil, 0},
				{trees, Write{NewRoots: []string{"LEG-3"}}, []string{"LEG-3"}, 2},
				{trees, Write{NewRoots: []string{"LEG-6"}}, []string{"LEG-5", "LEG-6"}, 2},
				{trees, Write{Exclusive: []string{"LEG-3", "LEG-4"}}, []string{"LEG-4"}, 2},
				{NoTrees(w.tx), Write{Exclusive: []string{"LEG-2", "LEG-3"}}, []string{"LEG-1"}, 1},
				{NoTrees(w.tx), Write{}, nil, 0},
			} {
				if missing, needed, err := later.held.Missing(t.Context(), later.write); !slices.Equal(missing, later.missing) || needed != later.needed || err != nil {
					t.Errorf("of the trees of %+v the write does not hold %v and needs %d, %v, want %v and %d",
						later.write, missing, needed, err, later.missing, later.needed)
				}
			}
		},
		"an issue that the walk reads and that leads nowhere is locked": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			w := g.writer()
			w.lockNow(Write{Exclusive: []string{"LEG-1"}, Walk: walkBlockers("LEG-2")})
			w.requireHeld(map[string]string{"LEG-1": exclusiveLock, "LEG-2": sharedLock})
		},
		"an issue that does not exist has no tree": func(t *testing.T, g graph) {
			w := g.writer()
			trees := w.lockNow(Write{Exclusive: []string{"LEG-1"}, Shared: []string{"LEG-2"}, Walk: walkBlockers("LEG-3")})
			if trees.Rounds != 1 || trees.Count() != 0 {
				t.Fatalf("rounds = %d, trees = %d, want 1 and 0", trees.Rounds, trees.Count())
			}
		},
		"a graph that changes in each round is a conflict that leaves no tree locked": func(t *testing.T, g graph) {
			keys := g.byLock(5)
			g.root(keys...)
			w := g.writer()
			walks := 0
			w.lock(Write{Exclusive: keys[:1], Walk: func(ctx context.Context, _ pgx.Tx, holder Holder) error {
				walks++
				return holder.Hold(ctx, keys[max(1, walks-1):walks+1])
			}})
			got := testwait.Receive(t, "the write's answer", w.answered)
			conflict, ok := errors.AsType[*ConflictError](got.err)
			if !ok || conflict.Rounds != 3 || !slices.Equal(conflict.Trees, keys[4:]) || conflict.Needed != 3 {
				t.Fatalf("answer = %+v, %#v, want a conflict after 3 rounds that needed 3 trees in the last and did not hold %v", got.trees, got.err, keys[4:])
			}
			w.requireHeld(nil)
		},
		"more trees than one write may lock are refused before a wait": func(t *testing.T, g graph) {
			g.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
				select 'LEG-' || n, 'LEG', n, 'n', 'todo', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 1025) n`)
			keys := g.byLock(1025)
			g.holding(keys[0])
			w := g.writer()
			w.lock(Write{Shared: keys})
			got := testwait.Receive(t, "the write's answer", w.answered)
			if many, ok := errors.AsType[*TooManyError](got.err); !ok || many.Trees != 1025 || many.Rounds != 1 {
				t.Fatalf("answer = %+v, %v, want 1025 trees refused", got.trees, got.err)
			}
			w.requireHeld(nil)
			if err := w.tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if trees := g.writer().lockNow(Write{Shared: keys[1:]}); trees.Count() != 1024 {
				t.Fatalf("trees = %d, want the 1024 that a write may lock", trees.Count())
			}
		},
		"a write over the limit that reads other trees at each count is a conflict that names those alone": func(t *testing.T, g graph) {
			g.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
				select 'LEG-' || n, 'LEG', n, 'n', 'todo', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 1028) n`)
			keys := g.byLock(1028)
			w := g.writer()
			next := 1024
			w.lock(Write{Shared: keys[:next], Walk: func(ctx context.Context, _ pgx.Tx, holder Holder) error {
				next++
				return holder.Hold(ctx, keys[next-1:next])
			}})
			got := testwait.Receive(t, "the write's answer", w.answered)
			last := slices.Sorted(slices.Values(keys[1026:]))
			conflict, ok := errors.AsType[*ConflictError](got.err)
			if !ok || conflict.Rounds != 3 || !slices.Equal(conflict.Trees, last) || conflict.Needed != 1025 {
				t.Fatalf("answer = %+v, %#v, want a conflict after 3 rounds that needed 1025 trees in the last and names %v", got.trees, got.err, last)
			}
			w.requireHeld(nil)
		},
		"a tree that the walk no longer reads counts no more towards the limit": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			g.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
				select 'LEG-' || n, 'LEG', n, 'n', 'todo', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 2200) n`)
			const blockMany = `insert into issue_links (issue_key, target_key, kind)
				select 'LEG-2', 'LEG-' || n, 'blocked_by' from generate_series($1::int, $2::int) n`
			g.exec(blockMany, 1001, 1600)
			holder, w := g.holding("LEG-2"), g.writer()
			w.lock(Write{Exclusive: []string{"LEG-1"}, Walk: walkBlockers("LEG-2")})
			w.waitsBehind(holder)
			g.execOn(holder, `delete from issue_links where issue_key = 'LEG-2'`)
			g.execOn(holder, blockMany, 1601, 2200)
			g.commit(holder)
			if trees := w.trees(); trees.Rounds != 2 || trees.Count() != 602 {
				t.Fatalf("rounds = %d, trees = %d, want 2 and 602", trees.Rounds, trees.Count())
			}
			g.commit(w.tx)

			g.child("LEG-3", "LEG-2")
			others := make([]string, 1022)
			for i := range others {
				others[i] = fmt.Sprintf("LEG-%d", 1001+i)
			}
			for _, leaving := range []struct {
				name  string
				write func(read func(context.Context, pgx.Tx) ([]string, error)) Write
			}{
				{"that a walk reads", func(read func(context.Context, pgx.Tx) ([]string, error)) Write {
					return Write{Exclusive: []string{"LEG-1"}, Shared: others, Walk: func(ctx context.Context, tx pgx.Tx, holder Holder) error {
						issues, err := read(ctx, tx)
						if err != nil {
							return err
						}
						return holder.Hold(ctx, issues)
					}}
				}},
				{"that the write names", func(read func(context.Context, pgx.Tx) ([]string, error)) Write {
					again := func(ctx context.Context, tx pgx.Tx) (Write, error) {
						issues, err := read(ctx, tx)
						return Write{Exclusive: append([]string{"LEG-1"}, issues...), Shared: others}, err
					}
					write, err := again(t.Context(), g.begin())
					if err != nil {
						t.Fatal(err)
					}
					write.Again = again
					return write
				}},
			} {
				g.exec(moveSQL, "LEG-3", "LEG-2")
				reads := 0
				w := g.writer()
				trees := w.lockNow(leaving.write(func(ctx context.Context, tx pgx.Tx) ([]string, error) {
					rows, err := tx.Query(ctx, `select key from issues where key = 'LEG-2' or parent_key = 'LEG-2'`)
					if err != nil {
						return nil, err
					}
					issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if reads++; reads == 1 {
						g.exec(moveSQL, "LEG-3", nil)
					}
					return issues, err
				}))
				if trees.Rounds != 2 || trees.Count() != 1024 {
					t.Fatalf("a child %s left its tree while the write counted: rounds = %d, trees = %d, want 2 and the 1024 that a write may lock", leaving.name, trees.Rounds, trees.Count())
				}
				g.commit(w.tx)
			}
		},
		"the caller's lock_timeout ends the wait, and the error names the round and all its trees": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			g.holding("LEG-1")
			w := g.writer()
			g.execOn(w.tx, `set local lock_timeout = '1ms'`)
			w.lock(Write{Exclusive: []string{"LEG-1"}, Shared: []string{"LEG-2"}})
			got := testwait.Receive(t, "the write's answer", w.answered)
			if !store.ReadSQLState(got.err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("answer = %+v, %v, want 55P03", got.trees, got.err)
			}
			if failed, ok := errors.AsType[*FailedError](got.err); !ok || failed.Rounds != 1 || failed.Trees != 2 {
				t.Fatalf("answer = %#v, want a failure of round 1 over 2 trees", got.err)
			}
		},
		"a walk that fails gives its own error, and names the round and its trees once a round has counted them": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			broken := errors.New("the walk broke")
			for _, fails := range []struct{ walk, rounds, trees int }{{1, 0, 0}, {2, 1, 1}, {3, 2, 2}} {
				w, walks := g.writer(), 0
				w.lock(Write{Exclusive: []string{"LEG-1"}, Walk: func(ctx context.Context, _ pgx.Tx, holder Holder) error {
					switch walks++; walks {
					case fails.walk:
						return broken
					case 1:
						return nil
					}
					return holder.Hold(ctx, []string{"LEG-2"})
				}})
				got := testwait.Receive(t, "the write's answer", w.answered)
				failed, counted := errors.AsType[*FailedError](got.err)
				if !errors.Is(got.err, broken) || counted != (fails.rounds != 0) {
					t.Fatalf("walk %d broke: answer = %+v, %#v, want its error, with a count: %t", fails.walk, got.trees, got.err, fails.rounds != 0)
				}
				if counted && (failed.Rounds != fails.rounds || failed.Trees != fails.trees) {
					t.Fatalf("walk %d broke: rounds = %d, trees = %d, want %d and %d", fails.walk, failed.Rounds, failed.Trees, fails.rounds, fails.trees)
				}
				w.requireHeld(nil)
			}
		},
		"a later read of a tree that is not held is an error, and does not wait": func(t *testing.T, g graph) {
			g.root("LEG-1", "LEG-2")
			g.child("LEG-3", "LEG-2")
			g.holding("LEG-2")
			w := g.writer()
			trees := w.lockNow(Write{Exclusive: []string{"LEG-1"}})
			err := trees.Hold(t.Context(), []string{"LEG-1", "LEG-3"})
			if err == nil || !strings.Contains(err.Error(), "LEG-3") {
				t.Fatalf("a read outside the held trees answered %v, want an error that names LEG-3", err)
			}
			if _, conflict := errors.AsType[*ConflictError](err); conflict {
				t.Fatalf("a read outside the held trees answered the conflict %v, want a plain error", err)
			}
		},
		"a later read of an issue that the rounds looked for is a conflict, also in a held tree, and one of a new child that they did not is none": func(t *testing.T, g graph) {
			g.root("LEG-1")
			w := g.writer()
			trees := w.lockNow(Write{Exclusive: []string{"LEG-1"}, Walk: func(ctx context.Context, _ pgx.Tx, holder Holder) error {
				return holder.Hold(ctx, []string{"LEG-2", "LEG-4"})
			}})
			if err := trees.Hold(t.Context(), []string{"LEG-2"}); err != nil {
				t.Fatalf("a read of an issue that does not exist: %v", err)
			}
			g.root("LEG-2")
			g.child("LEG-3", "LEG-1")
			g.child("LEG-4", "LEG-1")
			if err := trees.Hold(t.Context(), []string{"LEG-3"}); err != nil {
				t.Fatalf("a read of an issue created in the held tree: %v", err)
			}
			for late, tree := range map[string]string{"LEG-2": "LEG-2", "LEG-4": "LEG-1"} {
				conflict, ok := errors.AsType[*ConflictError](trees.Hold(t.Context(), []string{late}))
				if !ok || !slices.Equal(conflict.Trees, []string{tree}) {
					t.Fatalf("a read of %s, created since the rounds, answered %v, want a conflict that names %s", late, conflict, tree)
				}
				if held, err := trees.Covers(t.Context(), Write{Shared: []string{late}}); held || err != nil {
					t.Fatalf("the held trees cover %s, created since the rounds = %v, %v", late, held, err)
				}
			}
		},
		"a changed issue that appears in a held tree between the look for it and the walk is locked in the next round": func(t *testing.T, g graph) {
			g.root("LEG-1")
			w, walks := g.writer(), 0
			trees := w.lockNow(Write{Exclusive: []string{"LEG-2"}, Shared: []string{"LEG-1"}, Walk: func(ctx context.Context, _ pgx.Tx, holder Holder) error {
				if walks++; walks == 2 {
					g.child("LEG-2", "LEG-1")
				}
				return holder.Hold(ctx, []string{"LEG-2"})
			}})
			if trees.Rounds != 2 {
				t.Fatalf("rounds = %d, want 2", trees.Rounds)
			}
			w.requireHeld(map[string]string{"LEG-1": exclusiveLock})
			if err := trees.Hold(t.Context(), []string{"LEG-2"}); err != nil {
				t.Fatalf("a read of the issue that the next round found: %v", err)
			}
		},
		"an issue that appears in a held tree during the wait is locked in the next round": func(t *testing.T, g graph) {
			g.root("LEG-1")
			holder, w := g.holding("LEG-1"), g.writer()
			w.lock(Write{Shared: []string{"LEG-1", "LEG-2"}})
			w.waitsBehind(holder)
			g.execOn(holder, childSQL, "LEG-2", "2", "LEG-1")
			g.commit(holder)
			if trees := w.trees(); trees.Rounds != 2 {
				t.Fatalf("rounds = %d, want 2", trees.Rounds)
			}
			w.requireHeld(map[string]string{"LEG-1": sharedLock})
		},
		"a parent loop is an error that names an issue of it": func(t *testing.T, g graph) {
			g.root("LEG-1")
			g.child("LEG-2", "LEG-1")
			g.exec(moveSQL, "LEG-1", "LEG-2")
			w := g.writer()
			w.lock(Write{Exclusive: []string{"LEG-1"}})
			if got := testwait.Receive(t, "the write's answer", w.answered); got.err == nil || !strings.Contains(got.err.Error(), "LEG-1") {
				t.Fatalf("answer = %+v, %v, want an error that names LEG-1", got.trees, got.err)
			}
		},
		"one tree alone takes no deployment lock": func(t *testing.T, g graph) {
			g.root("LEG-1")
			deployment := g.begin()
			if _, err := advisorystore.LockDeploymentIssueDependencies(advisorystore.Exclusive).Exec(t.Context(), deployment); err != nil {
				t.Fatal(err)
			}
			w := g.writer()
			trees, err := Lock(t.Context(), w.tx, Write{Exclusive: []string{"LEG-1"}, TreesAlone: true})
			if err != nil {
				t.Fatal(err)
			}
			w.requireHeld(map[string]string{"LEG-1": exclusiveLock})
			if held, err := trees.Covers(t.Context(), Write{Exclusive: []string{"LEG-1"}}); !held || err != nil {
				t.Fatalf("holds LEG-1's tree = %v, %v", held, err)
			}
			waits := g.writer()
			waits.lock(Write{Shared: []string{"LEG-1"}})
			waits.waitsBehind(deployment)
			g.commit(deployment)
			waits.waitsBehind(w.tx)
			g.commit(w.tx)
			if held, err := waits.trees().Covers(t.Context(), Write{Exclusive: []string{"LEG-1"}}); held || err != nil {
				t.Fatalf("a shared hold of LEG-1's tree reads as exclusive = %v, %v", held, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, openGraph(t))
		})
	}
}
