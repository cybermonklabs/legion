package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type snapshotTranscript struct {
	mu     sync.Mutex
	out    *os.File
	traced bool
}

func (x *snapshotTranscript) say(format string, args ...any) {
	x.mu.Lock()
	defer x.mu.Unlock()
	fmt.Fprintf(x.out, format+"\n", args...)
}

func (x *snapshotTranscript) trace(on bool) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	was := x.traced
	x.traced = on
	return was
}

func (x *snapshotTranscript) tracing() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.traced
}

func snapshotArguments(args []any) string {
	shown := make([]string, len(args))
	for index, arg := range args {
		switch value := arg.(type) {
		case []byte:
			shown[index] = string(value)
		case json.RawMessage:
			shown[index] = string(value)
		default:
			encoded, err := json.Marshal(value)
			if err != nil {
				encoded = []byte(fmt.Sprintf("%+v", value))
			}
			shown[index] = string(encoded)
		}
	}
	return "[" + strings.Join(shown, ", ") + "]"
}

func snapshotOutcome(tag pgconn.CommandTag, err error) string {
	var refused *pgconn.PgError
	switch {
	case errors.As(err, &refused):
		return fmt.Sprintf("ERROR %s: %s", refused.Code, refused.Message)
	case err != nil:
		return "ERROR " + err.Error()
	}
	return tag.String()
}

func (x *snapshotTranscript) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if x.tracing() {
		x.say("[backend %d] %s\n    arguments %s", conn.PgConn().PID(), data.SQL, snapshotArguments(data.Args))
	}
	return ctx
}

func (x *snapshotTranscript) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if x.tracing() {
		x.say("[backend %d] => %s", conn.PgConn().PID(), snapshotOutcome(data.CommandTag, data.Err))
	}
}

func (x *snapshotTranscript) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if x.tracing() {
		x.say("[backend %d] batch begins", conn.PgConn().PID())
	}
	return ctx
}

func (x *snapshotTranscript) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if x.tracing() {
		x.say("[backend %d] %s\n    arguments %s\n[backend %d] => %s", conn.PgConn().PID(), data.SQL, snapshotArguments(data.Args),
			conn.PgConn().PID(), snapshotOutcome(data.CommandTag, data.Err))
	}
}

func (x *snapshotTranscript) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if x.tracing() {
		x.say("[backend %d] batch ends %s", conn.PgConn().PID(), snapshotOutcome(pgconn.CommandTag{}, data.Err))
	}
}

type snapshotReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (x *snapshotTranscript) show(t *testing.T, q snapshotReader, what, sql string, args ...any) []string {
	t.Helper()
	was := x.trace(false)
	defer x.trace(was)
	rows, err := q.Query(t.Context(), `select to_jsonb(r)::text from (`+sql+`) r`, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	x.say("-- %s\n%s\n    arguments %s", what, sql, snapshotArguments(args))
	for _, row := range read {
		x.say("    %s", row)
	}
	x.say("    (%d rows)", len(read))
	return read
}

const (
	snapshotRevisionsSQL = `select project_key, revision, xmin::text as xmin, xmax::text as xmax, ctid::text as ctid
	from delivery_rank_project_revisions order by project_key`
	snapshotLinksSQL = `select issue_key, kind, target_key from issue_links order by issue_key, kind, target_key`
	snapshotWakesSQL = `select * from delivery_rank_order_wakes order by writer, project_key`
)

func (x *snapshotTranscript) state(t *testing.T, q snapshotReader, when string, after int64) {
	t.Helper()
	x.say("\n==== committed state %s", when)
	x.show(t, q, "projects", `select key, visibility, xmin::text as xmin, ctid::text as ctid from projects order by key`)
	x.show(t, q, "project revisions", snapshotRevisionsSQL)
	x.show(t, q, "issue revisions", `select issue_key, revision from delivery_rank_issue_revisions order by issue_key`)
	x.show(t, q, "links", snapshotLinksSQL)
	x.show(t, q, "order wakes", snapshotWakesSQL)
	x.show(t, q, "events since the fixture", `select id, seq, project_key, issue_key, type, payload->'changed' as changed,
	payload->'rank_order' as rank_order, payload->'rank_revision' as rank_revision from events where id > $1 order by id`, after)
}

func snapshotServer(t *testing.T, db *store.Store) (http.Handler, *events.Broker, api.Background) {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("delivery-rank-tests"), nil)
	if err := people.Record(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: db, Docs: documents, Events: broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	return mux, broker, background
}

type snapshotOrder struct {
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys"`
}

type snapshotSummary struct {
	Arm                 string        `json:"arm"`
	Isolation           string        `json:"t1_isolation"`
	T2Status            int           `json:"t2_patch_status"`
	T1SeesLinks         int           `json:"t1_links_seen_before_its_switch"`
	T1Update            string        `json:"t1_switch"`
	T1End               string        `json:"t1_end"`
	QueueBefore         snapshotOrder `json:"queue_before"`
	QueueAfterT2        snapshotOrder `json:"queue_after_t2"`
	QueueAfterT1        snapshotOrder `json:"queue_after_t1"`
	QueueAfterPublisher snapshotOrder `json:"queue_after_publisher"`
	QueueWakesAfterT1   int           `json:"queue_wakes_after_t1"`
	QueueOrderEvents    int           `json:"queue_order_events_after_publisher"`
}

func TestFixedSnapshotSwitch(t *testing.T) {
	directory := os.Getenv("DIAGNOSTIC_DIR")
	if directory == "" {
		t.Fatal("DIAGNOSTIC_DIR names no directory")
	}
	type arm struct {
		name, file     string
		isolation      pgx.TxIsoLevel
		withoutRefusal bool
	}
	arms := []arm{{"the earlier build as installed", "earlier-installed", pgx.RepeatableRead, false}}
	if os.Getenv("DIAGNOSTIC_BUILD") == "checkpoint" {
		arms = []arm{
			{"the checkpoint as installed", "checkpoint-installed", pgx.RepeatableRead, false},
			{"the checkpoint without its isolation check", "checkpoint-without-isolation-check", pgx.RepeatableRead, true},
			{"the checkpoint as installed, T1 at READ COMMITTED (control)", "checkpoint-read-committed-control", pgx.ReadCommitted, false},
		}
	}
	for _, arm := range arms {
		t.Run(arm.file, func(t *testing.T) {
			out, err := os.Create(filepath.Join(directory, arm.file+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			x := &snapshotTranscript{out: out}
			x.say("arm: %s", arm.name)
			runFixedSnapshotSwitch(t, x, snapshotSummary{Arm: arm.name}, arm.isolation, arm.withoutRefusal)
		})
	}
}

func runFixedSnapshotSwitch(t *testing.T, x *snapshotTranscript, summary snapshotSummary, isolation pgx.TxIsoLevel, withoutRefusal bool) {
	ctx := t.Context()
	db := storetest.TracedStore(t, storetest.Open(t), x)
	handler, broker, background := snapshotServer(t, db)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		x.say("-- fixture: %s\n%s\n    arguments %s", what, sql, snapshotArguments(args))
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	file := func(target string, body map[string]any) string {
		t.Helper()
		response := send(t, handler, http.MethodPost, target, body, false)
		x.say("-- fixture: POST %s %v => %d", target, body, response.Code)
		var created struct {
			Key string `json:"key"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &created) != nil || created.Key == "" {
			t.Fatalf("POST %s: %d %s", target, response.Code, response.Body.String())
		}
		return created.Key
	}
	order := func(when string) snapshotOrder {
		t.Helper()
		was := x.trace(false)
		defer x.trace(was)
		response := send(t, handler, http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil, false)
		x.say("\n-- GET /api/v2/projects/QUEUE/rank-order %s => %d %s", when, response.Code, strings.TrimSpace(response.Body.String()))
		var read snapshotOrder
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &read) != nil {
			t.Fatalf("read QUEUE's order %s: %d %s", when, response.Code, response.Body.String())
		}
		return read
	}

	x.say("\n==== fixture")
	file("/api/v1/projects", map[string]any{"key": "QUEUE", "name": "Queue"})
	file("/api/v1/projects", map[string]any{"key": "HIDE", "name": "Hide"})
	first := file("/api/v1/issues", map[string]any{"project": "QUEUE", "title": "First of the queue", "force": true})
	second := file("/api/v1/issues", map[string]any{"project": "QUEUE", "title": "Second of the queue", "force": true})
	hidden := file("/api/v1/issues", map[string]any{"project": "HIDE", "title": "Work that is hidden", "force": true})
	for _, issue := range [][2]string{{first, "m"}, {second, "n"}, {hidden, "a"}} {
		exec("rank and status of "+issue[0], `update issues set rank = $2, status = 'todo' where key = $1`, issue[0], issue[1])
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		for _, project := range []string{"HIDE", "QUEUE"} {
			if _, _, err := access.SetOwner(ctx, tx, broker, project, "alice", alice); err != nil {
				return err
			}
		}
		_, _, err := access.SetVisibility(ctx, tx, broker, "HIDE", model.ProjectPrivate, alice)
		return err
	}); err != nil {
		t.Fatalf("give the projects to alice and make HIDE private: %v", err)
	}
	x.say("-- fixture: access.SetOwner of HIDE and QUEUE to alice, access.SetVisibility of HIDE to private")
	exec("a revision row for each project", `select delivery_rank_advance_project(key) from unnest(array['HIDE', 'QUEUE']) key`)

	if withoutRefusal {
		var installed string
		if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.delivery_rank_raise_orders(text[], text[], text[])'::regprocedure)`).Scan(&installed); err != nil {
			t.Fatal(err)
		}
		const opens, closes = "  if current_setting('transaction_isolation')", "  end if;\n"
		start := strings.Index(installed, opens)
		if start < 0 {
			t.Fatalf("delivery_rank_raise_orders holds no isolation check: %s", installed)
		}
		end := strings.Index(installed[start:], closes)
		if end < 0 {
			t.Fatalf("delivery_rank_raise_orders ends no isolation check: %s", installed)
		}
		end += start + len(closes)
		x.say("-- fixture: removed from delivery_rank_raise_orders in this database alone:\n%s", installed[start:end])
		if _, err := db.Pool.Exec(ctx, installed[:start]+installed[end:]); err != nil {
			t.Fatalf("install delivery_rank_raise_orders without its isolation check: %v", err)
		}
	}

	x.say("\n==== what is installed")
	x.show(t, db.Pool, "server", `select version(), current_database(), current_user, current_setting('default_transaction_isolation') as default_isolation`)
	x.show(t, db.Pool, "newest migration", `select max(version) as version from schema_migrations`)
	x.show(t, db.Pool, "whether planned delivery meets a blocker", `select issue_planned_blocker_delivery_enabled() as enabled`)
	x.show(t, db.Pool, "triggers", `select tgrelid::regclass::text as on_table, pg_get_triggerdef(oid) as definition from pg_trigger
	where not tgisinternal and tgname like 'delivery\_rank\_%' and tgrelid in ('projects'::regclass, 'delivery_rank_order_wakes'::regclass) order by tgname`)
	x.show(t, db.Pool, "functions", `select oid::regprocedure::text as function, md5(pg_get_functiondef(oid)) as md5 from pg_proc
	where pronamespace = 'public'::regnamespace and proname like 'delivery\_rank\_%' order by 1`)
	definitions, err := db.Pool.Query(ctx, `select pg_get_functiondef(oid) from pg_proc where pronamespace = 'public'::regnamespace
		and proname in ('delivery_rank_visibility_revision', 'delivery_rank_advance_project', 'delivery_rank_raise_orders', 'delivery_rank_lock_revisions',
			'delivery_rank_try_revisions', 'delivery_rank_lock_set', 'delivery_rank_linked_projects', 'delivery_rank_order_projects') order by oid::regprocedure::text`)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(definitions, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range bodies {
		x.say("%s", body)
	}

	var fixtureEnd int64
	var revisionRows, wakes, links int
	if err := db.Pool.QueryRow(ctx, `select (select coalesce(max(id), 0) from events),
		(select count(*) from delivery_rank_project_revisions where project_key in ('HIDE', 'QUEUE')),
		(select count(*) from delivery_rank_order_wakes), (select count(*) from issue_links)`).Scan(&fixtureEnd, &revisionRows, &wakes, &links); err != nil {
		t.Fatal(err)
	}
	if revisionRows != 2 || wakes != 0 || links != 0 {
		t.Fatalf("before T1 there are %d revision rows, %d wakes and %d links; want 2, 0 and 0", revisionRows, wakes, links)
	}
	x.state(t, db.Pool, "before T1", fixtureEnd)
	summary.QueueBefore = order("before T1")

	x.say("\n==== T1 begins and reads QUEUE's order")
	x.trace(true)
	t1, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = t1.Rollback(context.WithoutCancel(ctx)) }()
	read, err := deliveryrank.ReadProjectOrder(ctx, t1, "QUEUE")
	if err != nil {
		t.Fatal(err)
	}
	x.say("T1 reads QUEUE's order %v at revision %d", read.Keys, read.Revision)
	if err := t1.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&summary.Isolation); err != nil {
		t.Fatal(err)
	}
	x.show(t, t1, "T1's snapshot", `select pg_backend_pid() as backend, current_setting('transaction_isolation') as isolation, pg_current_snapshot()::text as snapshot`)

	x.say("\n==== T2: PATCH /api/v1/issues/%s {\"needs_add\": [%q]} as alice", hidden, second)
	response := send(t, handler, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"needs_add": []string{second}}, false)
	summary.T2Status = response.Code
	x.say("T2 => %d %s", response.Code, strings.TrimSpace(response.Body.String()))
	if response.Code != http.StatusOK {
		t.Fatalf("T2: %d %s", response.Code, response.Body.String())
	}
	x.state(t, db.Pool, "after T2", fixtureEnd)
	if committed := x.show(t, db.Pool, "T2's link, read by another connection", snapshotLinksSQL); len(committed) != 1 {
		t.Fatalf("T2 left %d links, want 1", len(committed))
	}
	summary.QueueAfterT2 = order("after T2")

	x.say("\n==== T1 goes on: it shows HIDE")
	summary.T1SeesLinks = len(x.show(t, t1, "links that T1 sees", snapshotLinksSQL))
	x.show(t, t1, "T1's snapshot", `select pg_backend_pid() as backend, pg_current_snapshot()::text as snapshot`)
	tag, err := t1.Exec(ctx, `update projects set visibility = $2 where key = $1`, "HIDE", model.ProjectPublic)
	summary.T1Update = snapshotOutcome(tag, err)
	if err == nil {
		x.show(t, t1, "project revisions that T1 sees after its switch", snapshotRevisionsSQL)
		x.show(t, t1, "wakes that T1 sees after its switch", snapshotWakesSQL)
		summary.T1End = "COMMIT"
		if err := t1.Commit(ctx); err != nil {
			summary.T1End = snapshotOutcome(pgconn.CommandTag{}, err)
		}
	} else {
		summary.T1End = "ROLLBACK"
		if err := t1.Rollback(ctx); err != nil {
			summary.T1End = snapshotOutcome(pgconn.CommandTag{}, err)
		}
	}
	x.say("T1's switch => %s; T1 ends => %s", summary.T1Update, summary.T1End)
	x.state(t, db.Pool, "after T1", fixtureEnd)
	summary.QueueAfterT1 = order("after T1")
	if err := db.Pool.QueryRow(ctx, `select count(*) from delivery_rank_order_wakes where project_key = 'QUEUE'`).Scan(&summary.QueueWakesAfterT1); err != nil {
		t.Fatal(err)
	}

	x.say("\n==== the publisher runs until no wake is left")
	publishing, stop := context.WithCancel(ctx)
	wake, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		background.RunRankOrders(publishing, wake)
	}()
	wake <- struct{}{}
	wake <- struct{}{}
	stop()
	<-ended
	x.state(t, db.Pool, "after the publisher", fixtureEnd)
	summary.QueueAfterPublisher = order("after the publisher")
	if err := db.Pool.QueryRow(ctx, `select count(*) from events where project_key = 'QUEUE' and id > $1 and jsonb_typeof(payload->'rank_order') = 'object'`,
		fixtureEnd).Scan(&summary.QueueOrderEvents); err != nil {
		t.Fatal(err)
	}
	x.trace(false)

	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	x.say("\n==== summary\n%s", encoded)
	fmt.Printf("SUMMARY %s\n", encoded)
}
