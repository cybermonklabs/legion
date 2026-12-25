package graphstore

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var peopleLockAt = time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)

func TestAuthoredAndReachedTakeTheStoreLockOrder(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)

	for index, arm := range []struct {
		name  string
		actor model.Actor
		held  func(login, thing string, actor model.Actor, event int64) Tuple
	}{
		{
			name:  "its authored_by tuple",
			actor: model.Actor{Kind: "user", ID: "authored-relation"},
			held: func(login, thing string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: "comment", FromID: thing, Kind: TupleAuthoredBy, ToKind: KindPerson, ToID: login,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
		{
			name:  "its recorded_as value",
			actor: model.Actor{Kind: "user", ID: "Authored-Value"},
			held: func(login, _ string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: KindPerson, FromID: login, Kind: TupleRecordedAs, ToKind: KindValue, ToID: actor.ID,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
	} {
		t.Run("QueueAuthored writes a new author's node before "+arm.name, func(t *testing.T) {
			event := int64(9400001 + index)
			thing := "GRAPH-1/authored-" + arm.actor.ID
			login := model.CanonicalLogin(arm.actor.ID)
			node := PersonNode(login, arm.actor, peopleLockAt, event)
			tuple := arm.held(login, thing, arm.actor, event)

			nodeHolder, releaseNode := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, nodeHolder, node)
			tupleHolder, releaseTuple := beginHolder(t, ctx, database)
			insertTupleRow(t, ctx, tupleHolder, tuple)

			conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return QueueAuthored(b, "comment", thing, arm.actor, peopleLockAt, event)
				})
			})
			behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored")
			if behindTuple || !behindNode {
				t.Errorf("QueueAuthored waits on the transaction holding %s (%v) rather than on the one holding its author's node %s/%s (%v): it appended a tuple before it wrote the node the tuple is about",
					arm.name, behindTuple, node.Kind, node.ID, behindNode)
			}
			releaseNode()
			requireQueued(t, tupleHolder, conn, done, "QueueAuthored past its author's node")
			releaseTuple()
			requireCommitted(t, done, "QueueAuthored")

			requirePeopleRows(t, database, node, 1, tuple, 1)
		})
	}

	t.Run("QueueAuthored takes no row of an author the store already holds", func(t *testing.T) {
		actor := model.Actor{Kind: "user", ID: "authored-again"}
		login := model.CanonicalLogin(actor.ID)
		first, second := int64(9400011), int64(9400012)
		runPeopleWrite(t, ctx, database, "the author's first write", func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-first", actor, peopleLockAt, first)
			})
		})
		node := PersonNode(login, actor, peopleLockAt, second)
		tuple := Tuple{
			FromKind: "comment", FromID: "GRAPH-1/authored-second", Kind: TupleAuthoredBy, ToKind: KindPerson, ToID: login,
			At: peopleLockAt, Who: actor, SourceEvent: second, Asserted: true,
		}

		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, tuple)

		conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-second", actor, peopleLockAt, second)
			})
		})
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored of a known author")
		if behindNode || !behindTuple {
			t.Errorf("QueueAuthored of an author the store holds waits on the transaction holding the author's row %s/%s (%v) rather than on the one holding its tuple (%v): the node arm upserts `do nothing`, which locks no row that is already there",
				node.Kind, node.ID, behindNode, behindTuple)
		}
		releaseTuple()
		requireCommitted(t, done, "QueueAuthored of a known author while another transaction holds the author's row")
		releaseNode()

		requirePeopleRows(t, database, node, 1, tuple, 1)
	})

	t.Run("the settle waits at a new session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400101)
		node := SessionNode("reached-new", who, peopleLockAt, receipt)
		holder, release := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, holder, node)

		conn, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		requireQueued(t, holder, conn, done, "the settle of a new session")
		t.Logf("held at the session's node, the settle waits on: %s", runningStatement(t, ctx, database, pid))
		release()
		requireCommitted(t, done, "the settle of a new session")

		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: receipt, Asserted: true,
		}, 1)
	})

	t.Run("the settle appends its base attributes after the session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400102)
		node := SessionNode("reached-attributes", who, peopleLockAt, receipt)
		visibility := Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: node.Visibility,
			At: peopleLockAt, Who: who, SourceEvent: receipt, Asserted: true,
		}
		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, visibility)

		conn, _, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "the settle")
		if behindTuple || !behindNode {
			t.Errorf("the settle waits on the transaction holding its session's visibility (%v) rather than on the one holding its node %s/%s (%v): it appended a base attribute before it wrote the node the attribute is about",
				behindTuple, node.Kind, node.ID, behindNode)
		}
		releaseNode()
		requireQueued(t, tupleHolder, conn, done, "the settle past its session's node")
		releaseTuple()
		requireCommitted(t, done, "the settle")

		requirePeopleRows(t, database, node, 1, visibility, 1)
	})

	t.Run("the settle takes no row of a session the store already holds", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const first, second = int64(9400103), int64(9400104)
		node := SessionNode("reached-again", who, peopleLockAt, first)
		runPeopleWrite(t, ctx, database, "the session's first settle", settleWrite(node.ID, who, first))
		holder, release := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, holder, node)

		_, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, second))
		requireUnblockedBy(t, ctx, database, holder, pid, done, "the settle of a known session while another transaction holds its row",
			"the node arm upserts `do nothing`, which locks no row that is already there, and a settle that made no node states no base attribute")
		release()

		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: first, Asserted: true,
		}, 1)
		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: second, Asserted: true,
		}, 0)
	})
	storetest.RequireNoMarkedCause(t, database, "QueueAuthored, QueueReached and the settles that caused them")
}

func settleWrite(session string, who model.Actor, receipt int64) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return QueueReached(b, model.DeliveryStateSent, session, who, peopleLockAt, receipt)
		})
	}
}

func startPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, write func(context.Context, pgx.Tx) error) (*pgxpool.Conn, uint32, chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the write: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- func() error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := write(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	return conn, pid, done
}

func runPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, what string, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	_, _, done := startPeopleWrite(t, ctx, database, write)
	requireCommitted(t, done, what)
}

func requireUnblockedBy(t *testing.T, ctx context.Context, database *store.Store, holder pgx.Tx, pid uint32, done chan error, what, why string) {
	t.Helper()
	answer, answered := storetest.WaitForQueuedBehind(t, holder, pid, done)
	if !answered {
		t.Fatalf("%s queued behind the holder, waiting on %q: %s", what, runningStatement(t, ctx, database, pid), why)
	}
	if answer != nil {
		t.Fatalf("%s: %v%s", what, answer, deadlockNote(answer))
	}
}

func requirePeopleRows(t *testing.T, database *store.Store, node Node, nodes int, tuple Tuple, tuples int) {
	t.Helper()
	var gotNodes, gotTuples int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples
		        where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $6 and to_id = $7 and source_event = $8)`,
		node.Kind, node.ID, tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.SourceEvent,
	).Scan(&gotNodes, &gotTuples); err != nil {
		t.Fatalf("read back what the write left: %v", err)
	}
	if gotNodes != nodes || gotTuples != tuples {
		t.Errorf("the write left %d rows of node %s/%s and %d of its %s tuple to %s/%s under event %d, want %d and %d",
			gotNodes, node.Kind, node.ID, gotTuples, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.SourceEvent, nodes, tuples)
	}
}

func TestCopiedRunFramesTakeOnlyTheirFrameRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	single := storetest.SingleConnection(t, database)
	const authorRun = "c0f10000-0000-4000-8000-000000000001"
	const projectRun = "c0f10000-0000-4000-8000-000000000002"
	const publicRun = "c0f10000-0000-4000-8000-000000000003"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('COPY', 'Copied', 'alice'), ('PUBLIC', 'Public', 'alice')`,
		`insert into going_requests (id, author, project, words, ends_at) values
			('` + authorRun + `', '{"kind":"user","id":"alice"}', '', 'Private question', now() + interval '1 hour'),
			('` + projectRun + `', '{"kind":"user","id":"alice"}', 'COPY', 'Project question', now() + interval '1 hour'),
			('` + publicRun + `', '{"kind":"user","id":"alice"}', 'PUBLIC', 'Public question', now() + interval '1 hour')`,
		`insert into going_events (request_id, sequence, name, data)
			select id, 1, 'text', '{"text":"Copied answer","number":9007199254740993}'::jsonb from going_requests`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, project_key, attributes, made_at, made_by, source_event)
			select 'interaction', id::text, 'interaction',
			       case when project = '' then 'author' else 'project' end,
			       'live', nullif(project, ''), '{}', created_at, author, 0 from going_requests`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select 'interaction', id::text, 'frame', 'value', '{"sequence":1,"name":"text","data":{"text":"Old answer"}}',
			       created_at, '{"kind":"system","id":"going"}', 0, 77, true from going_requests`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var before string
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(t) - 'to_id' order by seq)::text
		from graph_tuples t where from_kind = 'interaction'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	sources, releaseSources := beginHolder(t, ctx, database)
	for _, statement := range []string{
		`select from graph_nodes where kind = 'interaction' and id = $1 for update`,
		`select from going_requests where id = $1::uuid for update`,
		`select from going_events where request_id = $1::uuid for update`,
	} {
		if _, err := sources.Exec(ctx, statement, authorRun); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sources.Exec(ctx, `select from graph_tuples where from_id = $1 for update`, publicRun); err != nil {
		t.Fatal(err)
	}
	frame, releaseFrame := beginHolder(t, ctx, database)
	if _, err := frame.Exec(ctx, `select from graph_tuples where from_id = $1 for update`, authorRun); err != nil {
		t.Fatal(err)
	}
	var pid int64
	if err := single.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- RewriteCopiedRunFrames(ctx, single.Pool, []string{"COPY"}) }()
	if answer, answered := storetest.WaitForQueuedBehind(t, frame, uint32(pid), done); answered {
		t.Fatalf("the frame rewrite answered before taking its existing frame row: %v", answer)
	}
	if statement := runningStatement(t, ctx, database, uint32(pid)); !strings.HasPrefix(statement, "update graph_tuples") {
		t.Fatalf("the frame rewrite waits at %q, want its one normalization update", statement)
	}
	for _, table := range tablesLocked(t, ctx, database, uint32(pid)) {
		if !slices.Contains([]string{"going_events", "graph_nodes", "graph_tuples"}, table) {
			t.Errorf("the frame rewrite holds a lock on %s, want only its three input tables", table)
		}
	}
	releaseFrame()
	requireUnblockedBy(t, ctx, database, sources, uint32(pid), done, "the copied frame rewrite",
		"normalizing existing values neither locks their source rows nor writes a public project's frame")
	releaseSources()
	var after string
	if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(t) - 'to_id' order by seq)::text
		from graph_tuples t where from_kind = 'interaction'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the rewrite changed frame metadata or appended a tuple:\nbefore %s\nafter  %s", before, after)
	}
	for _, run := range []struct {
		id        string
		canonical bool
	}{{authorRun, true}, {projectRun, true}, {publicRun, false}} {
		var canonical bool
		if err := database.Pool.QueryRow(ctx, `select count(*) = 1 and bool_and(t.to_id =
			'{"data": {"text": "Copied answer", "number": 9007199254740993}, "name": "text", "sequence": 1}')
			from graph_tuples t
			where t.from_kind = 'interaction' and t.from_id = $1 and t.kind = 'frame' and t.to_kind = 'value'`,
			run.id).Scan(&canonical); err != nil {
			t.Fatal(err)
		}
		if canonical != run.canonical {
			t.Errorf("run %s's frame is canonical %t, want %t", run.id, canonical, run.canonical)
		}
	}
	storetest.RequireNoMarkedCause(t, database, "the copied frame rewrite")
}
