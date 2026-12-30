//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reusedConnection struct {
	rig  *apitest.AncestryRig
	conn *pgx.Conn
}

func newReusedConnection(t *testing.T) reusedConnection {
	t.Helper()
	ctx := context.Background()
	rig := testserver.NewAncestryRig(t)
	held := freshConnection(t, rig.Database)
	reused := reusedConnection{rig: rig, conn: held}
	for _, login := range []string{"carol", "dave", "erin"} {
		reused.Write(t, "seed "+login+"'s message", func(tx pgx.Tx) error { return rig.Root(ctx, tx, login, login, "s1") })
	}
	reused.Write(t, "seed a reply", func(tx pgx.Tx) error { return rig.Answer(ctx, tx, "seeded", "carol") })
	if left := reused.parents(t); left == 0 {
		t.Fatal("the connection's tables hold no row after a commit, so a later transaction has nothing to be kept from")
	}
	return reused
}

func (c reusedConnection) parents(t *testing.T) int {
	t.Helper()
	var saved int
	if err := c.conn.QueryRow(context.Background(), `select count(*) from pg_temp.user_agent_unread_parents`).Scan(&saved); err != nil {
		t.Fatalf("count the saved old parents: %v", err)
	}
	return saved
}

func freshConnection(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (c reusedConnection) Write(t *testing.T, what string, change func(tx pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), c.conn, change); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func TestAReusedConnectionStartsEachTransactionWithoutTheLastOnesDebt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name          string
		first, second func(rig *apitest.AncestryRig, tx pgx.Tx) error
		rollBackFirst bool
		saved         []string
	}{
		{
			name:  "a reply created, then deleted",
			first: func(rig *apitest.AncestryRig, tx pgx.Tx) error { return rig.Answer(ctx, tx, "reply", "carol") },
			second: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryDelete, "reply")
			},
			saved: []string{"reply", "carol"},
		},
		{
			name:  "a reply created, then moved",
			first: func(rig *apitest.AncestryRig, tx pgx.Tx) error { return rig.Answer(ctx, tx, "reply", "carol") },
			second: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryReparent, "reply", "dave")
			},
			saved: []string{"reply", "carol"},
		},
		{
			name: "a reply moved, then moved again",
			first: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryReparent, "seeded", "dave")
			},
			second: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryReparent, "seeded", "erin")
			},
			saved: []string{"seeded", "dave"},
		},
		{
			name: "a move rolled back, then another move",
			first: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryReparent, "seeded", "dave")
			},
			rollBackFirst: true,
			second: func(rig *apitest.AncestryRig, tx pgx.Tx) error {
				return rig.Exec(ctx, tx, apitest.AncestryReparent, "seeded", "erin")
			},
			saved: []string{"seeded", "carol"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reused := newReusedConnection(t)
			first, err := reused.conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := row.first(reused.rig, first); err != nil {
				t.Fatal(err)
			}
			if row.rollBackFirst {
				err = first.Rollback(ctx)
			} else {
				err = first.Commit(ctx)
			}
			if err != nil {
				t.Fatalf("end the first transaction: %v", err)
			}
			reused.Write(t, "the second transaction", func(tx pgx.Tx) error {
				if err := row.second(reused.rig, tx); err != nil {
					return err
				}
				want := []string{reused.rig.Id(row.saved[0]) + " " + reused.rig.Id(row.saved[1]) + " f"}
				if got := apitest.ReadUnreadDebt(t, tx).Parents; !slices.Equal(got, want) {
					t.Errorf("the second transaction saves the old parents %q, want its own alone, %q", got, want)
				}
				return nil
			})
			testserver.RequireUnreadKept(t, reused.rig.Database, row.name)
		})
	}
}

func TestAConnectionsKeptValueTablesStopGrowing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reused := newReusedConnection(t)
	size := func() int {
		t.Helper()
		var bytes int
		if err := reused.conn.QueryRow(ctx, `
			select sum(pg_total_relation_size(c.oid))::int from pg_class c
			 where c.relnamespace = pg_my_temp_schema() and c.relkind = 'r'`).Scan(&bytes); err != nil {
			t.Fatalf("read the size of the connection's tables: %v", err)
		}
		return bytes
	}
	const bound = 1 << 20
	for round := range 2 {
		reused.Write(t, "a write that owes 30,000 rows", func(tx pgx.Tx) error {
			if err := reused.rig.Answer(ctx, tx, "grown", "carol"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				insert into pg_temp.user_agent_unread_parents (node, parent, inserted)
				select gen_random_uuid(), null, true from generate_series(1, 30000)`)
			return err
		})
		if grown := size(); grown <= bound {
			t.Fatalf("round %d: the large write left %d bytes, want more than %d, or nothing has to shrink", round, grown, bound)
		}
		reused.Write(t, "the next write", func(tx pgx.Tx) error { return reused.rig.Exec(ctx, tx, apitest.AncestryDelete, "grown") })
		if left := size(); left > bound {
			t.Errorf("round %d: the write after the large one left %d bytes in the connection's tables, want at most %d", round, left, bound)
		}
	}
	testserver.RequireUnreadKept(t, reused.rig.Database, "writes beside grown tables")
}

func TestTheKeptValueTablesRollBackWithTheSavepointThatReadiedThem(t *testing.T) {
	t.Parallel()
	const save, back, use = "save", "back", "use"
	for _, row := range []struct {
		name  string
		grown bool
		steps []string
	}{
		{name: "the first use rolled back, then used again", steps: []string{save, use, back, use}},
		{name: "used, used under a savepoint, rolled back, used again", steps: []string{use, save, use, back, use}},
		{name: "truncated under a savepoint, rolled back, used again", grown: true, steps: []string{save, use, back, use}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			reused := newReusedConnection(t)
			if row.grown {
				reused.Write(t, "grow the connection's tables", func(tx pgx.Tx) error {
					if err := reused.rig.Answer(ctx, tx, "grown", "carol"); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `
						insert into pg_temp.user_agent_unread_parents (node, parent, inserted)
						select gen_random_uuid(), null, true from generate_series(1, 30000)`)
					return err
				})
			}
			committed := 0
			reused.Write(t, row.name, func(tx pgx.Tx) error {
				under, saved := 0, false
				for n, step := range row.steps {
					switch step {
					case save:
						apitest.ExecNamed(t, tx, "save", `savepoint readied`)
						saved = true
					case back:
						apitest.ExecNamed(t, tx, "roll back", `rollback to savepoint readied`)
						saved, under = false, 0
					case use:
						if err := reused.rig.Answer(ctx, tx, fmt.Sprintf("use %d", n), "carol"); err != nil {
							return err
						}
						if saved {
							under++
						} else {
							committed++
						}
					}
				}
				committed += under
				return nil
			})
			if saved := reused.parents(t); saved != committed {
				t.Errorf("the connection holds %d old parents, want the %d of the last transaction alone", saved, committed)
			}
			testserver.RequireUnreadKept(t, reused.rig.Database, row.name)
		})
	}
}

// The readers of events wait for the oldest transaction id. A writer that held one while it waits
// for its owner's lock would hold them back for as long as the writers in front of it take.
func TestAWriteWaitsForItsOwnersLockWithNoTransactionID(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	rig := &apitest.AncestryRig{Database: database, At: testserver.DatabaseNow(t, database.Pool), Ids: map[string]string{}}
	owner := store.IssueOwner(apitest.CreateInteractionIssue(t, handler, "KEEPTAB", "Writes that wait for one issue", "A spec.").Key)
	config := rig.Database.Pool.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(single)
	t.Cleanup(pool.Close)
	for _, step := range []struct {
		after string
		write func(tx pgx.Tx) error
	}{
		{"on a new connection", func(tx pgx.Tx) error { return rig.Root(ctx, tx, "root", "carol", "s1") }},
		{"after a message write", func(tx pgx.Tx) error { return rig.Answer(ctx, tx, "reply", "root") }},
		{"after a reply", func(pgx.Tx) error { return nil }},
	} {
		holder, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwner(ctx, holder, owner); err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = holder.Rollback(context.Background())
			_ = tx.Rollback(context.Background())
		})
		pid := tx.Conn().PgConn().PID()
		locked := make(chan error, 1)
		go func() { locked <- store.LockOwner(ctx, tx, owner) }()
		if err, early := storetest.WaitForQueuedBehind(t, holder, pid, locked); early {
			t.Fatalf("the writer %s took the held lock: %v", step.after, err)
		}
		var holdsID bool
		if err := holder.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid = $1`, pid).Scan(&holdsID); err != nil {
			t.Fatal(err)
		}
		if holdsID {
			t.Errorf("the writer %s waits for its owner's lock with a transaction id", step.after)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the owner's lock", locked); err != nil {
			t.Fatal(err)
		}
		if err := step.write(tx); err != nil {
			t.Fatalf("write %s: %v", step.after, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
