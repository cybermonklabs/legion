package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reply's id is lower than its comment's, so an order by id alone takes the reply first.
const (
	graphCrossingSession      = "graph-crossing-session"
	graphCrossingFile         = "99000000-0000-4000-8000-000000000001"
	graphCrossingLinkedFile   = "99000000-0000-4000-8000-000000000002"
	graphCrossingAsk          = "99000000-0000-4000-8000-000000000003"
	graphCrossingEarlierReply = "99000000-0000-4000-8000-000000000011"
	graphCrossingReply        = "99000000-0000-4000-8000-000000000012"
	graphCrossingComment      = "99000000-0000-4000-8000-000000000021"
	graphCrossingLinked       = "99000000-0000-4000-8000-000000000022"
	graphCrossingBlock        = "comment/" + graphCrossingComment + "#b"
	graphCrossingAuthor       = `{"kind":"user","id":"carol","project":"ALPHA"}`
)

const graphCrossingInsertNode = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
	values ($1::text, $2, $1::text, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0, $3)`

const graphCrossingInsertTuple = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	values ($1, $2, 'mentions', $3, $4, now(), '{"kind":"user","id":"carol"}', 0)`

// graphstore imports this package, so this is the form of its statement: one insert, in the caller's order.
const graphCrossingInsertTuples = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select 'person', 'carol', 'mentions', named.kind, named.id, now(), '{"kind":"user","id":"carol"}', 0
	from unnest($1::text[], $2::text[]) with ordinality named(kind, id, position)
	order by named.position`

type graphCrossingItem struct{ kind, id string }

type graphCrossingWriter struct {
	name  string
	write func(context.Context, pgx.Tx) error
}

// graphCrossingHold names the one row that a third transaction keeps, so that the first writer stops with its earlier
// rows in hand.
type graphCrossingHold struct {
	statement string
	args      []any
}

type graphCrossingStarted struct {
	graphCrossingWriter
	tx       pgx.Tx
	pid      uint32
	answered <-chan error
}

// openGraphCrossingStore installs what the generator renders now, so an edit of the generator shows in these tests
// before the migrations are rendered again.
func openGraphCrossingStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	active := activePropagationTables(RowSecurityClasses)
	for _, name := range []string{
		"agent_sessions", "artifact_versions", "artifacts", "asks", "comments",
		"refs", "ask_block_refs", "comment_block_refs", "graph_nodes", "graph_tuples",
	} {
		stamp, err := RowSecurityClasses.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		propagation, err := RowSecurityClasses.propagateSQL(name, active)
		if err != nil {
			t.Fatal(err)
		}
		graphCrossingExec(t, database, stamp+propagation)
	}
	locks, err := RowSecurityLockBodySQL(RowSecurityClasses, []RowSecurityLockInput{{
		Table: "graph_tuples",
		Rows: `select 'person'::text as from_kind, 'carol'::text as from_id, 'mentions'::text as kind, input.to_kind, input.to_id
from unnest(named_kinds, named_ids) as input(to_kind, to_id)`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	graphCrossingExec(t, database, `create function public.graph_crossing_locks(named_kinds text[], named_ids text[]) returns void
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $graph_crossing$
`+locks+`$graph_crossing$`)
	graphCrossingExec(t, database, `insert into projects (key, name, default_assignee)
		values ('ALPHA', 'Alpha', 'carol'), ('BETA', 'Beta', 'carol'), ('GAMMA', 'Gamma', 'carol')`)
	return database
}

func graphCrossingExec(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// graphCrossingStoreUnfilled stores rows as a build without the key columns left them.
func graphCrossingStoreUnfilled(t *testing.T, database *Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func beginGraphCrossing(t *testing.T, ctx context.Context, database *Store) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatalf("begin a read-committed transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, tx.Conn().PgConn().PID()
}

func startGraphCrossing(t *testing.T, ctx context.Context, database *Store, writer graphCrossingWriter) graphCrossingStarted {
	t.Helper()
	tx, pid := beginGraphCrossing(t, ctx, database)
	ctx, cancel := context.WithCancel(ctx)
	answered, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		answered <- writer.write(ctx, tx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, writer.name+" to stop before its transaction is rolled back", joined)
	})
	return graphCrossingStarted{graphCrossingWriter: writer, tx: tx, pid: pid, answered: answered}
}

func (s graphCrossingStarted) finish(t *testing.T, ctx context.Context) error {
	t.Helper()
	if err := testwait.Receive(t, s.name+" to answer once nothing else holds its rows", s.answered); err != nil {
		_ = s.tx.Rollback(ctx)
		return fmt.Errorf("%s: %w", s.name, err)
	}
	if err := s.tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", s.name, err)
	}
	return nil
}

func runGraphCrossing(t *testing.T, ctx context.Context, database *Store, hold graphCrossingHold, first, second graphCrossingWriter) {
	t.Helper()
	holder, holderPID := beginGraphCrossing(t, ctx, database)
	if tag, err := holder.Exec(ctx, hold.statement, hold.args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s holds %d rows (%v), want 1", hold.statement, tag.RowsAffected(), err)
	}
	started := startGraphCrossing(t, ctx, database, first)
	if err, early := awaitBlockedBy(t, database, holderPID, started.pid, started.answered); early {
		t.Fatalf("%s did not stop at the held row: %v", first.name, err)
	}
	following := startGraphCrossing(t, ctx, database, second)
	if err, early := awaitBlockedBy(t, database, started.pid, following.pid, following.answered); early {
		t.Fatalf("%s did not wait for %s: %v", second.name, first.name, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	startedErr := started.finish(t, ctx)
	followingErr := following.finish(t, ctx)
	if err := errors.Join(startedErr, followingErr); err != nil {
		var refused *pgconn.PgError
		if errors.As(err, &refused) {
			t.Logf("the refused writer: %s\n%s", refused.Detail, refused.Where)
		}
		t.Fatalf("two writers at one moment must both finish: %v", err)
	}
}

// graphCrossingTuples writes one tuple for each item. With prelock it first takes the ordered locks that a graph write
// takes for all its tuples together; without it, the stamps alone take each tuple's rows as the tuple is stored.
func graphCrossingTuples(prelock bool, items ...graphCrossingItem) graphCrossingWriter {
	kinds, ids := make([]string, len(items)), make([]string, len(items))
	for index, item := range items {
		kinds[index], ids[index] = item.kind, item.id
	}
	return graphCrossingWriter{"the graph write", func(ctx context.Context, tx pgx.Tx) error {
		if prelock {
			if _, err := tx.Exec(ctx, `select public.graph_crossing_locks($1, $2)`, kinds, ids); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, graphCrossingInsertTuples, kinds, ids)
		return err
	}}
}

func graphCrossingRequest(name, project, statement string, args ...any) graphCrossingWriter {
	return graphCrossingWriter{name, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role `+RequestRole); err != nil {
			return err
		}
		viewer := Viewer{Person: "carol", HeldTo: project, Sees: []string{"ALPHA", "BETA", "GAMMA"}, Open: true}
		if err := SetViewer(ctx, tx, viewer); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, statement, args...)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("wrote %d rows, want 1", tag.RowsAffected())
		}
		return err
	}}
}

func graphCrossingEdit(item graphCrossingItem, project string) graphCrossingWriter {
	name := "the edit of the " + item.kind + " " + item.id
	if item.kind == "ask" {
		return graphCrossingRequest(name, project, `update asks
			set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = now()
			where id = $1`, item.id, "edited for "+project, "[]", false, "med")
	}
	return graphCrossingRequest(name, project, `update comments
		set body = $2, edited_at = now()
		where id = $1`, item.id, "edited for "+project)
}

func requireGraphCrossingText(t *testing.T, database *Store, want, query string, args ...any) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((`+query+`)::text, 'none')`, args...).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if got != want {
		t.Errorf("%s with %v answers %q, want %q", query, args, got, want)
	}
}

// requireGraphCrossingKeys compares each row's stored keys with the keys that its parents give it now. The catalogue's
// own nodes and tuples, which the migrations store before the key columns exist, are not this check's subject.
func requireGraphCrossingKeys(t *testing.T, database *Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			stored[index], expected[index] = "t."+column.Name, "k.key_"+column.Name
		}
		where := map[string]string{
			"graph_nodes":  ` where t.made_by ->> 'id' = 'carol'`,
			"graph_tuples": ` where t.who ->> 'id' = 'carol'`,
		}[table]
		var rows int
		var wrong string
		if err := database.Pool.QueryRow(t.Context(), `select count(*), coalesce(string_agg(to_jsonb(t)::text, chr(10)) filter (where
			row(`+strings.Join(stored, ", ")+`) is distinct from (select row(`+strings.Join(expected, ", ")+`) from (`+metadata.ExpectedKeys+`) k)
			or (`+metadata.Complete+`) is not true), '') from public.`+table+` t`+where).Scan(&rows, &wrong); err != nil {
			t.Fatalf("compare the keys of %s with their parents: %v", table, err)
		}
		if rows == 0 {
			t.Errorf("%s holds no row to compare", table)
		}
		if wrong != "" {
			t.Errorf("rows of %s hold other keys than their parents give them, or none:\n%s", table, wrong)
		}
	}
}

func eachGraphCrossing(t *testing.T, run func(t *testing.T, prelock, tuplesFirst bool)) {
	t.Helper()
	for _, prelock := range []bool{false, true} {
		for _, tuplesFirst := range []bool{true, false} {
			name := map[bool]string{false: "stamps_alone", true: "prelocked"}[prelock] +
				map[bool]string{true: "/tuples_first", false: "/tuples_second"}[tuplesFirst]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				run(t, prelock, tuplesFirst)
			})
		}
	}
}

func runGraphCrossingOfSession(t *testing.T, prepare func(*testing.T, *Store)) {
	t.Helper()
	eachGraphCrossing(t, func(t *testing.T, prelock, tuplesFirst bool) {
		ctx := testwait.Context(t)
		database := openGraphCrossingStore(t)
		prepare(t, database)
		graphCrossingExec(t, database, graphCrossingInsertNode, "session", graphCrossingSession, nil)
		graphCrossingExec(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ('person', 'carol', 'session', $1)`, graphCrossingSession)

		tuple := graphCrossingTuples(prelock, graphCrossingItem{"session", graphCrossingSession})
		use := graphCrossingWriter{"the session's use", func(ctx context.Context, tx pgx.Tx) error {
			placed, err := RecordSessionUse(ctx, tx, SessionUse{
				Session: graphCrossingSession, Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true,
			})
			if err == nil && !placed {
				err = errors.New("the use did not place the session")
			}
			return err
		}}
		if tuplesFirst {
			runGraphCrossing(t, ctx, database, graphCrossingHold{
				`select from graph_nodes where kind = 'session' and id = $1 for update`, []any{graphCrossingSession},
			}, tuple, use)
		} else {
			// A use passes its keys to the reference rows before the nodes, so it stops here with the session alone.
			runGraphCrossing(t, ctx, database, graphCrossingHold{
				`select from refs where to_kind = 'session' and to_id = $1 for update`, []any{graphCrossingSession},
			}, use, tuple)
		}

		requireGraphCrossingText(t, database, "ALPHA", `select project_key from agent_sessions where id = $1`, graphCrossingSession)
		requireGraphCrossingText(t, database, "ALPHA", `select subject_project from graph_nodes where kind = 'session' and id = $1`, graphCrossingSession)
		requireGraphCrossingText(t, database, "{ALPHA}", `select target_project_keys from graph_tuples where to_kind = 'session' and to_id = $1`, graphCrossingSession)
		requireGraphCrossingKeys(t, database, "agent_sessions", "refs", "graph_nodes", "graph_tuples")
	})
}

func TestGraphCrossingTupleAndFirstUseOfItsSession(t *testing.T) {
	t.Parallel()
	t.Run("no_row", func(t *testing.T) {
		runGraphCrossingOfSession(t, func(*testing.T, *Store) {})
	})
	t.Run("row_without_keys", func(t *testing.T) {
		runGraphCrossingOfSession(t, func(t *testing.T, database *Store) {
			graphCrossingStoreUnfilled(t, database, `insert into agent_sessions (id, person) values ('`+graphCrossingSession+`', 'carol')`)
			// A session's first keys reach only the tables whose own fill has started.
			graphCrossingExec(t, database, `insert into key_fills (table_name, started_at)
				values ('refs', now()), ('graph_nodes', now()), ('graph_tuples', now())`)
		})
	})
}

func TestGraphCrossingTupleAndFirstProjectOfItsSession(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfSession(t, func(t *testing.T, database *Store) {
		if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: graphCrossingSession, Person: "carol"}); err != nil {
			t.Fatal(err)
		}
		requireGraphCrossingText(t, database, "none", `select project_key from agent_sessions where id = $1`, graphCrossingSession)
	})
}

// startGraphCrossingFill runs the batches of the node fill with their production bounds. A batch takes its nodes as they
// are stored, not by their keys, so what keeps a graph write from a deadlock is that the batch gives way first. Each try
// can have another backend, and batch names the present one.
func startGraphCrossingFill(t *testing.T, ctx context.Context, database *Store, batch *atomic.Uint32) <-chan error {
	t.Helper()
	statement, err := RowSecurityClasses.fillStatement("graph_nodes")
	if err != nil {
		t.Fatal(err)
	}
	pauses := clocktest.New(time.Unix(0, 0))
	pauses.MoveAtEachArm(t)
	database.locking.Clock = pauses
	ctx, cancel := context.WithCancel(ctx)
	filled, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		var place blockPlace
		filled <- database.walkBlocks(ctx, blockWalk{
			over:      "graph_nodes",
			load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
			committed: func(reached blockPlace) { place = reached },
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
				batch.Store(tx.Conn().PgConn().PID())
				err = tx.QueryRow(ctx, statement, first, past).Scan(&stale)
				return stale, err
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the key fill to stop", joined)
	})
	return filled
}

func awaitGraphCrossingFill(t *testing.T, database *Store, holder uint32, batch *atomic.Uint32, filled <-chan error) {
	t.Helper()
	testwait.Until(t, "a batch of the key fill to wait for a node that another transaction holds", func() (uint32, bool) {
		if len(filled) > 0 {
			t.Fatalf("the key fill ended before it met the held node: %v", <-filled)
		}
		pid := batch.Load()
		var queued bool
		if err := database.Pool.QueryRow(t.Context(), waitingBehind("$1::integer")+`select exists (select from waiting where pid = $2)`,
			int32(holder), int32(pid)).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return pid, queued
	})
}

func TestGraphCrossingTuplesOfTwoNodesAndKeyFill(t *testing.T) {
	t.Parallel()
	early, late := graphCrossingItem{"page", "a"}, graphCrossingItem{"page", "z"}
	for _, fillFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "tuples_first", true: "fill_first"}[fillFirst], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openGraphCrossingStore(t)
			const unfilled = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('page', '%s', 'page', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0, '%s')`
			graphCrossingStoreUnfilled(t, database, `delete from graph_nodes`, fmt.Sprintf(unfilled, "z", "BETA"), fmt.Sprintf(unfilled, "a", "ALPHA"))
			requireGraphCrossingText(t, database, "z a", `select string_agg(id, ' ' order by ctid) from graph_nodes`)
			graphCrossingExec(t, database, `insert into key_fills (table_name, started_at) values ('graph_tuples', now())`)

			var batch atomic.Uint32
			var filled <-chan error
			if fillFirst {
				holder, holderPID := beginGraphCrossing(t, ctx, database)
				// The fill's update passes this lock and the lock before its propagation does not, so it stops with the later node.
				if _, err := holder.Exec(ctx, `select from graph_nodes where kind = 'page' and id = 'a' for key share`); err != nil {
					t.Fatal(err)
				}
				filled = startGraphCrossingFill(t, ctx, database, &batch)
				awaitGraphCrossingFill(t, database, holderPID, &batch, filled)
				tuples := startGraphCrossing(t, ctx, database, graphCrossingTuples(false, early, late))
				testwait.Until(t, "the graph write to wait for the fill, or to answer because a batch has given way", func() (bool, bool) {
					var waits bool
					if err := database.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, int32(tuples.pid)).Scan(&waits); err != nil {
						t.Fatal(err)
					}
					return waits, waits || len(tuples.answered) > 0
				})
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := tuples.finish(t, ctx); err != nil {
					t.Fatalf("a key fill must give way to a graph write: %v", err)
				}
			} else {
				tuples, tuplesPID := beginGraphCrossing(t, ctx, database)
				if err := graphCrossingTuples(false, early).write(ctx, tuples); err != nil {
					t.Fatal(err)
				}
				filled = startGraphCrossingFill(t, ctx, database, &batch)
				awaitGraphCrossingFill(t, database, tuplesPID, &batch, filled)
				if err := graphCrossingTuples(false, late).write(ctx, tuples); err != nil {
					t.Fatalf("a key fill must give way to a graph write: %v", err)
				}
				if err := tuples.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the key fill to finish after the graph write", filled); err != nil {
				t.Fatalf("the key fill beside a graph write: %v", err)
			}
			requireGraphCrossingText(t, database, "{ALPHA} {BETA}", `select string_agg(target_project_keys::text, ' ' order by to_id)
				from graph_tuples where from_kind = 'person' and from_id = 'carol'`)
			requireGraphCrossingKeys(t, database, "graph_nodes", "graph_tuples")
		})
	}
}

// seedGraphCrossingThread stores a comment or an ask on a conversation file, where a post belongs to its last writer,
// with two replies. The root and the later reply each have a reference row that no other writer takes, to stop an edit
// at.
func seedGraphCrossingThread(t *testing.T, database *Store, kind string) graphCrossingItem {
	t.Helper()
	graphCrossingExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'writer', 'host', 'Host', 'file', $2)`, graphCrossingFile, graphCrossingAuthor)
	root, parent := graphCrossingItem{kind, graphCrossingComment}, "reply_to"
	if kind == "ask" {
		root, parent = graphCrossingItem{kind, graphCrossingAsk}, "ask_id"
		graphCrossingExec(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, 'first')`,
			root.id, graphCrossingFile, graphCrossingAuthor)
	} else {
		graphCrossingExec(t, database, `insert into comments (id, artifact_id, author, body, created_at)
			values ($1, $2, $3, 'first', now() - interval '3 hours')`, root.id, graphCrossingFile, graphCrossingAuthor)
	}
	graphCrossingExec(t, database, graphCrossingInsertNode, root.kind, root.id, nil)
	for index, reply := range []string{graphCrossingEarlierReply, graphCrossingReply} {
		graphCrossingExec(t, database, `insert into comments (id, artifact_id, author, body, `+parent+`, created_at)
			values ($1, $2, $3, 'a reply', $4, now() - make_interval(hours => $5))`,
			reply, graphCrossingFile, graphCrossingAuthor, root.id, 2-index)
		graphCrossingExec(t, database, graphCrossingInsertNode, "comment", reply, nil)
		graphCrossingExec(t, database, graphCrossingInsertTuple, "comment", reply, root.kind, root.id)
	}
	for _, item := range []graphCrossingItem{root, {"comment", graphCrossingReply}} {
		graphCrossingExec(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'person', 'carol')`, item.kind, item.id)
	}
	return root
}

func graphCrossingOwnReference(item graphCrossingItem) graphCrossingHold {
	return graphCrossingHold{`select from refs where from_kind = $1 and from_id = $2 and to_kind = 'person' for update`, []any{item.kind, item.id}}
}

func graphCrossingHeldComment(id string) graphCrossingHold {
	return graphCrossingHold{`select from comments where id = $1 for update`, []any{id}}
}

func TestGraphCrossingTuplesOfTwoBlocksAndEditOfTheirComment(t *testing.T) {
	t.Parallel()
	eachGraphCrossing(t, func(t *testing.T, prelock, tuplesFirst bool) {
		ctx := testwait.Context(t)
		database := openGraphCrossingStore(t)
		comment := seedGraphCrossingThread(t, database, "comment")
		one, two := graphCrossingItem{"comment_block", graphCrossingBlock + "1"}, graphCrossingItem{"comment_block", graphCrossingBlock + "2"}
		for _, block := range []graphCrossingItem{one, two} {
			graphCrossingExec(t, database, graphCrossingInsertNode, block.kind, block.id, nil)
		}
		tuples, edit := graphCrossingTuples(prelock, two, one), graphCrossingEdit(comment, "BETA")
		if tuplesFirst {
			reached := two
			if prelock {
				reached = one
			}
			runGraphCrossing(t, ctx, database, graphCrossingHold{
				`select from graph_nodes where kind = $1 and id = $2 for update`, []any{reached.kind, reached.id},
			}, tuples, edit)
		} else {
			runGraphCrossing(t, ctx, database, graphCrossingOwnReference(comment), edit, tuples)
		}
		requireGraphCrossingText(t, database, "BETA", `select project_key from comments where id = $1`, comment.id)
		requireGraphCrossingText(t, database, "BETA BETA", `select string_agg(subject_project, ' ') from graph_nodes where kind = 'comment_block'`)
		requireGraphCrossingText(t, database, "{BETA} {BETA}", `select string_agg(target_project_keys::text, ' ') from graph_tuples where to_kind = 'comment_block'`)
		requireGraphCrossingKeys(t, database, "comments", "refs", "graph_nodes", "graph_tuples")
	})
}

// runGraphCrossingOfRootEdit writes the reply's tuple before its root's. Only the locks that a graph write takes for
// all its tuples together can put those in order, because a stamp knows one tuple.
func runGraphCrossingOfRootEdit(t *testing.T, kind string) {
	t.Helper()
	for _, tuplesFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "tuples_first", false: "tuples_second"}[tuplesFirst], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openGraphCrossingStore(t)
			root := seedGraphCrossingThread(t, database, kind)
			tuples, edit := graphCrossingTuples(true, graphCrossingItem{"comment", graphCrossingReply}, root), graphCrossingEdit(root, "BETA")
			if tuplesFirst {
				runGraphCrossing(t, ctx, database, graphCrossingHeldComment(graphCrossingReply), tuples, edit)
			} else {
				// The edit takes the replies in the order of their age, so it stops with the root and without the later reply.
				runGraphCrossing(t, ctx, database, graphCrossingHeldComment(graphCrossingEarlierReply), edit, tuples)
			}
			requireGraphCrossingText(t, database, "BETA", `select project_key from `+kind+`s where id = $1`, root.id)
			for _, named := range []struct{ id, want string }{{root.id, "{BETA}"}, {graphCrossingReply, "{ALPHA}"}} {
				requireGraphCrossingText(t, database, named.want, `select target_project_keys from graph_tuples
					where from_kind = 'person' and from_id = 'carol' and to_id = $1`, named.id)
			}
			requireGraphCrossingKeys(t, database, "comments", "refs", "graph_nodes", "graph_tuples")
			if kind == "ask" {
				requireGraphCrossingKeys(t, database, "asks")
			}
		})
	}
}

func TestGraphCrossingTuplesOfAnAskAndItsAnswerAndEditOfTheAsk(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfRootEdit(t, "ask")
}

func TestGraphCrossingTuplesOfACommentAndItsReplyAndEditOfTheComment(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfRootEdit(t, "comment")
}

func runGraphCrossingOfThreadEdits(t *testing.T, kind string) {
	t.Helper()
	for _, rootFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: kind + "_first", false: "reply_first"}[rootFirst], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openGraphCrossingStore(t)
			root, reply := seedGraphCrossingThread(t, database, kind), graphCrossingItem{"comment", graphCrossingReply}
			first, second := root, reply
			firstProject, secondProject := "BETA", "GAMMA"
			if !rootFirst {
				first, second, firstProject, secondProject = second, first, secondProject, firstProject
			}
			runGraphCrossing(t, ctx, database, graphCrossingOwnReference(first), graphCrossingEdit(first, firstProject), graphCrossingEdit(second, secondProject))
			requireGraphCrossingText(t, database, "BETA", `select project_key from `+kind+`s where id = $1`, root.id)
			requireGraphCrossingText(t, database, "GAMMA", `select project_key from comments where id = $1`, reply.id)
			requireGraphCrossingText(t, database, "GAMMA {BETA}", `select project_key || ' ' || target_project_keys::text from graph_tuples
				where from_kind = 'comment' and from_id = $1 and to_id = $2`, reply.id, root.id)
			requireGraphCrossingKeys(t, database, "comments", "refs", "graph_nodes", "graph_tuples")
			if kind == "ask" {
				requireGraphCrossingKeys(t, database, "asks")
			}
		})
	}
}

func TestGraphCrossingEditsOfACommentAndItsReply(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfThreadEdits(t, "comment")
}

func TestGraphCrossingEditsOfAnAskAndItsAnswer(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfThreadEdits(t, "ask")
}

// seedGraphCrossingLink links a comment to linked. The two are on different files, so that the link's rows are the only
// ones that both writers take. The block's node is stored before the comment's: a propagation that took the nodes first
// would then reach the link's tuple before its row of refs, and the other writer the reverse.
func seedGraphCrossingLink(t *testing.T, database *Store, linked graphCrossingItem) {
	t.Helper()
	for _, file := range []string{graphCrossingFile, graphCrossingLinkedFile} {
		graphCrossingExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, 'writer', $1::uuid::text, 'File', 'file', $2)`, file, graphCrossingAuthor)
	}
	graphCrossingExec(t, database, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, jsonb_build_array($2::jsonb))`, graphCrossingLinkedFile, graphCrossingAuthor)
	graphCrossingExec(t, database, `insert into comments (id, artifact_id, author, body) values ($1, $2, $5, 'first'), ($3, $4, $5, 'first')`,
		graphCrossingComment, graphCrossingFile, graphCrossingLinked, graphCrossingLinkedFile, graphCrossingAuthor)
	graphCrossingExec(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, 'first')`,
		graphCrossingAsk, graphCrossingFile, graphCrossingAuthor)
	const block = graphCrossingBlock + "1"
	for _, node := range []graphCrossingItem{{"comment_block", block}, {"comment", graphCrossingComment}, linked} {
		graphCrossingExec(t, database, graphCrossingInsertNode, node.kind, node.id, nil)
	}
	graphCrossingExec(t, database, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, $2, $3)`, graphCrossingComment, linked.kind, linked.id)
	graphCrossingExec(t, database, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', $2, $3, $4)`,
		graphCrossingComment, block, linked.kind, linked.id)
	graphCrossingExec(t, database, `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', $2, $3, $4)`,
		graphCrossingAsk, "ask/"+graphCrossingAsk+"#b1", linked.kind, linked.id)
	graphCrossingExec(t, database, graphCrossingInsertTuple, "comment_block", block, linked.kind, linked.id)
	graphCrossingExec(t, database, graphCrossingInsertTuple, "comment_block", block, "person", "carol")
}

func runGraphCrossingOfLinkEdits(t *testing.T, linked graphCrossingItem, other graphCrossingWriter, tables ...string) {
	t.Helper()
	for _, commentFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "linking_comment_first", false: "linking_comment_second"}[commentFirst], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openGraphCrossingStore(t)
			seedGraphCrossingLink(t, database, linked)
			edit := graphCrossingEdit(graphCrossingItem{"comment", graphCrossingComment}, "BETA")
			if commentFirst {
				// The other tuple of the block comes right after the link's, and the other writer never takes it.
				runGraphCrossing(t, ctx, database, graphCrossingHold{
					`select from graph_tuples where from_kind = 'comment_block' and from_id = $1 and to_kind = 'person' for update`,
					[]any{graphCrossingBlock + "1"},
				}, edit, other)
			} else {
				// The ask's reference to the linked item comes right after the link's row of refs, and the edit never takes it.
				runGraphCrossing(t, ctx, database, graphCrossingHold{
					`select from ask_block_refs where to_kind = $1 and to_id = $2 for update`, []any{linked.kind, linked.id},
				}, other, edit)
			}
			for _, table := range []struct{ name, target string }{
				{"refs", "target_project_keys"},
				{"comment_block_refs", "array[target_project_key]"},
				{"graph_tuples", "target_project_keys"},
			} {
				requireGraphCrossingText(t, database, "BETA {GAMMA}", `select project_key || ' ' || (`+table.target+`)::text from `+table.name+`
					where to_kind = $1 and to_id = $2`, linked.kind, linked.id)
			}
			requireGraphCrossingKeys(t, database, append([]string{"comments", "refs", "ask_block_refs", "comment_block_refs", "graph_nodes", "graph_tuples"}, tables...)...)
		})
	}
}

func TestGraphCrossingEditsOfTwoLinkedComments(t *testing.T) {
	t.Parallel()
	linked := graphCrossingItem{"comment", graphCrossingLinked}
	runGraphCrossingOfLinkEdits(t, linked, graphCrossingEdit(linked, "GAMMA"))
}

func TestGraphCrossingNewVersionOfAFileAndEditOfACommentThatLinksToIt(t *testing.T) {
	t.Parallel()
	runGraphCrossingOfLinkEdits(t, graphCrossingItem{"artifact", graphCrossingLinkedFile}, graphCrossingRequest("the new version of the file", "GAMMA",
		`insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
			values ($1, 2, null, 'text/plain', 6, 'second', jsonb_build_array($2::jsonb), false, null, now())`,
		graphCrossingLinkedFile, `{"kind":"user","id":"carol","project":"GAMMA"}`), "artifacts", "artifact_versions")
}
