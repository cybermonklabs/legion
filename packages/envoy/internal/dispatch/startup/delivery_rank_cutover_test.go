package startup

// The delivery-rank cutover (api.DeliveryRankCutover) as cmd/dispatch runs it: the hook of an
// announcer (Deps.Agreed), in the transaction of each pass that finds every live server process
// serving the announcer's own stamped commit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The release before the cutover's, which stores the setting in a table, and two builds of the
// cutover's release.
const (
	rankBefore = "8306830683068306830683068306830683068306"
	rankFirst  = "6648664866486648664866486648664866486648"
	rankLater  = "6649664966496649664966496649664966496649"
)

// cutoverDownMigration is the rollback script of the migration that admits the cutover's value.
const cutoverDownMigration = "../store/migrations/20261207062052_project_rank_orders_one_board_order.down.sql"

// rankWorld is a database holding four projects as the release before leaves them, each with its
// row of project_rank_orders - ALSO's holding priority_first, PLAIN's board_rank_alone, WIRED's
// null, as that release's create writes it - but ELDER, created before that release, which has
// none; of them ALSO and WIRED have a Legion setting, and ELDER and PLAIN, with none, show that
// the cutover's event goes to a project with no Legion setting too. It holds too the broker the
// cutover's events are handed to.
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

// announcer is the announcer of a process of build commit, with the cutover as its hook, as
// cmd/dispatch builds it.
func (w rankWorld) announcer(commit string) *Announcer {
	return New(Deps{
		Pool: w.database.Pool, Commit: commit, TupleKinds: func() []string { return nil },
		Agreed: api.DeliveryRankCutover(api.Deps{Store: w.database, Events: w.broker}, commit),
	})
}

// rankState is what the cutover changes: the default of project_rank_orders.rank_order as the
// catalog prints it ("" for none), every project's row of that table (key=value in key order, null
// for a row that holds none, none for a project with no row), every project's last_seq and rank
// revision (0 for a project with no revision row), and each project.updated event, in id order.
type rankState struct {
	defaultValue string
	values       string
	lastSeq      map[string]int64
	revisions    map[string]int64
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

// requireUntouched fails t unless the cutover changed nothing of before: no default, the rows the
// release before stored and ELDER with none, every last_seq and no project.updated event.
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

// requireCutover fails t unless the cutover is made, as the state before it was: one_board_order
// the default and in every project's row, ELDER's inserted, and, after the events of before, one
// project.updated for each of the four projects in key order, ALSO, ELDER, PLAIN and WIRED, those
// with no Legion setting (ELDER and PLAIN) as those with one, as Dispatch's cutover actor, with
// the project as a project read gives it, with no rank_order, its sequence the project's next and
// now its last_seq, and its rank_revision the project's revision before plus one and now its
// revision: a daemon of this release takes no decision whose revision of the project is earlier.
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
// once: it makes one_board_order the default of project_rank_orders.rank_order, stores it in every
// row, inserts a row holding it for ELDER, which had none, appends one project.updated for each of
// the four projects in key order, ELDER and PLAIN, which have no Legion setting, as well as ALSO
// and WIRED, which have one, each moving its project's last_seq, and hands those events to the
// broker once the transaction has committed. A project created after it, whose row names only its
// key as every project create's does, takes the default. A later agreement, a restart on the same
// build or a later build of the release, makes no second cutover: no row changes, no event is
// appended and no sequence moves.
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
	if got := received(stream); !slices.Equal(got, []string{"project.updated ALSO", "project.updated ELDER", "project.updated PLAIN", "project.updated WIRED"}) {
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
	if got := received(stream); len(got) != 0 {
		t.Errorf("a later agreement handed the broker %v, want nothing", got)
	}
	if rows := announcements(t, w.database); len(rows) != 2 || rows[1].commit != rankLater {
		t.Errorf("the announcements are %+v, want %s's and then %s's", rows, rankFirst, rankLater)
	}
}

// The rollback script puts every project on board_rank_alone and narrows the check: no default,
// board_rank_alone in every project's row, ELDER's included. It keeps the migration's version row,
// the record a restart honours. While a process of the cutover's release still serves alone, its
// next pass tries the cutover again, which the narrowed check refuses. A restart of that build
// before the release before serves, whose boot applies nothing since the version is recorded,
// makes no cutover either: the fleet's latest agreement is still on this build. Once the release
// before has served alone, its agreement announced, the next agreement on a build of the cutover's
// release, the same build here, widens the check again and makes the cutover again.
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
	if _, err := w.database.Pool.Exec(ctx, string(down)); err != nil {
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

	// The process restarts on the same build before the release before serves: its boot migrates.
	deregister(t, rolled)
	if err := w.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate as the boot of the restarted process does: %v", err)
	}
	restarted := register(t, w.database, rankFirst)
	w.announcer(rankFirst).pass(ctx)
	requireRolledBack("a restart of the cutover's release before the release before serves")

	// Dispatch goes back to the release before, whose process announces its build and runs no
	// cutover, and then the cutover's release rolls forward again.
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

// On a database that holds no project the rollback script leaves no row whose write could refuse
// the cutover's value, so the cutover reads the narrowed check from the catalogue itself. While a
// process of the cutover's release still serves alone after the down script, with no build
// announced yet, its pass refuses the cutover, naming the check, and leaves nothing: no default,
// which every project the release before creates next would take, no row, no event, no
// announcement, and nothing handed to the broker. A boot applies nothing, since the script keeps
// the version recorded. Once the release before has served alone, its agreement announced, the
// next agreement on this build widens the check and makes the cutover: the default alone, since no
// project needs a row or an event.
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
	if _, err := w.database.Pool.Exec(ctx, string(down)); err != nil {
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
	if got := received(stream); len(got) != 0 {
		t.Fatalf("a refused cutover handed the broker %v, want nothing", got)
	}

	// The release before serves alone and announces its build; then this build boots again, whose
	// migrate applies nothing.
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

// The cutover's writes and its events commit together. With every append of WIRED's project.updated
// refused, the pass appends the events of ALSO, ELDER and PLAIN first and then fails, and its
// transaction leaves nothing: neither the default nor any value nor any event nor the announcement
// it would have made, and the broker is handed nothing. The next pass, with the append allowed,
// makes the cutover.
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

// cutoverHeldSpan is how long the test of the cutover's lock waits holds the lock the cutover
// tries: past several of the announcer's attempts, each of which waits for it outside the
// announcing transaction for at most statementTimeout.
const cutoverHeldSpan = 4 * time.Second

// cutoverWaitedInside is the longest an announcing backend, one that holds announceLock, may be
// seen waiting for a lock: each lock the cutover takes inside the announcing transaction is a try
// that waits 1 ms, which a sample sees older only by the node's scheduling.
const cutoverWaitedInside = 100 * time.Millisecond

// cutoverAnnouncingOpen is the longest an announcing transaction may be seen open: one whose locks
// are tries reads the fleet and writes a few rows of four projects, where one that waits inside for
// a held lock stays open until statementTimeout ends it.
const cutoverAnnouncingOpen = time.Second

// cutoverSample reads, of the database's backends other than the holder's ($1) and the reader's,
// the announcing ones, which hold announceLock (classid $2, objid $3): those waiting for a lock
// whose request has waited past $4 milliseconds, and those whose transaction has been open past $5
// milliseconds; and the requests for project_rank_orders in access exclusive mode still queued by
// a backend that is not announcing, which only a wait outside the announcing transaction sends.
const cutoverSample = `
	with backends as (
		select a.pid, a.xact_start, ` + lockwaittest.Waiting + ` as waiting,
			(select min(l.waitstart) from pg_locks l where l.pid = a.pid and not l.granted) as waiting_since,
			exists (select from pg_locks h where h.pid = a.pid and h.granted and h.locktype = 'advisory'
				and h.classid = $2::bigint::oid and h.objid = $3::bigint::oid and h.objsubid = 1) as announcing
		from pg_stat_activity a
		where a.datname = current_database() and a.pid <> $1 and a.pid <> pg_backend_pid())
	select
		count(*) filter (where announcing and waiting and waiting_since < clock_timestamp() - make_interval(secs => $4::float8 / 1000)),
		count(*) filter (where announcing and xact_start < clock_timestamp() - make_interval(secs => $5::float8 / 1000)),
		(select count(*) from pg_locks q join backends b on b.pid = q.pid
			where q.locktype = 'relation' and q.relation = 'project_rank_orders'::regclass
				and q.mode = 'AccessExclusiveLock' and not q.granted and not b.announcing)
	from backends`

// outsideWaits counts the waits outside the announcing transaction of an announcer whose hook it
// wraps (agreed): each WaitOutside of a lock the hook found held, and of those the ones begun while
// a backend held announceLock, which only an announcing transaction holds.
type outsideWaits struct {
	pool          *store.Pool
	waits, inside atomic.Int64
}

// agreed is hook with each lock it found held (heldOutside) waited for through o.
func (o *outsideWaits) agreed(hook func(context.Context, pgx.Tx) (func(), error)) func(context.Context, pgx.Tx) (func(), error) {
	return func(ctx context.Context, tx pgx.Tx) (func(), error) {
		committed, err := hook(ctx, tx)
		var held heldOutside
		if errors.As(err, &held) {
			return committed, countedWait{error: err, held: held, waits: o}
		}
		return committed, err
	}
}

// countedWait is a lock the hook found held, whose wait outside waits counts.
type countedWait struct {
	error
	held  heldOutside
	waits *outsideWaits
}

func (c countedWait) Unwrap() error { return c.error }

func (c countedWait) WaitOutside(ctx context.Context) error {
	c.waits.waits.Add(1)
	var announcing bool
	if err := c.waits.pool.QueryRow(ctx, `
		select exists (select from pg_locks where locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = $1::bigint::oid and objid = $2::bigint::oid and objsubid = 1)`,
		announceLock>>32, announceLock&0xffffffff).Scan(&announcing); err != nil {
		return err
	}
	if announcing {
		c.waits.inside.Add(1)
	}
	return c.held.WaitOutside(ctx)
}

// Every lock the cutover takes is a try inside the announcing transaction: the table lock of
// project_rank_orders, which a project create in flight holds in row exclusive mode and a
// migration in access exclusive mode, refused to its default's write or to its check's read, and a
// project's owner lock another writer holds. While another transaction holds one past several of
// the announcer's attempts, no announcing backend waits for a lock past a try and no announcing
// transaction stays open past cutoverAnnouncingOpen; the cutover waits for the lock outside the
// announcing transaction, at least twice, each wait begun with no backend holding announceLock;
// and that wait queues no request for the table in access exclusive mode, behind which every later
// locker of the table would queue inside its own transaction. Once the holder ends, an attempt
// makes the cutover.
func TestTheDeliveryRankCutoverWaitsForItsLocksOutsideTheAnnouncingTransaction(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name string
		hold func(ctx context.Context, tx pgx.Tx) error
	}{
		{"a project create in flight", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table project_rank_orders in row exclusive mode`)
			return err
		}},
		{"a migration holding the table", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table project_rank_orders in access exclusive mode`)
			return err
		}},
		{"a project's owner held", func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("PLAIN"))
		}},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newRankWorld(t)
			register(t, w.database, rankFirst)
			untouched := w.state(t)
			holder, err := w.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := held.hold(ctx, holder); err != nil {
				t.Fatalf("hold %s: %v", held.name, err)
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			waits := &outsideWaits{pool: w.database.Pool}
			first := w.announcer(rankFirst)
			first.deps.Agreed = waits.agreed(first.deps.Agreed)
			stop, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for {
					first.pass(ctx)
					select {
					case <-stop:
						return
					case <-tick.C:
					}
				}
			}()
			waitedInside, openInside, queuedOutside := 0, 0, 0
			for sampled := time.Now(); time.Since(sampled) < cutoverHeldSpan; {
				var waited, open, queued int
				if err := w.database.Pool.QueryRow(ctx, cutoverSample, int64(holderPID), announceLock>>32, announceLock&0xffffffff,
					cutoverWaitedInside.Milliseconds(), cutoverAnnouncingOpen.Milliseconds()).Scan(&waited, &open, &queued); err != nil {
					t.Fatalf("sample the announcing backends and the table's queue: %v", err)
				}
				waitedInside, openInside, queuedOutside = waitedInside+waited, openInside+open, queuedOutside+queued
				testwait.Span(t, 20*time.Millisecond, "the samples are spread across the hold, which is the stimulus: no state of the announcer shows how long it has waited")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the cutover once the holder let go", func() (string, bool) {
				state := w.state(t)
				return state.defaultValue, state.defaultValue == "'one_board_order'::text"
			})
			close(stop)
			testwait.Receive(t, "the announcer's passes to end", done)
			if waitedInside > 0 {
				t.Errorf("%d samples saw an announcing transaction wait past %s for a lock while %s: the cutover waited inside it", waitedInside, cutoverWaitedInside, held.name)
			}
			if openInside > 0 {
				t.Errorf("%d samples saw an announcing transaction open past %s while %s: the cutover waited inside it", openInside, cutoverAnnouncingOpen, held.name)
			}
			if queuedOutside > 0 {
				t.Errorf("%d samples saw a request for project_rank_orders in access exclusive mode queued outside the announcing transaction while %s: the wait outside queued every later locker of the table behind it", queuedOutside, held.name)
			}
			if got := waits.waits.Load(); got < 2 {
				t.Errorf("the cutover waited outside the announcing transaction %d times while %s, want at least 2", got, held.name)
			}
			if got := waits.inside.Load(); got > 0 {
				t.Errorf("%d of the cutover's waits outside began while a backend held announceLock while %s, want none: the announcing transaction was still open", got, held.name)
			}
			requireCutover(t, w, untouched, "the attempt after "+held.name+" ended")
		})
	}
}
