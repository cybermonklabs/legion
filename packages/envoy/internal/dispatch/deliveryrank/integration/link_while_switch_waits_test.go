package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type waitingSwitchSummary struct {
	Isolation            string        `json:"t1_isolation"`
	PatchBackend         int32         `json:"t2_backend"`
	SwitchBackend        int           `json:"t1_backend"`
	SwitchBlockedBy      []int32       `json:"t1_blocked_by"`
	LinksWhileBothWait   int           `json:"committed_links_while_both_wait"`
	PatchStatus          int           `json:"t2_patch_status"`
	Switch               string        `json:"t1_switch"`
	SwitchEnd            string        `json:"t1_end"`
	HideRevisionBefore   int64         `json:"hide_revision_before"`
	HideRevisionAfter    int64         `json:"hide_revision_after"`
	QueueBefore          snapshotOrder `json:"queue_before"`
	QueueAfter           snapshotOrder `json:"queue_after_t1"`
	QueueAfterPublisher  snapshotOrder `json:"queue_after_publisher"`
	QueueWakes           int           `json:"queue_wakes_after_t1"`
	QueueOrderEvents     int           `json:"queue_order_events_after_publisher"`
	QueueEventsRevisions []int64       `json:"queue_order_event_revisions"`
}

func TestALinkCommitsWhileTheSwitchWaits(t *testing.T) {
	directory := os.Getenv("DIAGNOSTIC_DIR")
	if directory == "" {
		t.Fatal("DIAGNOSTIC_DIR names no directory")
	}
	out, err := os.Create(filepath.Join(directory, "link-while-switch-waits.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	x := &snapshotTranscript{out: out}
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
	hideRevision := func() int64 {
		t.Helper()
		var revision int64
		if err := db.Pool.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = 'HIDE'`).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}

	x.say("==== fixture")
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

	x.say("\n==== what is installed")
	x.show(t, db.Pool, "server", `select version(), current_database(), current_user, current_setting('default_transaction_isolation') as default_isolation`)
	x.show(t, db.Pool, "newest migration", `select max(version) as version from schema_migrations`)
	x.show(t, db.Pool, "triggers", `select tgrelid::regclass::text as on_table, pg_get_triggerdef(oid) as definition from pg_trigger
	where not tgisinternal and tgname like 'delivery\_rank\_%' and tgrelid in ('projects'::regclass, 'delivery_rank_order_wakes'::regclass) order by tgname`)
	definitions, err := db.Pool.Query(ctx, `select pg_get_functiondef(oid) from pg_proc where pronamespace = 'public'::regnamespace
		and proname in ('delivery_rank_visibility_revision', 'delivery_rank_raise_orders', 'delivery_rank_lock_revisions', 'delivery_rank_lock_set',
			'delivery_rank_linked_projects', 'delivery_rank_order_projects', 'delivery_rank_read_committed', 'delivery_rank_advance_project')
		order by oid::regprocedure::text`)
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
		t.Fatalf("before the race there are %d revision rows, %d wakes and %d links; want 2, 0 and 0", revisionRows, wakes, links)
	}
	x.state(t, db.Pool, "before the race", fixtureEnd)
	var summary waitingSwitchSummary
	summary.QueueBefore, summary.HideRevisionBefore = order("before the race"), hideRevision()

	x.say("\n==== a gate holds HIDE's revision")
	x.trace(true)
	gate, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := gate.Exec(ctx, `select revision from delivery_rank_project_revisions where project_key = 'HIDE' for update`); err != nil {
		t.Fatal(err)
	}
	waits := func(when string) {
		t.Helper()
		if _, err := gate.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		x.show(t, gate, "who waits "+when, `select pid, pg_blocking_pids(pid) as blocked_by, wait_event_type, wait_event, query from pg_stat_activity
	where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0 order by query_start`)
	}

	x.say("\n==== T2: PATCH /api/v1/issues/%s {\"needs_add\": [%q]} as alice, until it waits", hidden, second)
	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- send(t, handler, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"needs_add": []string{second}}, false)
	}()
	storetest.WaitForLockWaiters(t, gate, 1)
	waits("before T1")
	if err := gate.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database()
		and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&summary.PatchBackend); err != nil {
		t.Fatal(err)
	}

	x.say("\n==== T1 begins, and shows HIDE until it waits")
	t1, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = t1.Rollback(context.WithoutCancel(ctx)) }()
	if err := t1.QueryRow(ctx, `select current_setting('transaction_isolation'), pg_backend_pid()`).Scan(&summary.Isolation, &summary.SwitchBackend); err != nil {
		t.Fatal(err)
	}
	x.show(t, t1, "links that T1 sees before its switch", snapshotLinksSQL)
	type answer struct {
		tag pgconn.CommandTag
		err error
	}
	switched := make(chan answer, 1)
	go func() {
		tag, err := t1.Exec(context.WithoutCancel(ctx), `update projects set visibility = $2 where key = $1`, "HIDE", model.ProjectPublic)
		switched <- answer{tag, err}
	}()
	storetest.WaitForLockWaiters(t, gate, 2)
	waits("behind the gate")
	if err := gate.QueryRow(ctx, `select pg_blocking_pids($1), (select count(*) from issue_links)`, summary.SwitchBackend).
		Scan(&summary.SwitchBlockedBy, &summary.LinksWhileBothWait); err != nil {
		t.Fatal(err)
	}
	x.show(t, gate, "links that are committed while both wait", snapshotLinksSQL)
	if !slices.Contains(summary.SwitchBlockedBy, summary.PatchBackend) || summary.LinksWhileBothWait != 0 {
		t.Fatalf("T1 waits for %v with %d committed links; want it to wait for T2 (%d) with no committed link",
			summary.SwitchBlockedBy, summary.LinksWhileBothWait, summary.PatchBackend)
	}

	x.say("\n==== the gate opens")
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "T2's answer", patched)
	summary.PatchStatus = response.Code
	x.say("T2 => %d %s", response.Code, strings.TrimSpace(response.Body.String()))
	done := testwait.Receive(t, "T1's switch", switched)
	summary.Switch = snapshotOutcome(done.tag, done.err)
	if done.err == nil {
		x.show(t, t1, "links that T1 sees after its switch", snapshotLinksSQL)
		x.show(t, t1, "project revisions that T1 sees after its switch", snapshotRevisionsSQL)
		x.show(t, t1, "wakes that T1 sees after its switch", snapshotWakesSQL)
		summary.SwitchEnd = "COMMIT"
		if err := t1.Commit(ctx); err != nil {
			summary.SwitchEnd = snapshotOutcome(pgconn.CommandTag{}, err)
		}
	} else {
		summary.SwitchEnd = "ROLLBACK"
		if err := t1.Rollback(ctx); err != nil {
			summary.SwitchEnd = snapshotOutcome(pgconn.CommandTag{}, err)
		}
	}
	x.say("T1's switch => %s; T1 ends => %s", summary.Switch, summary.SwitchEnd)
	x.state(t, db.Pool, "after T1", fixtureEnd)
	summary.QueueAfter, summary.HideRevisionAfter = order("after T1"), hideRevision()
	if err := db.Pool.QueryRow(ctx, `select count(*) from delivery_rank_order_wakes where project_key = 'QUEUE'`).Scan(&summary.QueueWakes); err != nil {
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
	if err := db.Pool.QueryRow(ctx, `select count(*), coalesce(array_agg((payload #>> '{rank_order,revision}')::bigint order by id), '{}') from events
		where project_key = 'QUEUE' and id > $1 and jsonb_typeof(payload->'rank_order') = 'object'`, fixtureEnd).
		Scan(&summary.QueueOrderEvents, &summary.QueueEventsRevisions); err != nil {
		t.Fatal(err)
	}
	x.trace(false)

	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	x.say("\n==== summary\n%s", encoded)
	fmt.Printf("SUMMARY %s\n", encoded)

	if summary.Isolation != "read committed" || !slices.Contains(summary.SwitchBlockedBy, summary.PatchBackend) || summary.LinksWhileBothWait != 0 {
		t.Errorf("the race was not set up: T1 runs at %s, waits for %v, and %d links were committed while it waited; want read committed, T2 (%d) and 0",
			summary.Isolation, summary.SwitchBlockedBy, summary.LinksWhileBothWait, summary.PatchBackend)
	}
	if summary.PatchStatus != http.StatusOK || summary.Switch != "UPDATE 1" || summary.SwitchEnd != "COMMIT" {
		t.Errorf("T2 answered %d and T1 %s, %s; want 200, UPDATE 1, COMMIT", summary.PatchStatus, summary.Switch, summary.SwitchEnd)
	}
	want := []string{second, first}
	revision := summary.QueueBefore.Revision + 1
	if !slices.Equal(summary.QueueBefore.Keys, []string{first, second}) || !slices.Equal(summary.QueueAfter.Keys, want) ||
		summary.QueueAfter.Revision != revision || summary.QueueWakes != 1 {
		t.Errorf("QUEUE went from %+v to %+v with %d wakes; want the keys %v at revision %d with one wake",
			summary.QueueBefore, summary.QueueAfter, summary.QueueWakes, want, revision)
	}
	if !slices.Equal(summary.QueueEventsRevisions, []int64{revision}) || summary.QueueAfterPublisher.Revision != revision {
		t.Errorf("the publisher left QUEUE at revision %d with order events at %v; want one event at revision %d",
			summary.QueueAfterPublisher.Revision, summary.QueueEventsRevisions, revision)
	}
	if summary.HideRevisionAfter != summary.HideRevisionBefore+1 {
		t.Errorf("HIDE went from revision %d to %d, want the next one", summary.HideRevisionBefore, summary.HideRevisionAfter)
	}
}
