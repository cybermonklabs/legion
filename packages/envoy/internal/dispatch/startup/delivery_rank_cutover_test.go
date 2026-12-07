package startup

// The delivery-rank cutover (api.DeliveryRankCutover) as cmd/dispatch runs it: the hook of an
// announcer (Deps.Agreed), in the transaction of each pass that finds every live server process
// serving the announcer's own stamped commit.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The release before the cutover's (INFRA-7240), and two builds of the cutover's release.
const (
	rankBefore = "7240724072407240724072407240724072407240"
	rankFirst  = "6648664866486648664866486648664866486648"
	rankLater  = "6649664966496649664966496649664966496649"
)

// cutoverDownMigration is the rollback script of the migration that admits the cutover's value.
const cutoverDownMigration = "../store/migrations/20261206234136_project_rank_order_one_board_order.down.sql"

// rankWorld is a database holding three projects as the release before leaves them - ALSO with
// priority_first stored, PLAIN with board_rank_alone, WIRED with no value - of which ALSO and
// WIRED have a Legion setting, and the broker the cutover's events are handed to.
type rankWorld struct {
	database *store.Store
	broker   *events.Broker
}

func newRankWorld(t *testing.T) rankWorld {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee, rank_order) values
		  ('ALSO', 'Also wired', 'alice', 'priority_first'),
		  ('PLAIN', 'No daemon', 'alice', 'board_rank_alone'),
		  ('WIRED', 'Wired', 'alice', null);
		insert into legion_settings (project, state_url, created_by) values
		  ('ALSO', 'http://also.internal.example', '{"kind":"user","id":"alice"}'),
		  ('WIRED', 'http://wired.internal.example', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatalf("seed the projects as the release before leaves them: %v", err)
	}
	return rankWorld{database: database, broker: events.NewBroker()}
}

// announcer is the announcer of a process of build commit, with the cutover as its hook, as
// cmd/dispatch builds it.
func (w rankWorld) announcer(commit string) *Announcer {
	return New(Deps{
		Pool: w.database.Pool, Commit: commit, TupleKinds: func() []string { return nil },
		Agreed: api.DeliveryRankCutover(api.Deps{Store: w.database, Events: w.broker}),
	})
}

// rankState is what the cutover changes: the column's default as the catalog prints it ("" for
// none), every project's stored value (key=value in key order, null for none), every project's
// last_seq, and each project.updated event, in id order.
type rankState struct {
	defaultValue string
	values       string
	lastSeq      map[string]int64
	updates      []rankUpdate
}

// rankUpdate is one project.updated event: its project, its sequence, its actor and the members
// of its payload.
type rankUpdate struct {
	project string
	seq     int64
	actor   model.Actor
	payload map[string]json.RawMessage
}

func (w rankWorld) state(t *testing.T) rankState {
	t.Helper()
	ctx := context.Background()
	state := rankState{lastSeq: map[string]int64{}}
	if err := w.database.Pool.QueryRow(ctx, `
		select coalesce(pg_get_expr(d.adbin, d.adrelid), ''),
		       (select string_agg(key || '=' || coalesce(rank_order, 'null'), ',' order by key) from projects)
		from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = 'projects'::regclass and a.attname = 'rank_order'`).Scan(&state.defaultValue, &state.values); err != nil {
		t.Fatalf("read the default and the values of projects.rank_order: %v", err)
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

// requireUntouched fails t unless the cutover changed nothing of before: no default, the values
// the release before stored, every last_seq and no project.updated event.
func requireUntouched(t *testing.T, w rankWorld, what string) {
	t.Helper()
	state := w.state(t)
	if state.defaultValue != "" || state.values != "ALSO=priority_first,PLAIN=board_rank_alone,WIRED=null" || len(state.updates) != 0 {
		t.Fatalf("%s: default %q, values %s and %d project.updated events, want no default, the values the release before stored and none",
			what, state.defaultValue, state.values, len(state.updates))
	}
	if want := map[string]int64{"ALSO": 0, "PLAIN": 0, "WIRED": 0}; !maps.Equal(state.lastSeq, want) {
		t.Fatalf("%s: the projects' last_seq is %v, want %v", what, state.lastSeq, want)
	}
}

// requireCutover fails t unless the cutover is made, as the state before it was: one_board_order
// the default and every value, and, after the events of before, one project.updated for each
// project with a Legion setting alone, as Dispatch's cutover actor, with the project as a project
// read gives it, with no rank_order, its sequence the project's next and now its last_seq.
func requireCutover(t *testing.T, w rankWorld, before rankState, what string) {
	t.Helper()
	state := w.state(t)
	if state.defaultValue != "'one_board_order'::text" {
		t.Fatalf("%s: the default of projects.rank_order is %q, want one_board_order", what, state.defaultValue)
	}
	if want := "ALSO=one_board_order,PLAIN=one_board_order,WIRED=one_board_order"; state.values != want {
		t.Fatalf("%s: the projects hold %s, want %s", what, state.values, want)
	}
	added := state.updates[len(before.updates):]
	var projects []string
	for _, update := range added {
		projects = append(projects, update.project)
	}
	if !slices.Equal(projects, []string{"ALSO", "WIRED"}) {
		t.Fatalf("%s: the cutover appended project.updated for %v, want one for each project with a Legion setting, ALSO and WIRED", what, projects)
	}
	for _, update := range added {
		if update.actor.Kind != deliveryrank.CutoverActor.Kind || update.actor.ID != deliveryrank.CutoverActor.ID {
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
	}
	if state.lastSeq["PLAIN"] != before.lastSeq["PLAIN"] {
		t.Errorf("%s: PLAIN, which has no Legion setting, moved from last_seq %d to %d", what, before.lastSeq["PLAIN"], state.lastSeq["PLAIN"])
	}
}

// received is every event the broker hands its subscriber within a moment.
func received(stream <-chan model.Event) []string {
	var got []string
	for {
		select {
		case event := <-stream:
			got = append(got, fmt.Sprintf("%s %s", event.Type, event.Project))
		case <-time.After(200 * time.Millisecond):
			return got
		}
	}
}

// While a process of the release before is live beside one of the cutover's release, no pass of
// the latter makes the cutover. Once the release before's process goes, the next pass makes it,
// once: it stores one_board_order as the default and in every row, appends one project.updated
// for each project with a Legion setting, which moves that project's last_seq, and hands those
// events to the broker once the transaction has committed. A project created after it takes the
// default. A later agreement, a restart on the same build or a later build of the release, makes
// no second cutover: no event is appended and no sequence moves.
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
	if got := received(stream); !slices.Equal(got, []string{"project.updated ALSO", "project.updated WIRED"}) {
		t.Errorf("the broker was handed %v, want the cutover's two project.updated events", got)
	}
	if rows := announcements(t, w.database); len(rows) != 1 || rows[0].commit != rankFirst {
		t.Errorf("the announcements are %+v, want the one of %s, made with the cutover", rows, rankFirst)
	}
	if _, err := w.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('LATER', 'Created after the cutover', 'alice')`); err != nil {
		t.Fatalf("create a project after the cutover: %v", err)
	}
	var later *string
	if err := w.database.Pool.QueryRow(ctx, `select rank_order from projects where key = 'LATER'`).Scan(&later); err != nil {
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
	if again := w.state(t); len(again.updates) != len(made.updates) || !maps.Equal(again.lastSeq, made.lastSeq) || again.values != made.values {
		t.Fatalf("a restart and a later build of the release made the cutover again: %d project.updated events and last_seq %v, want %d and %v",
			len(again.updates), again.lastSeq, len(made.updates), made.lastSeq)
	}
	if got := received(stream); len(got) != 0 {
		t.Errorf("a later agreement handed the broker %v, want nothing", got)
	}
	if rows := announcements(t, w.database); len(rows) != 2 || rows[1].commit != rankLater {
		t.Errorf("the announcements are %+v, want %s's and then %s's", rows, rankFirst, rankLater)
	}
}

// The rollback script undoes the cutover. While a process of the cutover's release still serves
// alone, its next pass tries the cutover again, which the narrowed check refuses, so nothing of the
// rollback is undone. Once a build of the cutover's release boots again, which applies the
// migration again, the next agreement makes the cutover again.
func TestTheDeliveryRankCutoverIsMadeAgainAfterTheDownMigration(t *testing.T) {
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
	if _, err := w.database.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	rolledBack := w.state(t)
	if rolledBack.defaultValue != "" || rolledBack.values != "ALSO=board_rank_alone,PLAIN=board_rank_alone,WIRED=board_rank_alone" {
		t.Fatalf("after the down migration the default is %q and the projects hold %s, want no default and board_rank_alone in each", rolledBack.defaultValue, rolledBack.values)
	}
	first.pass(ctx)
	if again := w.state(t); again.defaultValue != "" || again.values != rolledBack.values || len(again.updates) != len(rolledBack.updates) {
		t.Fatalf("a pass of the cutover's release after the down migration left the default %q, the values %s and %d events, want the rollback's: no default, %s and %d",
			again.defaultValue, again.values, len(again.updates), rolledBack.values, len(rolledBack.updates))
	}

	// Dispatch goes back to the release before, and then a later build of the cutover's release
	// boots, whose migrate applies the migration the down script took back.
	deregister(t, rolled)
	if err := w.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate as the next boot of the cutover's release does: %v", err)
	}
	register(t, w.database, rankLater)
	w.announcer(rankLater).pass(ctx)
	requireCutover(t, w, rolledBack, "the agreement after the rollback")
}

// The cutover's writes and its events commit together. With every append of WIRED's project.updated
// refused, the pass appends ALSO's first and then fails, and its transaction leaves nothing:
// neither the default nor any value nor any event nor the announcement it would have made, and the
// broker is handed nothing. The next pass, with the append allowed, makes the cutover.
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
	if got := received(stream); len(got) != 0 {
		t.Fatalf("a cutover whose event append failed handed the broker %v, want nothing", got)
	}

	if _, err := w.database.Pool.Exec(ctx, `drop trigger refuse_wired_update on events`); err != nil {
		t.Fatal(err)
	}
	untouched := w.state(t)
	first.pass(ctx)
	requireCutover(t, w, untouched, "the pass once the append is allowed")
}
