package startup

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	rankBefore = "8306830683068306830683068306830683068306"
	rankFirst  = "6648664866486648664866486648664866486648"
	rankLater  = "6649664966496649664966496649664966496649"
)

const cutoverDownMigration = "../store/migrations/20261207062052_project_rank_orders_one_board_order.down.sql"

type rankWorld struct {
	database *store.Store
	broker   *events.Broker
}

func newRankWorld(t *testing.T) rankWorld {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values
		  ('ALSO', 'Also wired', 'alice'),
		  ('ELDER', 'Created before the table', 'alice'),
		  ('PLAIN', 'No daemon', 'alice'),
		  ('WIRED', 'Wired', 'alice');
		insert into project_rank_orders (project_key, rank_order) values
		  ('ALSO', 'priority_first'), ('PLAIN', 'board_rank_alone'), ('WIRED', null);
		insert into legion_settings (project, state_url, created_by) values
		  ('ALSO', 'http://also.internal.example', '{"kind":"user","id":"alice"}'),
		  ('WIRED', 'http://wired.internal.example', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatalf("seed the projects as the release before leaves them: %v", err)
	}
	return rankWorld{database: database, broker: events.NewBroker()}
}

func (w rankWorld) announcer(commit string) *Announcer {
	return New(Deps{
		Pool: w.database.Pool, Commit: commit, TupleKinds: func() []string { return nil },
		Agreed: issues.DeliveryRankCutover(core.Deps{Store: w.database, Events: w.broker}, commit),
	})
}

type rankState struct {
	defaultValue string
	values       string
	lastSeq      map[string]int64
	revisions    map[string]int64
	updates      []rankUpdate
}

type rankUpdate struct {
	project string
	seq     int64
	actor   model.Actor
	payload map[string]json.RawMessage
}

func (w rankWorld) state(t *testing.T) rankState {
	t.Helper()
	ctx := context.Background()
	state := rankState{lastSeq: map[string]int64{}, revisions: map[string]int64{}}
	if err := w.database.Pool.QueryRow(ctx, `
		select coalesce(pg_get_expr(d.adbin, d.adrelid), ''),
		       coalesce((select string_agg(p.key || '=' || case when r.project_key is null then 'none' else coalesce(r.rank_order, 'null') end, ',' order by p.key)
		        from projects p left join project_rank_orders r on r.project_key = p.key), '')
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'`).Scan(&state.defaultValue, &state.values); err != nil {
		t.Fatalf("read the default of project_rank_orders.rank_order and the projects' rows: %v", err)
	}
	rows, err := w.database.Pool.Query(ctx, `select key, last_seq from projects`)
	if err != nil {
		t.Fatalf("read the projects' last_seq: %v", err)
	}
	for rows.Next() {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			t.Fatal(err)
		}
		state.lastSeq[key] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = w.database.Pool.Query(ctx, `select project_key, revision from delivery_rank_project_revisions`)
	if err != nil {
		t.Fatalf("read the projects' rank revisions: %v", err)
	}
	for rows.Next() {
		var key string
		var revision int64
		if err := rows.Scan(&key, &revision); err != nil {
			t.Fatal(err)
		}
		state.revisions[key] = revision
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = w.database.Pool.Query(ctx, `select project_key, seq, actor, payload from events where type = 'project.updated' order by id`)
	if err != nil {
		t.Fatalf("read the project.updated events: %v", err)
	}
	for rows.Next() {
		var update rankUpdate
		var actor, payload []byte
		if err := rows.Scan(&update.project, &update.seq, &actor, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(actor, &update.actor); err != nil {
			t.Fatalf("decode the actor %s: %v", actor, err)
		}
		if err := json.Unmarshal(payload, &update.payload); err != nil {
			t.Fatalf("decode the payload %s: %v", payload, err)
		}
		state.updates = append(state.updates, update)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return state
}

func requireUntouched(t *testing.T, w rankWorld, what string) {
	t.Helper()
	state := w.state(t)
	if want := "ALSO=priority_first,ELDER=none,PLAIN=board_rank_alone,WIRED=null"; state.defaultValue != "" || state.values != want || len(state.updates) != 0 {
		t.Fatalf("%s: default %q, rows %s and %d project.updated events, want no default, the rows the release before stored (%s) and none",
			what, state.defaultValue, state.values, len(state.updates), want)
	}
	if want := map[string]int64{"ALSO": 0, "ELDER": 0, "PLAIN": 0, "WIRED": 0}; !maps.Equal(state.lastSeq, want) {
		t.Fatalf("%s: the projects' last_seq is %v, want %v", what, state.lastSeq, want)
	}
}

func requireCutover(t *testing.T, w rankWorld, before rankState, what string) {
	t.Helper()
	state := w.state(t)
	if state.defaultValue != "'one_board_order'::text" {
		t.Fatalf("%s: the default of project_rank_orders.rank_order is %q, want one_board_order", what, state.defaultValue)
	}
	if want := "ALSO=one_board_order,ELDER=one_board_order,PLAIN=one_board_order,WIRED=one_board_order"; state.values != want {
		t.Fatalf("%s: the projects' rows are %s, want %s", what, state.values, want)
	}
	added := state.updates[len(before.updates):]
	var projects []string
	for _, update := range added {
		projects = append(projects, update.project)
	}
	if !slices.Equal(projects, []string{"ALSO", "ELDER", "PLAIN", "WIRED"}) {
		t.Fatalf("%s: the cutover appended project.updated for %v, want one for each project in key order, ALSO, ELDER, PLAIN and WIRED, whether or not it has a Legion setting", what, projects)
	}
	for _, update := range added {
		if update.actor.Kind != model.DeliveryRankCutoverActor.Kind || update.actor.ID != model.DeliveryRankCutoverActor.ID {
			t.Errorf("%s: %s's project.updated names %s:%s, want the cutover's system actor", what, update.project, update.actor.Kind, update.actor.ID)
		}
		if key := string(update.payload["key"]); key != `"`+update.project+`"` {
			t.Errorf("%s: %s's project.updated carries the project %s", what, update.project, key)
		}
		if got, carried := update.payload["rank_order"]; carried {
			t.Errorf("%s: %s's project.updated carries rank_order %s, want the project as a project read gives it, with none", what, update.project, got)
		}
		if want := before.lastSeq[update.project] + 1; update.seq != want || state.lastSeq[update.project] != want {
			t.Errorf("%s: %s's project.updated has seq %d and the project's last_seq is %d, want both %d", what, update.project, update.seq, state.lastSeq[update.project], want)
		}
		if want := before.revisions[update.project] + 1; string(update.payload["rank_revision"]) != fmt.Sprint(want) || state.revisions[update.project] != want {
			t.Errorf("%s: %s's project.updated carries rank_revision %s and the project's revision is %d, want both %d",
				what, update.project, update.payload["rank_revision"], state.revisions[update.project], want)
		}
	}
}

func (w rankWorld) received(t *testing.T, stream <-chan model.Event) []string {
	t.Helper()
	const marker = "test.marker"
	w.broker.Publish(model.Event{Type: marker})
	var got []string
	for event := range stream {
		if event.Type == marker {
			return got
		}
		got = append(got, fmt.Sprintf("%s %s", event.Type, event.Project))
	}
	t.Fatalf("the broker ended the subscription after %v, before the marker", got)
	return nil
}

func TestTheDeliveryRankCutoverIsMadeOnceTheFleetAgreesOnTheBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRankWorld(t)
	stream, unsubscribe := w.broker.Subscribe()
	defer unsubscribe()
	first := w.announcer(rankFirst)

	before := register(t, w.database, rankBefore)
	rolled := register(t, w.database, rankFirst)
	first.pass(ctx)
	requireUntouched(t, w, "a pass while the release before and the cutover's release both serve")

	deregister(t, before)
	untouched := w.state(t)
	first.pass(ctx)
	requireCutover(t, w, untouched, "the pass that finds the cutover's release alone")
	if got := w.received(t, stream); !slices.Equal(got, []string{"project.updated ALSO", "project.updated ELDER", "project.updated PLAIN", "project.updated WIRED"}) {
		t.Errorf("the broker was handed %v, want the cutover's four project.updated events, one for each project in key order", got)
	}
	if rows := announcements(t, w.database); len(rows) != 1 || rows[0].commit != rankFirst {
		t.Errorf("the announcements are %+v, want the one of %s, made with the cutover", rows, rankFirst)
	}
	if _, err := w.database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('LATER', 'Created after the cutover', 'alice');
		insert into project_rank_orders (project_key) values ('LATER')`); err != nil {
		t.Fatalf("create a project after the cutover: %v", err)
	}
	var later *string
	if err := w.database.Pool.QueryRow(ctx, `select rank_order from project_rank_orders where project_key = 'LATER'`).Scan(&later); err != nil {
		t.Fatal(err)
	}
	if later == nil || *later != "one_board_order" {
		t.Fatalf("a project created after the cutover holds %v, want the default one_board_order", later)
	}

	made := w.state(t)
	deregister(t, rolled)
	restarted := []*processes.Registration{register(t, w.database, rankFirst), register(t, w.database, rankFirst)}
	first.pass(ctx)
	deregister(t, restarted...)
	register(t, w.database, rankLater)
	w.announcer(rankLater).pass(ctx)
	if again := w.state(t); len(again.updates) != len(made.updates) || !maps.Equal(again.lastSeq, made.lastSeq) || again.values != made.values || again.defaultValue != made.defaultValue {
		t.Fatalf("a restart and a later build of the release made the cutover again: %d project.updated events and last_seq %v, want %d and %v",
			len(again.updates), again.lastSeq, len(made.updates), made.lastSeq)
	}
	if got := w.received(t, stream); len(got) != 0 {
		t.Errorf("a later agreement handed the broker %v, want nothing", got)
	}
	if rows := announcements(t, w.database); len(rows) != 2 || rows[1].commit != rankLater {
		t.Errorf("the announcements are %+v, want %s's and then %s's", rows, rankFirst, rankLater)
	}
}

func TestADeliveryRankRollbackHoldsAcrossRestartsUntilTheReleaseBeforeServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRankWorld(t)
	first := w.announcer(rankFirst)
	rolled := register(t, w.database, rankFirst)
	untouched := w.state(t)
	first.pass(ctx)
	requireCutover(t, w, untouched, "the first agreement")

	down, err := os.ReadFile(cutoverDownMigration)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.RunScript(ctx, w.database.Pool, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	rolledBack := w.state(t)
	if want := "ALSO=board_rank_alone,ELDER=board_rank_alone,PLAIN=board_rank_alone,WIRED=board_rank_alone"; rolledBack.defaultValue != "" || rolledBack.values != want {
		t.Fatalf("after the down migration the default is %q and the projects' rows are %s, want no default and %s", rolledBack.defaultValue, rolledBack.values, want)
	}
	var recorded bool
	if err := w.database.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = 20261207062052)`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if !recorded {
		t.Fatal("the down migration deleted the version row of 20261207062052, so a restart applies the widening again")
	}
	requireRolledBack := func(what string) {
		t.Helper()
		if again := w.state(t); again.defaultValue != "" || again.values != rolledBack.values || len(again.updates) != len(rolledBack.updates) {
			t.Fatalf("%s left the default %q, the values %s and %d events, want the rollback's: no default, %s and %d",
				what, again.defaultValue, again.values, len(again.updates), rolledBack.values, len(rolledBack.updates))
		}
	}
	first.pass(ctx)
	requireRolledBack("a pass of the cutover's release after the down migration")

	deregister(t, rolled)
	if err := w.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate as the boot of the restarted process does: %v", err)
	}
	restarted := register(t, w.database, rankFirst)
	w.announcer(rankFirst).pass(ctx)
	requireRolledBack("a restart of the cutover's release before the release before serves")

	deregister(t, restarted)
	earlier := register(t, w.database, rankBefore)
	New(Deps{Pool: w.database.Pool, Commit: rankBefore, TupleKinds: func() []string { return nil }}).pass(ctx)
	if rows := announcements(t, w.database); len(rows) != 2 || rows[1].commit != rankBefore {
		t.Fatalf("the announcements are %+v, want %s's and then the release before's, %s", rows, rankFirst, rankBefore)
	}
	requireRolledBack("the release before serving alone")
	deregister(t, earlier)
	if err := w.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate as the next boot of the cutover's release does: %v", err)
	}
	register(t, w.database, rankFirst)
	w.announcer(rankFirst).pass(ctx)
	requireCutover(t, w, rolledBack, "the agreement after the release before served")
}

func TestNoDeliveryRankCutoverIsMadeOverTheNarrowedCheckOfAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := rankWorld{database: storetest.Open(t), broker: events.NewBroker()}
	stream, unsubscribe := w.broker.Subscribe()
	defer unsubscribe()
	if empty := w.state(t); empty.defaultValue != "" || empty.values != "" || len(empty.updates) != 0 {
		t.Fatalf("the database holds default %q, rows %q and %d project.updated events, want an empty one", empty.defaultValue, empty.values, len(empty.updates))
	}
	down, err := os.ReadFile(cutoverDownMigration)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.RunScript(ctx, w.database.Pool, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}

	first := w.announcer(rankFirst)
	serving := register(t, w.database, rankFirst)
	if _, err := first.announce(ctx); err == nil || !strings.Contains(err.Error(), "admits no one_board_order") {
		t.Fatalf("a pass over the narrowed check answered %v, want the cutover's refusal naming the check", err)
	}
	if refused := w.state(t); refused.defaultValue != "" || refused.values != "" || len(refused.updates) != 0 {
		t.Fatalf("a refused cutover left default %q, rows %q and %d project.updated events, want none of them", refused.defaultValue, refused.values, len(refused.updates))
	}
	if rows := announcements(t, w.database); len(rows) != 0 {
		t.Fatalf("a refused cutover left the announcements %+v, want none", rows)
	}
	if got := w.received(t, stream); len(got) != 0 {
		t.Fatalf("a refused cutover handed the broker %v, want nothing", got)
	}

	deregister(t, serving)
	earlier := register(t, w.database, rankBefore)
	New(Deps{Pool: w.database.Pool, Commit: rankBefore, TupleKinds: func() []string { return nil }}).pass(ctx)
	deregister(t, earlier)
	if err := w.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate as the next boot of the cutover's release does: %v", err)
	}
	register(t, w.database, rankFirst)
	first.pass(ctx)
	if made := w.state(t); made.defaultValue != "'one_board_order'::text" || made.values != "" || len(made.updates) != 0 {
		t.Fatalf("the agreement after the release before served left default %q, rows %q and %d project.updated events, want the default one_board_order alone", made.defaultValue, made.values, len(made.updates))
	}
	if rows := announcements(t, w.database); len(rows) != 2 || rows[0].commit != rankBefore || rows[1].commit != rankFirst {
		t.Errorf("the announcements are %+v, want the release before's and then %s's, made with the cutover", rows, rankFirst)
	}
}

func TestADeliveryRankCutoverWhoseEventAppendFailsChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newRankWorld(t)
	stream, unsubscribe := w.broker.Subscribe()
	defer unsubscribe()
	if _, err := w.database.Pool.Exec(ctx, `
		create function refuse_wired_update() returns trigger language plpgsql as $$
		begin
			if new.type = 'project.updated' and new.project_key = 'WIRED' then
				raise exception 'refused WIRED''s project.updated';
			end if;
			return new;
		end $$;
		create trigger refuse_wired_update before insert on events for each row execute function refuse_wired_update()`); err != nil {
		t.Fatalf("refuse WIRED's project.updated: %v", err)
	}
	first := w.announcer(rankFirst)
	register(t, w.database, rankFirst)
	if _, err := first.announce(ctx); err == nil || !strings.Contains(err.Error(), "refused WIRED's project.updated") {
		t.Fatalf("the pass whose append of WIRED's event fails answered %v, want that refusal", err)
	}
	requireUntouched(t, w, "a cutover whose event append failed")
	if rows := announcements(t, w.database); len(rows) != 0 {
		t.Fatalf("a cutover whose event append failed left the announcements %+v, want none", rows)
	}
	if got := w.received(t, stream); len(got) != 0 {
		t.Fatalf("a cutover whose event append failed handed the broker %v, want nothing", got)
	}

	if _, err := w.database.Pool.Exec(ctx, `drop trigger refuse_wired_update on events`); err != nil {
		t.Fatal(err)
	}
	untouched := w.state(t)
	first.pass(ctx)
	requireCutover(t, w, untouched, "the pass once the append is allowed")
}
