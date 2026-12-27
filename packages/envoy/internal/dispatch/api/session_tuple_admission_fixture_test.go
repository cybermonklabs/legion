package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	busySession         = "00000000-0000-4000-8000-000000014000"
	busySessionTuples   = 14_000
	busySessionStepRows = 200
	busySeedBatch       = 200
	busySourceProject   = "OTHER"
	busySealedProject   = "SEALED"
	busySource          = "OTHER-1"
	busyPlacedNotes     = "BRK-1"
	busyNote            = "A note that the busy session writes after its change."
	busyOpenKeys        = "OTHER OTHER OTHER {}"
)

var errBusySessionStepStopped = &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}

// No migration installs the stored keys of these tables, so the fixture does. Each table comes after the tables that its
// rows take their keys from, because installBusySessionGraph stamps the stored rows once, in this order.
var busySessionGraphTables = []string{
	"graph_nodes", "priority_nodes", "workflow_nodes",
	"refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs",
	"graph_tuples", "priority_tuples", "workflow_tuples",
}

type busySessionRig struct {
	*brokerTokenRig
	caller *brokerCaller
}

func newBusySessionRig(t *testing.T, filled storetest.Filled, options testServerOptions) *busySessionRig {
	t.Helper()
	options.store = storetest.OpenFilled(t, filled)
	options.clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	rig := &busySessionRig{brokerTokenRig: newBrokerTokenRigOn(t, options), caller: newBrokerCaller(t)}
	placed := liveNamedToken(rig.caller.jkt)
	placed.Session = busySession
	rig.broker.Says("placed", placed)
	return rig
}

func busySessionFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "api session that 14,000 comments name, with the stored keys of the graph (busySessionFilled)",
		Fill: func(ctx context.Context, database *store.Store) error {
			if err := database.FillKeys(ctx, testServerLogger(t)); err != nil {
				return err
			}
			installBusySessionGraph(t, database)
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
			defer stop()
			seedSessionProjects(t, database, brokerTestProject, busySourceProject, busySealedProject)
			for _, issue := range []struct{ project, key string }{
				{busySourceProject, busySource}, {brokerTestProject, busyPlacedNotes},
			} {
				if key := createProjectIssue(t, handler, issue.project, "An issue that the busy session writes on", ""); key != issue.key {
					return fmt.Errorf("the fixture's issue is %s, want %s", key, issue.key)
				}
			}
			return writeBusySessionTuples(ctx, t, database)
		},
	}
}

func installBusySessionGraph(t *testing.T, database *store.Store) {
	t.Helper()
	classes := maps.Clone(store.RowSecurityClasses)
	for _, name := range busySessionGraphTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	installed, err := store.RowSecuritySQL(classes, busySessionGraphTables)
	if err != nil {
		t.Fatalf("render the stored keys of the graph tables: %v", err)
	}
	seedExec(t, database, "the stored keys of the graph tables", installed)
	// FillKeys reads store.RowSecurityClasses alone, which leaves these tables out.
	for _, name := range busySessionGraphTables {
		key := store.RowSecurityColumns(classes, name)[0].Name
		seedExec(t, database, "the keys of the stored rows of "+name, fmt.Sprintf(`update public.%[1]s set %[2]s = %[2]s`, name, key))
	}
	seedExec(t, database, "the end of the key fills of the graph tables", `insert into key_fills (table_name, started_at, done_at)
		select name, now(), now() from unnest($1::text[]) name`, busySessionGraphTables)
}

func writeBusySessionTuples(ctx context.Context, t *testing.T, database *store.Store) error {
	t.Helper()
	for first := 1; first <= busySessionTuples; first += busySeedBatch {
		var ids []string
		if err := database.Pool.QueryRow(ctx, `
			with written as (
				insert into comments (id, issue_key, author, body, created_at)
				select md5($2::text || '-' || n)::uuid, $1::text, jsonb_build_object('kind', 'session', 'id', $2::text),
					'A generated comment.', '2026-01-01'::timestamptz + n * interval '1 second'
				from generate_series($3::int, $4::int) n
				returning id
			)
			select array_agg(id::text order by id) from written`,
			busySource, busySession, first, first+busySeedBatch-1).Scan(&ids); err != nil {
			return fmt.Errorf("write the session's comments from %d: %w", first, err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
				return err
			}
			write, err := refs.CommentsNamingNoNode(ctx, tx, ids, slices.Repeat([]int64{graphstore.NoEvent}, len(ids)))
			if err != nil {
				return err
			}
			if write.Comments() != len(ids) {
				return fmt.Errorf("the graph write names %d of %d comments", write.Comments(), len(ids))
			}
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				write.Queue(b)
				return nil
			})
		}); err != nil {
			return fmt.Errorf("write the graph rows of the session's comments from %d: %w", first, err)
		}
	}
	for _, table := range []string{"comments", "graph_nodes", "graph_tuples"} {
		seedExec(t, database, "statistics of "+table, `analyze public.`+table)
	}
	var sessions, nodes, tuples int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from agent_sessions),
		(select count(*) from graph_nodes where kind = 'session' and id = $1),
		(select count(*) from graph_tuples where to_kind = 'session' and to_id = $1 or from_kind = 'session' and from_id = $1 and to_kind <> 'value')`,
		busySession).Scan(&sessions, &nodes, &tuples); err != nil {
		return fmt.Errorf("count the rows that name the busy session: %w", err)
	}
	if sessions != 0 || nodes != 1 || tuples != busySessionTuples {
		return fmt.Errorf("the fixture holds %d used sessions, %d nodes of the busy session and %d tuples that name it, want 0, 1 and %d",
			sessions, nodes, tuples, busySessionTuples)
	}
	if keys := busyTupleKeys(t, database); !maps.Equal(keys, map[string]int{busyOpenKeys: busySessionTuples}) {
		return fmt.Errorf("the fixture's comments, nodes and tuples hold the keys %v, want %d of %s", keys, busySessionTuples, busyOpenKeys)
	}
	return nil
}

func busyTupleKeys(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' ', source.project_key, node.subject_project, fact.project_key, fact.target_project_keys::text), count(*)
		from comments source
		join graph_nodes node on node.kind = 'comment' and node.id = source.id::text
		join graph_tuples fact on fact.from_kind = 'comment' and fact.from_id = source.id::text and fact.kind = 'authored_by'
			and fact.to_kind = 'session' and fact.to_id = $2
		where source.issue_key = $1
		group by 1`, busySource, busySession)
	if err != nil {
		t.Fatalf("read the keys of the busy session's tuples: %v", err)
	}
	held := map[string]int{}
	var keys string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&keys, &count}, func() error {
		held[keys] = count
		return nil
	}); err != nil {
		t.Fatalf("read the keys of the busy session's tuples: %v", err)
	}
	return held
}

func goOnStepping(store.SessionTuplesState) error { return nil }

func withBusySessionSteps(ctx context.Context, observe func(store.SessionTuplesState) error) context.Context {
	return store.WithSessionStepObserverForTest(store.WithSessionStepRowsForTest(ctx, busySessionStepRows), observe)
}

func (r *busySessionRig) whoami(t *testing.T, token string) *http.Request {
	t.Helper()
	return r.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
}

func (r *busySessionRig) send(request *http.Request, observe func(store.SessionTuplesState) error) *httptest.ResponseRecorder {
	return r.serve(request.WithContext(withBusySessionSteps(request.Context(), observe)))
}

func (r *busySessionRig) sendUntilApplied(request func() *http.Request, observe func(store.SessionTuplesState) error) *httptest.ResponseRecorder {
	for {
		steps := 0
		response := r.send(request(), func(state store.SessionTuplesState) error {
			steps++
			return observe(state)
		})
		if steps == 0 || response.Code != http.StatusServiceUnavailable || gateRefusalOf(response).Code != "TRANSACTION_TIMEOUT" {
			return response
		}
	}
}

func drainBusySession(t *testing.T, database *store.Store, observe func(store.SessionTuplesState) error) {
	t.Helper()
	updated := 0
	ctx := withBusySessionSteps(testwait.Context(t), func(state store.SessionTuplesState) error {
		updated += state.Updated
		return observe(state)
	})
	atOnce := func(time.Duration, int64) time.Duration { return 0 }
	if err := database.DrainSessionTuplesInBackground(ctx, testServerLogger(t), clock.Real(), atOnce); err != nil {
		t.Fatalf("drain the busy session's mark after %d tuples: %v", updated, err)
	}
}

func (r *busySessionRig) wantMarked(t *testing.T, session string, want bool, when string) {
	t.Helper()
	var marked bool
	if err := r.database.Pool.QueryRow(t.Context(), `select `+store.SessionTuplesMarkedSQL(`$1::text`), session).Scan(&marked); err != nil {
		t.Fatalf("read whether the session %s has a mark: %v", session, err)
	}
	if marked != want {
		t.Fatalf("%s the session %s has a mark: %t, want %t", when, session, marked, want)
	}
}

func (r *busySessionRig) makePrivate(t *testing.T, projects ...string) {
	t.Helper()
	seedExec(t, r.database, "make projects private", `update projects set visibility = 'private', owner = 'alice' where key = any($1::text[])`, projects)
}

func (r *busySessionRig) notesOn(t *testing.T, issue string) int64 {
	t.Helper()
	return countRows(t, r.database, `select count(*) from comments where issue_key = $1`, issue)
}
