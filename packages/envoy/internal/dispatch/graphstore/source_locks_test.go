package graphstore

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGraphWritesLockRetractedSourcesBeforeNodeWork(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	for _, writer := range []string{"QueueWrite", "QueueNodes", "QueueCaused"} {
		t.Run(writer, func(t *testing.T) {
			sourceHolder, releaseSource := beginHolder(t, ctx, fixture.database)
			if _, err := sourceHolder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, fixture.comment); err != nil {
				t.Fatal(err)
			}
			nodeHolder, releaseNode := beginHolder(t, ctx, fixture.database)
			if _, err := nodeHolder.Exec(ctx, `select 1 from graph_nodes where kind = $1 and id = $2 for update`, nodeUpper.Kind, nodeUpper.ID); err != nil {
				t.Fatal(err)
			}
			node := nodeUpper
			node.Restates = true
			tuple := Tuple{
				FromKind: node.Kind, FromID: node.ID, Kind: "mentions", ToKind: KindComment, ToID: fixture.comment,
				At: node.MadeAt, Who: node.MadeBy, SourceEvent: NoEvent, Asserted: false,
			}
			conn, done := startSourceLockWrite(t, ctx, fixture.database, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					switch writer {
					case "QueueWrite":
						QueueWrite(b, []Node{node}, []Tuple{tuple})
					case "QueueNodes":
						planned := PlanUncaused([]Node{node}, []Tuple{tuple})
						QueueNodes(b, planned)
						QueueCaused(b, planned, NoEvent)
					case "QueueCaused":
						QueueCaused(b, PlanUncaused(nil, []Tuple{tuple}), NoEvent)
					}
					return nil
				})
			})
			behindSource, behindNode := waitForTheHolderItWaitsOn(t, ctx, sourceHolder, nodeHolder, conn, done, writer)
			if !behindSource || behindNode {
				t.Errorf("%s reached node work before its retracted comment endpoint: behind source=%t behind node=%t", writer, behindSource, behindNode)
			}
			releaseSource()
			releaseNode()
			requireCommitted(t, done, writer)
		})
	}
}

func TestGraphArmsLockHeldClaimTargetsBeforeWritingNodes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	pointer := Tuple{
		FromKind: nodeLower.Kind, FromID: nodeLower.ID, Kind: "mentions", ToKind: KindComment, ToID: fixture.comment,
		At: nodeLower.MadeAt, Who: nodeLower.MadeBy, SourceEvent: NoEvent, Asserted: true,
	}
	if err := pgx.BeginFunc(ctx, fixture.database.Pool, func(tx pgx.Tx) error {
		return Write(ctx, tx, nil, []Tuple{pointer})
	}); err != nil {
		t.Fatal(err)
	}
	sourceHolder, releaseSource := beginHolder(t, ctx, fixture.database)
	if _, err := sourceHolder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, fixture.comment); err != nil {
		t.Fatal(err)
	}
	made := lockOrderNode("block", "GRAPH/plan#claim-lock-new")
	nodeHolder, releaseNode := beginHolder(t, ctx, fixture.database)
	insertNodeRow(t, ctx, nodeHolder, made)
	claim := Claim{
		FromKind: pointer.FromKind, FromID: pointer.FromID, Kind: pointer.Kind, ToKind: KindIssue, ToID: lockOrderIssue,
		At: pointer.At, Who: pointer.Who, SourceEvent: NoEvent,
	}
	arms, args, err := WriteArms(ctx, 1, []Node{made}, nil, []Claim{claim})
	if err != nil {
		t.Fatal(err)
	}
	conn, done := startSourceLockWrite(t, ctx, fixture.database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "with "+arms+" select 1", args...)
		return err
	})
	behindSource, behindNode := waitForTheHolderItWaitsOn(t, ctx, sourceHolder, nodeHolder, conn, done, "claim replacement arms")
	if !behindSource || behindNode {
		t.Errorf("claim arms wrote a node before locking their held target: behind source=%t behind node=%t", behindSource, behindNode)
	}
	releaseSource()
	releaseNode()
	requireCommitted(t, done, "claim replacement arms")
	var asserted bool
	if err := fixture.database.Pool.QueryRow(ctx, `select asserted from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5 order by seq desc limit 1`, pointer.FromKind, pointer.FromID, pointer.Kind, pointer.ToKind, pointer.ToID).Scan(&asserted); err != nil {
		t.Fatal(err)
	}
	if asserted {
		t.Fatal("claim replacement retained its old target")
	}
}

func TestGraphArmsWaitForSourcesWithoutNodes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"relation", "value", "claim", "claim clear"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testwait.Context(t)
			fixture := newLockOrderFixture(t)
			tuple := Tuple{
				FromKind: nodeLower.Kind, FromID: nodeLower.ID, Kind: "mentions", ToKind: KindComment, ToID: fixture.comment,
				At: nodeLower.MadeAt, Who: nodeLower.MadeBy, SourceEvent: NoEvent, Asserted: true,
			}
			if mode == "claim clear" {
				if err := pgx.BeginFunc(ctx, fixture.database.Pool, func(tx pgx.Tx) error {
					return Write(ctx, tx, nil, []Tuple{tuple})
				}); err != nil {
					t.Fatal(err)
				}
			}
			var tuples []Tuple
			var claims []Claim
			switch mode {
			case "relation":
				tuples = []Tuple{tuple}
			case "value":
				tuple.Kind, tuple.ToKind, tuple.ToID = AttributeText, KindValue, "locked value"
				tuples = []Tuple{tuple}
			case "claim", "claim clear":
				claim := Claim{
					FromKind: tuple.FromKind, FromID: tuple.FromID, Kind: tuple.Kind,
					ToKind: tuple.ToKind, ToID: tuple.ToID, At: tuple.At, Who: tuple.Who, SourceEvent: NoEvent,
				}
				if mode == "claim clear" {
					claim.ToID = ""
				}
				claims = []Claim{claim}
			}
			arms, args, err := WriteArms(ctx, 2, nil, tuples, claims)
			if err != nil {
				t.Fatal(err)
			}
			holder, release := beginHolder(t, ctx, fixture.database)
			hold, source := `select 1 from comments where id = $1::uuid for update`, []any{fixture.comment}
			if mode == "value" {
				hold, source = `select 1 from graph_nodes where kind = $1 and id = $2 for update`, []any{nodeLower.Kind, nodeLower.ID}
			}
			if _, err := holder.Exec(ctx, hold, source...); err != nil {
				t.Fatal(err)
			}
			conn, done := startSourceLockWrite(t, ctx, fixture.database, func(ctx context.Context, tx pgx.Tx) error {
				// The stamp of a written tuple waits on the same rows, so it is off: only the arms' own lock can wait.
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "with "+arms+" select $1::integer", append([]any{1}, args...)...)
				return err
			})
			requireQueued(t, holder, conn, done, "node-free "+mode+" arms")
			release()
			requireCommitted(t, done, "node-free "+mode+" arms")
			if mode == "value" {
				value, held, err := CurrentValue(ctx, fixture.database.Pool, tuple.FromKind, tuple.FromID, tuple.Kind)
				if err != nil || !held || value != "locked value" {
					t.Fatalf("value arms left %q, held=%t, error=%v", value, held, err)
				}
				return
			}
			current, err := CurrentOut(ctx, fixture.database.Pool, tuple.FromKind, tuple.FromID, []string{tuple.Kind})
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if mode == "claim clear" {
				want = 0
			}
			if len(current) != want {
				t.Fatalf("%s left %d asserted tuples, want %d", mode, len(current), want)
			}
		})
	}
}

func TestScopeFillLocksSourcesBeforeItsNodes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	node := lockOrderNode(KindComment, fixture.comment)
	node.Project = ""
	if err := pgx.BeginFunc(ctx, fixture.database.Pool, func(tx pgx.Tx) error {
		return Write(ctx, tx, []Node{node}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	sourceHolder, releaseSource := beginHolder(t, ctx, fixture.database)
	if _, err := sourceHolder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, fixture.comment); err != nil {
		t.Fatal(err)
	}
	nodeHolder, releaseNode := beginHolder(t, ctx, fixture.database)
	lockNodeRow(t, ctx, nodeHolder, node)
	var filled int64
	conn, done := startSourceLockWrite(t, ctx, fixture.database, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		filled, err = FillScopes(ctx, tx, []Scope{{Kind: node.Kind, ID: node.ID, Project: lockOrderProj}})
		return err
	})
	behindSource, behindNode := waitForTheHolderItWaitsOn(t, ctx, sourceHolder, nodeHolder, conn, done, "scope fill")
	if !behindSource || behindNode {
		t.Errorf("scope fill reached its node before its comment source: behind source=%t behind node=%t", behindSource, behindNode)
	}
	releaseSource()
	releaseNode()
	requireCommitted(t, done, "scope fill")
	if filled != 1 {
		t.Fatalf("scope fill changed %d nodes, want 1", filled)
	}
	var project string
	if err := fixture.database.Pool.QueryRow(ctx, `select project_key from graph_nodes where kind = $1 and id = $2`, node.Kind, node.ID).Scan(&project); err != nil || project != lockOrderProj {
		t.Fatalf("filled semantic project = %q, error=%v", project, err)
	}
}

func TestRetargetLocksSourcesBeforeItsNode(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	pointer := Tuple{
		FromKind: nodeLower.Kind, FromID: nodeLower.ID, Kind: "mentions", ToKind: KindComment, ToID: fixture.comment,
		At: nodeLower.MadeAt, Who: nodeLower.MadeBy, SourceEvent: NoEvent, Asserted: true,
	}
	if err := pgx.BeginFunc(ctx, fixture.database.Pool, func(tx pgx.Tx) error {
		return Write(ctx, tx, nil, []Tuple{pointer})
	}); err != nil {
		t.Fatal(err)
	}
	sourceHolder, releaseSource := beginHolder(t, ctx, fixture.database)
	if _, err := sourceHolder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, fixture.comment); err != nil {
		t.Fatal(err)
	}
	nodeHolder, releaseNode := beginHolder(t, ctx, fixture.database)
	lockNodeRow(t, ctx, nodeHolder, nodeLower)
	conn, done := startSourceLockWrite(t, ctx, fixture.database, func(ctx context.Context, tx pgx.Tx) error {
		return Retarget(ctx, tx, pointer, KindIssue, lockOrderIssue)
	})
	behindSource, behindNode := waitForTheHolderItWaitsOn(t, ctx, sourceHolder, nodeHolder, conn, done, "retarget")
	if !behindSource || behindNode {
		t.Errorf("retarget reached its node before its old endpoint source: behind source=%t behind node=%t", behindSource, behindNode)
	}
	releaseSource()
	releaseNode()
	requireCommitted(t, done, "retarget")
	current, err := CurrentOut(ctx, fixture.database.Pool, pointer.FromKind, pointer.FromID, []string{pointer.Kind})
	if err != nil || len(current) != 1 || current[0].ToKind != KindIssue || current[0].ToID != lockOrderIssue {
		t.Fatalf("retarget left %+v, error=%v", current, err)
	}
}

func TestDeliveredToUsesOnlyItsDeclaredReachedSessionAuthority(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	request := storetest.Request(t, fixture.database)
	ctx = store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
		Sees: []string{lockOrderProj}, Person: "alice",
	}), "POST /reached-session", []store.OwnerRule{store.OwnerRecordsReachedSession})
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := QueueSessionRecorded(b, "source-lock-delivered", nodeLower.MadeBy, nodeLower.MadeAt, NoEvent); err != nil {
			return err
		}
		return QueueDeliveredTo(b, KindComment, fixture.comment, "source-lock-delivered", nodeLower.MadeBy, nodeLower.MadeAt, NoEvent)
	}); err != nil {
		t.Fatal(err)
	}
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("delivery fact changed the request role: role=%q error=%v", role, err)
	}
	var tuples int
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsReachedSession, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) from graph_tuples
			where from_kind = 'comment' and from_id = $1 and kind = 'delivered_to'
			and to_kind = 'session' and to_id = 'source-lock-delivered' and asserted`, fixture.comment).Scan(&tuples)
	}); err != nil || tuples != 1 {
		t.Fatalf("delivery fact left %d tuples, error=%v", tuples, err)
	}
	undeclared := store.WithOwnerRules(ctx, "POST /undeclared-reached-session", nil)
	if err := store.RunWrite(undeclared, tx, func(b *store.WriteBatch) error {
		return QueueDeliveredTo(b, KindComment, fixture.comment, "undeclared-session", nodeLower.MadeBy, nodeLower.MadeAt, NoEvent)
	}); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared delivered_to answered %v", err)
	}
}

func TestGraphArmsRequireTheirDeclaredOwnerRule(t *testing.T) {
	ctx := store.WithOwnerRules(context.Background(), "POST /undeclared-graph-arms", nil)
	if _, _, err := WriteArms(ctx, 1, []Node{nodeLower}, nil, nil); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared graph arms answered %v", err)
	}
	if _, _, _, err := WriteArmsUncaused(ctx, 1, []Node{nodeLower}, nil, nil); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared uncaused graph arms answered %v", err)
	}
}

func startSourceLockWrite(t *testing.T, ctx context.Context, database *store.Store, write func(context.Context, pgx.Tx) error) (*pgxpool.Conn, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		defer conn.Release()
		tx, err := conn.Begin(ctx)
		if err == nil {
			defer tx.Rollback(context.Background())
			err = write(ctx, tx)
			if err == nil {
				err = tx.Commit(ctx)
			}
		}
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "source-lock writer to stop before its connection is released", joined)
	})
	return conn, done
}
