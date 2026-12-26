package graphstore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func requireCatalogueTransactionPlan(t *testing.T) {
	database := storetest.Open(t)
	trace := new(lockstep.PlanTrace)
	pool := storetest.Traced(t, database.Pool, trace, nil)
	trace.Begin()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := AddLensKind(context.Background(), tx, LensKind{
			ID: "transaction-plan", Words: "A declared catalogue kind",
			Source: "The catalogue's source", Reference: "A source reference",
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lockstep.RequireTransactionPlan(t, database, trace, "graphstore/lens_catalogue.go#AddLensKind")
}

func requireStateTransactionPlan(t *testing.T) {
	admitAuthorOnlyFor(t, KindRisk)
	fixture := newPointerFixture(t)
	hidden := pointerNode(KindRisk, "hidden-descendant")
	hidden.Visibility = VisibilityAuthor
	writeInOneTransaction(t, context.Background(), fixture.database.Pool, []Node{hidden},
		[]Tuple{pointerTuple(KindRisk, hidden.ID, TuplePartOf, KindLens, lensPreMortem)},
		"the hidden descendant a gone write must declare")
	root := pointerNode(KindLens, lensPreMortem)
	beforeTuples := countTuples(t, context.Background(), fixture.database)
	// The same real writer runs on the test-only incomplete opening plan. The
	// store must refuse its hidden node rather than accept a partial cascade.
	err := pgx.BeginFunc(context.Background(), fixture.database.Pool, func(tx pgx.Tx) error {
		if err := store.EnableGraphTransaction(tx, WriterOf(pointerWho)); err != nil {
			return err
		}
		if err := store.RunWrite(context.Background(), tx, func(b *store.WriteBatch) error {
			b.RegisterGraphNode(root.Kind, root.ID)
			b.Queue("read the node this variant planned", `select state from graph_nodes where kind = $1 and id = $2`, root.Kind, root.ID)
			return nil
		}); err != nil {
			return err
		}
		_, err := WriteState(context.Background(), tx, []Node{root}, StateGone, pointerAt.Add(time.Hour), pointerWho)
		return err
	})
	var refused *store.GraphPlanError
	if !errors.As(err, &refused) || refused.Kind != hidden.Kind || refused.ID != hidden.ID {
		t.Fatalf("a plan without the hidden descendant = %v; want the store's unplanned node refusal of %s/%s", err, hidden.Kind, hidden.ID)
	}
	var gone, identities int
	if err := fixture.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes where state = 'gone' and ((kind = $1 and id = $2) or (kind = $3 and id = $4))),
		       (select count(*) from graph_transactions)
	`, root.Kind, root.ID, hidden.Kind, hidden.ID).Scan(&gone, &identities); err != nil || gone != 0 || identities != 0 {
		t.Fatalf("the refused plan left %d gone nodes and %d identities (%v); want nothing written", gone, identities, err)
	}
	if after := countTuples(t, context.Background(), fixture.database); after != beforeTuples {
		t.Fatalf("the refused hidden-descendant plan appended %d tuples", after-beforeTuples)
	}
	trace := new(lockstep.PlanTrace)
	pool := storetest.Traced(t, fixture.database.Pool, trace, nil)
	trace.Begin()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if err := store.EnableGraphTransaction(tx, WriterOf(pointerWho)); err != nil {
			return err
		}
		_, err := WriteState(context.Background(), tx, []Node{root}, StateGone, pointerAt.Add(time.Hour), pointerWho)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lockstep.RequireTransactionPlan(t, fixture.database, trace, "WriteState", store.GraphNode{Kind: KindRisk, ID: hidden.ID})
	if !slices.ContainsFunc(trace.Statements(), func(statement explaintest.Statement) bool { return statement.SQL == nodesBeneathStatement }) {
		t.Fatal("WriteState never read its subtree again in the batch under its declared heads")
	}
	var state string
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select state from graph_nodes where kind = $1 and id = $2`, hidden.Kind, hidden.ID).Scan(&state); err != nil || state != StateGone {
		t.Fatalf("hidden descendant state=%q, error=%v; want gone", state, err)
	}
}

// Both builds commit a real prevention tuple. Only the faulty build takes the
// check's owner after reading its lens. The same pg_locks assertions judge both.
func reasoningOwnerOrder(t *testing.T, check testing.TB, late bool) {
	ctx := context.Background()
	fixture := newPointerFixture(t)
	database := fixture.database
	const issue, lens, risk = "PTR-2", "planned-prevention-lens", "planned-prevention-risk"
	_, document := pointerSpec(t, ctx, database, pointerProject, issue, 2, "The other prevention owner")
	writeInOneTransaction(t, ctx, database.Pool,
		[]Node{pointerNode(KindLens, lens), pointerNode(KindRisk, risk)}, []Tuple{
			pointerTuple(KindLens, lens, TuplePartOf, KindArtifact, document),
			pointerTuple(KindLens, lens, TupleHasKind, KindLensKind, LensKindPreMortem),
			pointerTuple(KindRisk, risk, TuplePartOf, KindLens, lens),
		}, "a risk whose check belongs to another issue")
	var owners []*lockstep.Hold
	for _, key := range []string{pointerIssue, issue} {
		owners = append(owners, lockstep.HoldOwner(t, database, &lockstep.Hold{
			Name: key + " owner", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: key,
			Statement: lockstep.OwnerLockStatement, Unlocked: []string{"graph_nodes", "graph_tuples", "graph_node_heads", "graph_document_gates"},
		}, store.IssueOwner(key)))
	}
	trace := new(lockstep.PlanTrace)
	pool := storetest.Traced(t, database.Pool, trace, nil)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	pid := tx.Conn().PgConn().PID()
	trace.Begin()
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			if late {
				if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
					return err
				}
				if _, _, err := ReadAnyNode(ctx, tx, KindLens, lens); err != nil {
					return err
				}
				if err := store.LockOwner(ctx, tx, store.IssueOwner(pointerIssue)); err != nil {
					return err
				}
			} else {
				rows := events.OwnerRows{}
				rows.Add(issue, "")
				rows.Add(pointerIssue, "")
				rows.Add(pointerIssue, "")
				if err := events.LockOwnerRows(ctx, tx, rows); err != nil {
					return err
				}
				if _, _, err := ReadAnyNode(ctx, tx, KindLens, lens); err != nil {
					return err
				}
			}
			if err := store.EnableGraphTransaction(tx, WriterOf(pointerWho)); err != nil {
				return err
			}
			if err := Write(ctx, tx, nil, []Tuple{pointerTuple(KindRisk, risk, TuplePreventedBy, blockKind, fixture.check)}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	lockstep.Follow(check, database, "sorted-prevention-owners", pid, done, owners)
	lockstep.RequireTransactionPlan(t, database, trace, "sorted-prevention-owners", store.GraphNode{Kind: KindRisk, ID: risk})
	requireHolds(t, ctx, database, pointerTuple(KindRisk, risk, TuplePreventedBy, blockKind, fixture.check))
}

// This is the run-only phase shared by the six object writers. The faulty build
// moves only QueueNodes after the event. Holds distinguish their execution order.
// The interaction it writes is a kind its caller admits (admitAuthorOnlyFor), once
// in the scope the positive and its control share.
func runRestatementOrder(t *testing.T, check testing.TB, afterEvent bool) {
	ctx := context.Background()
	fixture := newLockOrderFixture(t)
	database := fixture.database
	at := time.Now().UTC()
	who := model.Actor{Kind: "user", ID: "alice"}
	node := IssueNode(lockOrderIssue, lockOrderProj, who, at)
	writeInOneTransaction(t, ctx, database.Pool, []Node{node}, nil, "the issue node a run restates")
	run := uuid.NewString()
	runNodes, runFacts := InteractionFacts(Interaction{
		ID: run, Author: who, Project: lockOrderProj, Words: "Which issue changed?", At: at, EndsAt: at.Add(time.Hour),
	})
	writeInOneTransaction(t, ctx, database.Pool, runNodes, runFacts, "the interaction the restatement names")
	if _, err := database.Pool.Exec(ctx, `insert into going_requests (id, author, project, words, created_at, ends_at)
		values ($1::uuid, '{"kind":"user","id":"alice"}', $2, 'Which issue changed?', $3, $4)`, run, lockOrderProj, at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ctx = store.WithRun(ctx, run)
	phase := func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(lockOrderIssue)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set title = $2 where key = $1`, lockOrderIssue, "The run's new title"); err != nil {
			return err
		}
		write, err := PlanChangedForRun(ctx, at, who, func() (Node, error) { return node, nil })
		if err != nil {
			return err
		}
		if err := store.EnableGraphTransaction(tx, WriterOf(who)); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if !afterEvent {
				QueueNodes(b, write)
			}
			issue := lockOrderIssue
			// QueueAppend hands every event it writes but an ask.opened to its callback, and the
			// phase reads nothing of the appended event, so its callback keeps nothing.
			if err := fixture.broker.QueueAppend(b, model.Event{IssueKey: &issue, Type: "issue.updated", Actor: who, Payload: map[string]any{}}, func(model.Event) {}); err != nil {
				return err
			}
			if afterEvent {
				QueueNodes(b, write)
			}
			QueueCaused(b, write, LatestEvent)
			return nil
		})
	}
	trace := new(lockstep.PlanTrace)
	pool := storetest.SingleConnection(t, storetest.TracedStore(t, database, trace)).Pool
	// Warm on this backend before holding events: pgx preparation otherwise takes
	// its table lock before the earlier statements execute.
	warm, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The pool's one connection goes back however the warm-up ends, a failure or a panic
	// included: held, it would keep the pool's close at the test's end waiting for it.
	defer warm.Rollback(ctx)
	if err := phase(warm); err != nil {
		t.Fatal(err)
	}
	if err := warm.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "the issue owner", Step: lockstep.StepOwner, Taken: true, Statement: lockstep.OwnerLockStatement,
	}, store.IssueOwner(lockOrderIssue))
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the run-only issue restatement", Step: lockstep.StepNode, Taken: true,
		Kind: node.Kind, ID: node.ID, Statement: "insert into graph_nodes (",
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, node.Kind, node.ID)
	event := &lockstep.Hold{Name: "the issue event", Step: lockstep.StepEvent, Taken: true, Statement: "with appended as ("}
	lockstep.Begin(t, database, event)
	if _, err := event.Tx.Exec(ctx, `lock table events in share mode`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	pid := tx.Conn().PgConn().PID()
	trace.Begin()
	done := make(chan error, 1)
	go func() {
		if err := phase(tx); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	lockstep.Follow(check, database, "run-only-restatements", pid, done, []*lockstep.Hold{owner, row, event})
	lockstep.RequireTransactionPlan(t, database, trace, "run-only-restatements",
		store.GraphNode{Kind: node.Kind, ID: node.ID}, store.GraphNode{Kind: KindInteraction, ID: run})
	marks := changedByRunOf(t, database, node.Kind, node.ID, run)
	if len(marks) != 1 || marks[0].SourceEvent <= 0 {
		t.Fatalf("the real restatement wrote changed_by_run %v; want one under its event", marks)
	}
}

func TestTheReasoningAndRunLockOrderHoldsUnderTheTransactionPlan(t *testing.T) {
	t.Run("sorted-prevention-owners", func(t *testing.T) {
		reasoningOwnerOrder(t, t, false)
		explaintest.RequireControlFails(t, "sorted-prevention-owners", "the late check-document owner",
			"a prevented_by writer that reads its lens before taking the check's owner", nil,
			func(check testing.TB) { reasoningOwnerOrder(t, check, true) })
	})
	t.Run("run-only-restatements", func(t *testing.T) {
		admitAuthorOnlyFor(t, KindInteraction)
		runRestatementOrder(t, t, false)
		explaintest.RequireControlFails(t, "run-only-restatements", "the restatement after its event",
			"a run-only node write queued after the event it must precede", nil,
			func(check testing.TB) { runRestatementOrder(t, check, true) })
	})
}
