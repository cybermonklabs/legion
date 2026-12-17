package graphstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func priorLensRows(t *testing.T, unsorted bool) {
	f := newPointerFixture(t)
	ctx := context.Background()
	lower, releaseLower := beginHolder(t, ctx, f.database)
	upper, releaseUpper := beginHolder(t, ctx, f.database)
	lockNodeRow(t, ctx, lower, pointerNode(KindLens, lensInversion))
	lockNodeRow(t, ctx, upper, pointerNode(KindLens, lensTradeOff))
	declared := []store.GraphNode{{Kind: KindLens, ID: lensInversion}, {Kind: KindLens, ID: lensTradeOff}}
	storetest.SeedGraphHeads(t, f.database, declared)
	storetest.InstallGraphTransactionProbe(t, f.database)
	var tuples []Tuple
	// Input order is deliberately opposite to the required lens-row order.
	for _, each := range []struct{ lens, old, next string }{
		{lensTradeOff, kindTradeOff, kindInversion}, {lensInversion, kindInversion, kindTradeOff},
	} {
		old := pointerTuple(KindLens, each.lens, TupleHasKind, KindLensKind, each.old)
		old.Asserted = false
		next := old
		next.ToID, next.Asserted = each.next, true
		tuples = append(tuples, old, next)
	}
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := tx.Conn()
	done := make(chan error, 1)
	go func() {
		defer tx.Rollback(ctx)
		if err := store.EnableGraphTransaction(tx, WriterOf(pointerWho)); err != nil {
			done <- err
			return
		}
		if unsorted {
			// Fault: the same lens rows are taken in reverse id order before the write.
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				for _, node := range declared {
					b.RegisterGraphNode(node.Kind, node.ID)
				}
				b.Queue("", `select 1 from graph_nodes where kind = $1 and id = any($2::text[])
					order by id desc for no key update`, KindLens, []string{lensInversion, lensTradeOff})
				return nil
			}); err != nil {
				done <- err
				return
			}
		}
		if err := Write(ctx, tx, nil, tuples); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	behindLower, behindUpper := waitForTheHolderItWaitsOn(t, ctx, lower, upper, conn, done, "the planned has_kind write")
	ordered := behindLower && !behindUpper
	if ordered == unsorted {
		t.Errorf("lens-order assertion: lower=%t upper=%t, unsorted fault=%t", behindLower, behindUpper, unsorted)
	}
	seen, err := storetest.ReadGraphRowWait(ctx, lower, conn.PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(seen, declared); err != nil {
		t.Fatal(err)
	}
	releaseLower()
	releaseUpper()
	requireCommitted(t, done, "the planned has_kind write")
	storetest.RequireGraphIdentity(t, f.database, seen)

	// Retarget must declare both far ends before its near lens-row lock.
	retargetNodes := []store.GraphNode{
		{Kind: KindLens, ID: lensInversion}, {Kind: KindLensKind, ID: kindTradeOff}, {Kind: KindLensKind, ID: kindInversion},
	}
	storetest.SeedGraphHeads(t, f.database, retargetNodes)
	retarget, release := beginHolder(t, ctx, f.database)
	lockNodeRow(t, ctx, retarget, pointerNode(KindLens, lensInversion))
	retargetTx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	connection := retargetTx.Conn()
	moved := make(chan error, 1)
	go func() {
		defer retargetTx.Rollback(ctx)
		pointer := pointerTuple(KindLens, lensInversion, TupleHasKind, KindLensKind, kindTradeOff)
		if err := Retarget(ctx, retargetTx, pointer, KindLensKind, kindInversion); err != nil {
			moved <- err
			return
		}
		moved <- retargetTx.Commit(ctx)
	}()
	requireQueued(t, retarget, connection, moved, "the planned Retarget")
	wait, err := storetest.ReadGraphRowWait(ctx, retarget, connection.PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(wait, retargetNodes); err != nil {
		t.Fatal(err)
	}
	release()
	requireCommitted(t, moved, "the planned Retarget")
	storetest.RequireGraphIdentity(t, f.database, wait)
}

// This binary intentionally has no production author-only registry. Seed an
// existing project-visible interaction through Write; actual author-only run
// materialization is exercised by api's prior-lock tests, not by changing that registry.
func priorExistingRun(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ('{}', '', 'An ownerless run', now() + interval '1 hour') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	node := Node{Kind: KindInteraction, ID: id, Supertag: KindInteraction, Visibility: VisibilityProject,
		State: StateLive, MadeAt: time.Now().UTC(), MadeBy: FrameWriter}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return Write(ctx, tx, []Node{node}, nil) }); err != nil {
		t.Fatal(err)
	}
	return id
}

func priorRunRows(t *testing.T, reversed bool) {
	ctx := context.Background()
	database := storetest.Open(t)
	id := priorExistingRun(t, database)
	plan, err := ReadRunPlan(ctx, database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	declared := []store.GraphNode{{Kind: KindInteraction, ID: id}}
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	node, releaseNode := beginHolder(t, ctx, database)
	lockNodeRow(t, ctx, node, Node{Kind: KindInteraction, ID: id})
	request, releaseRequest := beginHolder(t, ctx, database)
	if _, err := request.Exec(ctx, `select 1 from going_requests where id = $1::uuid for update`, id); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := tx.Conn()
	done := make(chan error, 1)
	go func() {
		defer tx.Rollback(ctx)
		if err := store.EnableGraphTransaction(tx, WriterOf(FrameWriter)); err != nil {
			done <- err
			return
		}
		requestLock := func() error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				plan.Register(b)
				b.Queue("", `select 1 from going_requests where id = $1::uuid for key share`, id)
				return nil
			})
		}
		if reversed {
			if err := requestLock(); err != nil {
				done <- err
				return
			}
		}
		if _, err := LockInteraction(ctx, tx, plan); err != nil {
			done <- err
			return
		}
		if !reversed {
			if err := requestLock(); err != nil {
				done <- err
				return
			}
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := QueueFrameTuple(b, FrameTuple(id, `{"data":"real frame","name":"text","sequence":1}`, time.Now().UTC())); err != nil {
				return err
			}
			b.Queue("", `insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', '"real frame"')`, id)
			return nil
		}); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	behindNode, behindRequest := waitForTheHolderItWaitsOn(t, ctx, node, request, conn, done, "the planned ownerless frame")
	ordered := behindNode && !behindRequest
	if ordered == reversed {
		t.Errorf("ownerless-frame order assertion: node=%t run-row=%t reversed fault=%t", behindNode, behindRequest, reversed)
	}
	seen, err := storetest.ReadGraphRowWait(ctx, node, conn.PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(seen, declared); err != nil {
		t.Fatal(err)
	}
	releaseNode()
	releaseRequest()
	requireCommitted(t, done, "the planned ownerless frame")
	storetest.RequireGraphIdentity(t, database, seen)
}

func requirePriorLockPlanRefusals(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	f := newPointerFixture(t)
	var id string
	if err := f.database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ('{}', '', 'An undeclared run', now() + interval '1 hour') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	plan, err := ReadRunPlan(ctx, f.database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Retarget", "QueueFrameTuple", "WriteRun"} {
		t.Run(name, func(t *testing.T) {
			tx, err := f.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := store.EnableGraphTransaction(tx, WriterOf(pointerWho)); err != nil {
				t.Fatal(err)
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				b.RegisterGraphNode(KindPerson, "declared-only")
				b.Queue("", `select current_setting('dispatch.graph_transaction')`).QueryRow(func(row pgx.Row) error {
					var identity string
					return row.Scan(&identity)
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "Retarget":
				err = Retarget(ctx, tx, pointerTuple(KindLens, lensInversion, TupleHasKind, KindLensKind, kindInversion), KindLensKind, kindTradeOff)
			case "WriteRun":
				_, err = WriteRun(ctx, tx, plan)
			case "QueueFrameTuple":
				err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return QueueFrameTuple(b, FrameTuple(id, `{"data":"undeclared","name":"text","sequence":1}`, time.Now().UTC()))
				})
			}
			if !errors.Is(err, store.ErrGraphPlanExpanded) {
				t.Fatalf("%s accepted an undeclared row/tuple: %v", name, err)
			}
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from graph_tuples where from_kind = 'interaction' and from_id = $1`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("refused writer changed the graph: tuples=%d err=%v", count, err)
			}
		})
	}
}

func TestARunPlanDeclaresLaterWritesUnderTheSameIdentity(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name    string
		declare bool
	}{{"declared-extra-node", true}, {"omitted-extra-node", false}} {
		t.Run(arm.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			id := priorExistingRun(t, database)
			plan, err := ReadRunPlan(ctx, database.Pool, id)
			if err != nil {
				t.Fatal(err)
			}
			extra := PersonNode("run-plan-extra", FrameWriter, time.Now().UTC(), NoEvent)
			declared := []store.GraphNode{{Kind: KindInteraction, ID: id}}
			if arm.declare {
				plan = plan.Declaring([]Node{extra})
				declared = append(declared, store.GraphNode{Kind: extra.Kind, ID: extra.ID})
			}
			storetest.SeedGraphHeads(t, database, declared)
			storetest.InstallGraphTransactionProbe(t, database)
			holder, release := beginHolder(t, ctx, database)
			lockNodeRow(t, ctx, holder, Node{Kind: KindInteraction, ID: id})
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			connection := tx.Conn()
			var before, after string
			done := make(chan error, 1)
			go func() {
				done <- func() error {
					defer tx.Rollback(ctx)
					if err := store.EnableGraphTransaction(tx, WriterOf(FrameWriter)); err != nil {
						return err
					}
					if _, err := LockInteraction(ctx, tx, plan); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction')`).Scan(&before); err != nil {
						return err
					}
					if err := Write(ctx, tx, []Node{extra}, nil); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction')`).Scan(&after); err != nil {
						return err
					}
					return tx.Commit(ctx)
				}()
			}()
			requireQueued(t, holder, connection, done, "the run's first row before its later write")
			seen, err := storetest.ReadGraphRowWait(ctx, holder, connection.PgConn().PID())
			if err != nil {
				t.Fatal(err)
			}
			if err := storetest.CheckGraphRowWait(seen, declared); err != nil {
				t.Fatal(err)
			}
			release()
			answer := testwait.Receive(t, "the run and later node write to finish", done)
			if !arm.declare {
				var refusal *store.GraphPlanError
				if !errors.As(answer, &refusal) || refusal.Kind != extra.Kind || refusal.ID != extra.ID {
					t.Fatalf("omitting the later node returned %v; want its GraphPlanError", answer)
				}
				var nodes, identities int
				if err := database.Pool.QueryRow(ctx, `select
					(select count(*) from graph_nodes where kind = $1 and id = $2),
					(select count(*) from graph_transactions where (xid::text::numeric % 4294967296)::text = $3)
				`, extra.Kind, extra.ID, seen.XID).Scan(&nodes, &identities); err != nil {
					t.Fatal(err)
				}
				if nodes != 0 || identities != 0 {
					t.Fatalf("refused later write committed nodes=%d identities=%d", nodes, identities)
				}
				return
			}
			if answer != nil {
				t.Fatal(answer)
			}
			identity := storetest.RequireGraphIdentity(t, database, seen)
			if before != identity || after != identity {
				t.Errorf("run and later write used %q and %q; want %q", before, after, identity)
			}
			if _, held, err := ReadNode[NoAttributes](ctx, database.Pool, extra.Kind, extra.ID); err != nil || !held {
				t.Fatalf("declared later node was not committed: held=%t err=%v", held, err)
			}
		})
	}
}
