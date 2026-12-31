package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openSessionTuplesStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database := openTestStore(t)
	classes := graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	prepareSessionTuplesStore(t, database, classes, nil)
	return database, classes
}

func sessionTuplesFixture(t *testing.T) func(*testing.T) (*Store, RowSecurityList) {
	t.Helper()
	statements := renderTestPropagation(t, graphPropagationClasses(), graphRowSecurityTables)
	return func(t *testing.T) (*Store, RowSecurityList) {
		t.Helper()
		database := openTestStore(t)
		classes := graphPropagationClasses()
		installRenderedPropagation(t, database, statements, graphRowSecurityTables)
		prepareSessionTuplesStore(t, database, classes, nil)
		return database, classes
	}
}

func prepareSessionTuplesStore(t *testing.T, database *Store, classes RowSecurityList, projectCreatedAt *time.Time) {
	t.Helper()
	setSessionHistory(t, database, "-infinity")
	for _, project := range []string{"ALPHA", "BETA"} {
		values := map[string]any{"key": project}
		if projectCreatedAt != nil {
			values["created_at"] = *projectCreatedAt
		}
		plant(t, database, "projects", values)
	}
	applySessionTuplesControl(t, database, classes)
}

func sessionTupleNode(t *testing.T, database *Store, kind, id string) {
	t.Helper()
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1::text, $2::text, $1::text, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, kind, id)
}

func sessionTupleSeed(t *testing.T, database *Store, session string, incoming, outgoing, values int) {
	t.Helper()
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'person', 'carol', 'mentions', 'session', $1::text, '2026-12-27'::timestamptz + n * interval '1 microsecond', '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, incoming)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'session', $1::text, 'mentions', 'person', 'carol', '2026-12-27'::timestamptz + n * interval '1 microsecond', '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, outgoing)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'session', $1::text, 'attribute', 'value', n::text, now(), '{"kind":"user","id":"carol"}', 0
		from generate_series(1, $2::integer) n`, session, values)
}

func sessionTupleUse(t *testing.T, database *Store, session, project string) {
	t.Helper()
	settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "carol", Project: project, Projects: []string{project}, Broker: true})
	if err != nil || !settled {
		t.Fatalf("record session %s: settled=%t error=%v", session, settled, err)
	}
}

func sessionTupleMarked(t *testing.T, database *Store, session string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(t.Context(), "select "+SessionTuplesMarkedSQL("$1"), session).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}

func drainSessionTupleTest(t *testing.T, database *Store, session string, rows int) int {
	t.Helper()
	updated := 0
	for {
		state, err := database.StepSessionTuples(WithSessionStepRowsForTest(t.Context(), rows), session)
		if err != nil {
			t.Fatal(err)
		}
		updated += state.Updated
		if !state.Marked {
			if state.Done != 0 {
				t.Fatalf("finished state retains done: %+v", state)
			}
			return updated
		}
	}
}

func requireSessionTupleProject(t *testing.T, database *Store, session, project string) {
	t.Helper()
	var bad int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples
		where (to_kind = 'session' and to_id = $1 and not coalesce($2::text = any(target_project_keys), false))
		or (from_kind = 'session' and from_id = $1 and to_kind <> 'value' and project_key is distinct from $2)`, session, project).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("session %s has %d tuples without project %s: %v", session, bad, project, err)
	}
}

func largeSessionTupleTemplate(t *testing.T, projectCreatedAt *time.Time) string {
	t.Helper()
	started := time.Now()
	database := openTestStore(t)
	t.Logf("large session seed phase opened database at %s", time.Since(started))
	classes := graphPropagationClasses()
	statements := renderTestPropagation(t, classes, graphRowSecurityTables)
	t.Logf("large session seed phase rendered propagation at %s", time.Since(started))
	installRenderedPropagation(t, database, statements, graphRowSecurityTables)
	prepareSessionTuplesStore(t, database, classes, projectCreatedAt)
	t.Logf("large session seed phase installed propagation and prepared fixture at %s", time.Since(started))
	sessionTupleSeed(t, database, "crowded", 14000, 0, 0)
	t.Logf("large session seed phase seeded tuples at %s", time.Since(started))
	template := database.Pool.Config().ConnConfig.Database
	testwait.Returns(t, "the pool on the seeded session tuple database to close", database.Pool.Close)
	t.Logf("large session seed phase closed the template at %s", time.Since(started))
	return template
}

func TestSessionTuplesProof01LargeSessionCommitsBeforeAndAfterFill(t *testing.T) {
	template := largeSessionTupleTemplate(t, nil)
	admin := adminDatabaseURL(t)
	for _, filled := range []bool{false, true} {
		t.Run(fmt.Sprint(filled), func(t *testing.T) {
			started := time.Now()
			database := openTemplateCopy(t, admin, template)
			requireNoOwableIndexStands(t, database, template)
			if filled {
				changeRow(t, database, `insert into key_fills(table_name, started_at, done_at) values ('graph_tuples', now(), now())`)
			}
			t.Logf("large session child phase copied fixture and set fill state at %s", time.Since(started))
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := RecordSessionUse(ctx, database.Pool, SessionUse{Session: "crowded", Person: "carol"}); err != nil {
				t.Fatalf("first use with 14000 tuples: %v", err)
			}
			projectCtx, cancelProject := context.WithTimeout(t.Context(), time.Second)
			defer cancelProject()
			settled, err := RecordSessionUse(projectCtx, database.Pool, SessionUse{Session: "crowded", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true})
			if err != nil || !settled {
				t.Fatalf("first project with 14000 tuples: settled=%t error=%v", settled, err)
			}
			if !sessionTupleMarked(t, database, "crowded") {
				t.Fatal("large first placement committed without its mark")
			}
			t.Logf("large session child phase recorded both uses at %s", time.Since(started))
			if got := drainSessionTupleTest(t, database, "crowded", 100); got != 14000 {
				t.Fatalf("walk updated %d tuples, want 14000", got)
			}
			requireSessionTupleProject(t, database, "crowded", "ALPHA")
			t.Logf("large session child phase drained and checked the 14000 tuples at %s", time.Since(started))
		})
	}
}

func TestASessionTupleStepEndsWhereOnlyTheFirstRunOfAConnectionOutlastsItsLimit(t *testing.T) {
	t.Parallel()
	database, _ := openSessionTuplesStore(t)
	fillClock(t, database)
	sessionTupleSeed(t, database, "cold", 201, 0, 0)
	sessionTupleUse(t, database, "cold", "ALPHA")
	slowFirstRun(t, database, "graph_tuples", "true")
	state, err := database.StepSessionTuples(testwait.Context(t), "cold")
	if err != nil || !state.Marked || state.Updated <= 0 || state.Updated >= sessionTupleStepRows {
		t.Fatalf("the step answered %+v, %v; want some of its tuples from a later try on the same connection, and fewer than the %d of the first", state, err, sessionTupleStepRows)
	}
	requireSlowFirstRun(t, database)
	drainSessionTupleTest(t, database, "cold", sessionTupleStepRows)
	requireSessionTupleProject(t, database, "cold", "ALPHA")
}

func TestASessionTupleStepTakesFewerTuplesWhereTheyTakeTooLong(t *testing.T) {
	t.Parallel()
	database, _ := openSessionTuplesStore(t)
	fillClock(t, database)
	limit := keyFillDeadlockTimeout(t, database) / 2
	sessionTupleSeed(t, database, "slow", 201, 0, 0)
	sessionTupleUse(t, database, "slow", "ALPHA")
	const fit = 40
	changeRow(t, database, fmt.Sprintf(`create function slow_tuple() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return new;
		end $$;
		create trigger slow_tuple before update on graph_tuples for each row execute function slow_tuple()`, limit.Seconds()/fit))
	state, err := database.StepSessionTuples(testwait.Context(t), "slow")
	if err != nil || !state.Marked || state.Updated <= 0 || state.Updated >= fit {
		t.Fatalf("the step answered %+v, %v; want some of its tuples, and fewer than the %d that take the whole limit", state, err, fit)
	}
	changeRow(t, database, `drop trigger slow_tuple on graph_tuples`)
	drainSessionTupleTest(t, database, "slow", sessionTupleStepRows)
	requireSessionTupleProject(t, database, "slow", "ALPHA")
}

func TestSessionTuplesProof02NodeLeavesTuplesToSession(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleNode(t, database, "session", "node-crowded")
	sessionTupleSeed(t, database, "node-crowded", 7000, 7000, 0)
	changeRow(t, database, `create table session_tuple_updates(seq bigint);
		create function session_tuple_count() returns trigger language plpgsql as $$ begin insert into session_tuple_updates values(new.seq); return null; end $$;
		create trigger session_tuple_count after update on graph_tuples for each row execute function session_tuple_count()`)
	sessionTupleUse(t, database, "node-crowded", "ALPHA")
	var changed int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from session_tuple_updates`).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("session commit updated %d tuples through its node: %v", changed, err)
	}
	drainSessionTupleTest(t, database, "node-crowded", 100)
	requireSessionTupleProject(t, database, "node-crowded", "ALPHA")
}

func TestSessionTuplesProof03LimitCountsBothListsButNotValues(t *testing.T) {
	for _, outgoing := range []int{50, 51} {
		t.Run(fmt.Sprint(outgoing), func(t *testing.T) {
			database, _ := openSessionTuplesStore(t)
			sessionTupleSeed(t, database, "limit", 150, outgoing, 100)
			sessionTupleUse(t, database, "limit", "ALPHA")
			if marked := sessionTupleMarked(t, database, "limit"); marked != (outgoing == 51) {
				t.Fatalf("150 inbound + %d outbound + 100 values: marked=%t", outgoing, marked)
			}
			if outgoing == 50 {
				requireSessionTupleProject(t, database, "limit", "ALPHA")
			}
		})
	}
}

func TestSessionTuplesProof04ExistingMarkResetsBelowLimit(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "reset", 201, 0, 0)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "reset", Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	state, err := database.StepSessionTuples(WithSessionStepRowsForTest(t.Context(), 100), "reset")
	if err != nil || !state.Marked || state.Done != 100 {
		t.Fatalf("half walk: %+v %v", state, err)
	}
	changeRow(t, database, `delete from graph_tuples where seq = (select max(seq) from graph_tuples where to_kind='session' and to_id='reset')`)
	sessionTupleUse(t, database, "reset", "ALPHA")
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(m) from session_tuple_marks m where session_id='reset'`),
		`{"place":"to","after_kind":null,"after_at":null,"after_seq":null,"done":0}`)
	drainSessionTupleTest(t, database, "reset", 37)
	requireSessionTupleProject(t, database, "reset", "ALPHA")
}

func TestSessionTuplesProof05SecondChangeBetweenSteps(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "twice", 201, 0, 0)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "twice", Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	var madeAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select made_at from session_tuple_marks where session_id = 'twice'`).Scan(&madeAt); err != nil {
		t.Fatal(err)
	}
	preservesMadeAt := func(when string) {
		t.Helper()
		var unchanged bool
		if err := database.Pool.QueryRow(t.Context(), `select made_at = $1 from session_tuple_marks where session_id = 'twice'`, madeAt).Scan(&unchanged); err != nil || !unchanged {
			t.Errorf("%s changed the mark's first made_at %s: %v", when, madeAt, err)
		}
	}
	if _, err := database.StepSessionTuples(WithSessionStepRowsForTest(t.Context(), 100), "twice"); err != nil {
		t.Fatal(err)
	}
	preservesMadeAt("a committed step")
	sessionTupleSeed(t, database, "twice", 1, 0, 0)
	sessionTupleUse(t, database, "twice", "BETA")
	preservesMadeAt("a second session change")
	drainSessionTupleTest(t, database, "twice", 53)
	requireSessionTupleProject(t, database, "twice", "BETA")
}

func TestSessionTuplesProof07TupleThenNodeThenFirstRow(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "late-row", 0, 1, 0)
	sessionTupleNode(t, database, "session", "late-row")
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late-row", Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where from_kind='session' and from_id='late-row'`),
		`{"project_key":null,"owner":"session:late-row","parties":["person:carol"]}`)
}

func TestSessionTuplesProof08RestartDoesNotRepeatCommittedTuples(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "restart", 201, 0, 0)
	sessionTupleUse(t, database, "restart", "ALPHA")
	stopped := errors.New("stop after the commit")
	ctx := WithSessionStepObserverForTest(WithSessionStepRowsForTest(t.Context(), 31), func(state SessionTuplesState) error {
		if state.Done != 31 || state.Updated != 31 || !state.Marked {
			t.Errorf("first committed state: %+v", state)
		}
		return stopped
	})
	if state, err := database.StepSessionTuples(ctx, "restart"); !errors.Is(err, stopped) || state.Done != 31 {
		t.Fatalf("observer error: %+v %v", state, err)
	}
	restarted := &Store{Pool: database.Pool}
	if got := drainSessionTupleTest(t, restarted, "restart", 31); got != 170 {
		t.Fatalf("restart updated %d tuples, want 170 not 201", got)
	}
}

func TestSessionTuplesProof11AbsentSessionBelongsToNobody(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "absent", 1, 0, 0)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where to_kind='session' and to_id='absent'`),
		`{"target_owner_required":true,"target_parties":[]}`)
	for _, open := range []bool{false, true} {
		predicate, err := RowSecurityPredicate(classes, "graph_tuples", "t", RowSecurityViewer{Projects: "'{}'::text[]", Open: fmt.Sprint(open), Parties: "'{person:carol}'::text[]"})
		if err != nil {
			t.Fatal(err)
		}
		var readable int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t where to_kind='session' and to_id='absent' and (`+predicate+`)`).Scan(&readable); err != nil || readable != map[bool]int{false: 0, true: 1}[open] {
			t.Fatalf("full=%t reads %d absent-session tuples: %v", open, readable, err)
		}
	}
	sessionTupleNode(t, database, "session", "before-use")
	changeRow(t, database, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
		values('session','before-use','part_of','project','ALPHA',now(),'{"kind":"user","id":"carol"}',0)`)
	sessionTupleUse(t, database, "before-use", "ALPHA")
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from graph_tuples t where from_kind='session' and from_id='before-use'`),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA"],"target_owner_required":false}`)
	predicate, err := RowSecurityPredicate(classes, "graph_tuples", "t", RowSecurityViewer{Projects: "'{ALPHA}'::text[]", Open: "false", Parties: "'{}'::text[]"})
	if err != nil {
		t.Fatal(err)
	}
	var readable int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t where from_id='before-use' and (`+predicate+`)`).Scan(&readable); err != nil || readable != 1 {
		t.Fatalf("limited project member reads %d placed tuples: %v", readable, err)
	}
}

func TestSessionTuplesProof12KeyFillsWaitForMarks(t *testing.T) {
	database := openTestStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("done with all fills complete and no marks=%t %v", done, err)
	}
	owed := RowSecurityOwedTables()
	if !slices.Contains(owed, "session_tuple_marks") || !slices.IsSorted(owed) {
		t.Fatalf("owed tables=%q, want sorted names including session_tuple_marks", owed)
	}
	for _, table := range owed {
		t.Run(table, func(t *testing.T) {
			remove := plantRowSecurityOwedMark(t, database, table)
			if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
				t.Fatalf("done with a mark in %s=%t %v", table, done, err)
			}
			remove()
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Fatalf("done without a mark in %s=%t %v", table, done, err)
			}
		})
	}
}

func TestSessionTuplesProof15StoredKeysMatchAfterMarksEnd(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "comparison", 201, 3, 0)
	sessionTupleUse(t, database, "comparison", "ALPHA")
	drainSessionTupleTest(t, database, "comparison", 47)
	sessionTupleSeed(t, database, "comparison-absent", 1, 0, 0)
	sessionTupleSeed(t, database, "comparison-late", 0, 1, 0)
	sessionTupleNode(t, database, "session", "comparison-late")
	sessionTupleUse(t, database, "comparison-late", "ALPHA")
	keys, err := RowSecurityExpectedKeys(classes, "graph_tuples")
	if err != nil {
		t.Fatal(err)
	}
	columns := classes.KeyColumns("graph_tuples")
	left, right := make([]string, len(columns)), make([]string, len(columns))
	for index, column := range columns {
		left[index], right[index] = "t."+column, "k.key_"+column
	}
	var bad int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples t cross join lateral (`+keys+`) k
		where (t.to_id like 'comparison%' or t.from_id like 'comparison%') and (`+strings.Join(left, ",")+`) is distinct from (`+strings.Join(right, ",")+`)`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("stored and expected keys differ on %d rows: %v", bad, err)
	}
}

func TestSessionTuplesStepRequiresPositiveTestRows(t *testing.T) {
	for _, rows := range []int{0, -1} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("nonpositive test step size was accepted")
				}
			}()
			WithSessionStepRowsForTest(t.Context(), rows)
		})
	}
}

func TestSessionTuplesMarksAreServerOnly(t *testing.T) {
	database := openTestStore(t)
	changeRow(t, database, `insert into session_tuple_marks(session_id) values('server-only')`)
	request, err := OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithViewer(t.Context(), Viewer{Person: "carol", Open: true})
	for _, query := range []string{`select * from session_tuple_marks`, `update session_tuple_marks set done=1`, `delete from session_tuple_marks`, `insert into session_tuple_marks(session_id) values('request')`} {
		if _, err := request.Exec(ctx, query); !ReadSQLState(err).Is("42501") {
			t.Fatalf("request %s: %v, want 42501", query, err)
		}
	}
}

func TestSessionTuplesNoMarkCommitsAndCallsObserver(t *testing.T) {
	database := openTestStore(t)
	observed := 0
	ctx := WithSessionStepObserverForTest(t.Context(), func(state SessionTuplesState) error {
		observed++
		if state != (SessionTuplesState{}) {
			t.Errorf("unmarked state=%+v", state)
		}
		return nil
	})
	if state, err := database.StepSessionTuples(ctx, "missing"); err != nil || state != (SessionTuplesState{}) || observed != 1 {
		t.Fatalf("missing mark: state=%+v observed=%d error=%v", state, observed, err)
	}
}

func TestSessionTuplesIndexCursorUsesAllKindsAndBothDirections(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "order", 103, 103, 3)
	changeRow(t, database, `update graph_tuples set kind=case when seq % 2=0 then 'aaa' else 'zzz' end, at='2026-12-27'::timestamptz where to_id='order' or from_id='order'`)
	sessionTupleUse(t, database, "order", "ALPHA")
	var visited []int64
	changeRow(t, database, `create table session_visited(seq bigint primary key);
		create function session_visit() returns trigger language plpgsql as $$ begin insert into session_visited values(new.seq); return null; end $$;
		create trigger session_visit after update on graph_tuples for each row when(new.to_kind<>'value') execute function session_visit()`)
	if got := drainSessionTupleTest(t, database, "order", 7); got != 206 {
		t.Fatalf("updated=%d want 206", got)
	}
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(seq order by seq) from session_visited`).Scan(&visited); err != nil || len(visited) != 206 || !slices.IsSorted(visited) {
		t.Fatalf("visited=%v error=%v", visited, err)
	}
	requireSessionTupleProject(t, database, "order", "ALPHA")
}

func TestTheSessionWorkerKeepsThePaceUnlessAPersonIsLimited(t *testing.T) {
	open := sessionTuplesFixture(t)
	for _, state := range []struct {
		name, enter string
		limited     bool
	}{
		{name: "public", enter: `select 1`},
		{name: "a private project", enter: `update projects set visibility = 'private' where key = 'BETA'`},
		{name: "a project being made private", enter: `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('BETA', 1, 'preparing', 'carol', now())`},
		{name: "a limited member", limited: true, enter: `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`},
		{name: "a limited member without a control row", limited: true, enter: `with gone as (delete from key_fill_control)
			insert into people (email, member_kind) values ('limited@example.com', 'restricted')`},
	} {
		t.Run(state.name, func(t *testing.T) {
			database, _ := open(t)
			sessionTupleSeed(t, database, "paced", 201, 0, 0)
			sessionTupleUse(t, database, "paced", "ALPHA")
			changeRow(t, database, `insert into key_fills (table_name, started_at) values ('graph_tuples', now())`)
			changeRow(t, database, `update key_fill_control set paused = true`)
			changeRow(t, database, state.enter)
			clock := clocktest.New(time.Unix(0, 0))
			clock.MoveAtEachArm(t)
			drain := func() (waited int) {
				t.Helper()
				if err := database.DrainSessionTuplesInBackground(t.Context(), discardLog, clock, func(float64, int64, time.Duration, int64) time.Duration {
					waited++
					return time.Second
				}); err != nil {
					t.Fatal(err)
				}
				return waited
			}
			if waited := drain(); waited != 0 || sessionTupleMarked(t, database, "paced") == state.limited {
				t.Fatalf("while the fill is paused the worker waited %d times and the mark is there: %t, want 0 and %t", waited, sessionTupleMarked(t, database, "paced"), !state.limited)
			}
			if state.limited {
				return
			}
			changeRow(t, database, `update key_fill_control set paused = false`)
			if waited := drain(); waited == 0 || sessionTupleMarked(t, database, "paced") {
				t.Errorf("once the fill goes on the worker waited %d times and the mark is there: %t, want a wait for each step and the mark gone", waited, sessionTupleMarked(t, database, "paced"))
			}
			var turn string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(rest_by, 'nobody') from key_fill_control`).Scan(&turn); err != nil {
				t.Fatal(err)
			}
			if turn != database.sessionTuplesTurn() {
				t.Errorf("the last batch was the turn of %s, want %s: a step without a turn gives way to no migration", turn, database.sessionTuplesTurn())
			}
		})
	}
}

func TestTheSessionWorkerWaitsForTheKeyFillWhileNobodyIsLimited(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	drain := func() (steps int) {
		t.Helper()
		if err := database.DrainSessionTuplesInBackground(t.Context(), discardLog, clocktest.New(time.Unix(0, 0)), func(float64, int64, time.Duration, int64) time.Duration {
			steps++
			return 0
		}); err != nil {
			t.Fatal(err)
		}
		return steps
	}
	links := func() (places string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select string_agg(ctid::text, ' ' order by seq) from graph_tuples`).Scan(&places); err != nil {
			t.Fatal(err)
		}
		return places
	}
	sessionTupleSeed(t, database, "waits", 201, 0, 0)
	sessionTupleUse(t, database, "waits", "ALPHA")
	stored := links()
	for _, each := range []struct{ when, change string }{
		{"before the fill has begun", `delete from key_fills`},
		{"while the fill is at another table", `insert into key_fills (table_name, started_at) values ('messages', now())`},
		{"while the fill is paused at graph_tuples", `with reached as (insert into key_fills (table_name, started_at) values ('graph_tuples', now()))
			update key_fill_control set paused = true`},
		{"while the watch of the fill has ended at graph_tuples", `update key_fill_control set paused = false, watched_until = now() - interval '1 second'`},
	} {
		changeRow(t, database, each.change)
		if steps := drain(); steps != 0 || !sessionTupleMarked(t, database, "waits") || links() != stored {
			t.Errorf("%s the worker took %d steps, the mark is there: %t, and the links are as stored: %t; want no step, the mark and no link written", each.when, steps, sessionTupleMarked(t, database, "waits"), links() == stored)
		}
	}
	changeRow(t, database, `update key_fill_control set watched_until = now() + interval '30 minutes'`)
	if steps := drain(); steps == 0 || sessionTupleMarked(t, database, "waits") {
		t.Errorf("once the fill is watched at graph_tuples the worker took %d steps and the mark is there: %t, want it gone", steps, sessionTupleMarked(t, database, "waits"))
	}
	requireSessionTupleProject(t, database, "waits", "ALPHA")

	changeRow(t, database, `update key_fills set done_at = now()`)
	changeRow(t, database, `update key_fill_control set watched_until = now() - interval '1 second'`)
	sessionTupleSeed(t, database, "later", 201, 0, 0)
	sessionTupleUse(t, database, "later", "ALPHA")
	if steps := drain(); steps != 0 || !sessionTupleMarked(t, database, "later") {
		t.Errorf("with another fill left to do and its watch ended the worker took %d steps and the later mark is there: %t, want no step and the mark", steps, sessionTupleMarked(t, database, "later"))
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select step, now(), now() from unnest($1::text[]) step
		on conflict (table_name) do nothing`, keyFillSteps())
	if steps := drain(); steps == 0 || sessionTupleMarked(t, database, "later") {
		t.Errorf("after the end of every fill and of the watch the worker took %d steps and the later mark is there: %t, want it gone", steps, sessionTupleMarked(t, database, "later"))
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("KeyFillsDone answers %t (%v) after the end of every fill and of the watch, want true", done, err)
	}
}

func TestTheSessionWorkerKeepsToThePaceAndThePauseOfTheKeyFill(t *testing.T) {
	database, _ := openSessionTuplesStore(t)
	sessionTupleSeed(t, database, "paused", 201, 0, 0)
	sessionTupleUse(t, database, "paused", "ALPHA")
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('graph_tuples', now())`)
	changeRow(t, database, `update key_fill_control set duty = 0.5, wal_bytes_per_second = 1000`)
	type pace struct {
		duty              float64
		walBytesPerSecond int64
	}
	var paces []pace
	ctx := WithSessionStepRowsForTest(t.Context(), 50)
	drain := func() {
		t.Helper()
		if err := database.DrainSessionTuplesInBackground(ctx, discardLog, clocktest.New(time.Unix(0, 0)), func(duty float64, walBytesPerSecond int64, _ time.Duration, _ int64) time.Duration {
			switch paces = append(paces, pace{duty, walBytesPerSecond}); len(paces) {
			case 1:
				changeRow(t, database, `update key_fill_control set duty = 0.125, wal_bytes_per_second = 500`)
			case 2:
				changeRow(t, database, `update key_fill_control set paused = true`)
			}
			return 0
		}); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	var written int
	if err := database.Pool.QueryRow(t.Context(), `select done from session_tuple_marks where session_id = 'paused'`).Scan(&written); err != nil {
		t.Fatalf("read the mark after a pause in the middle: %v", err)
	}
	if want := []pace{{0.5, 1000}, {0.125, 500}}; written != 100 || !slices.Equal(paces, want) {
		t.Errorf("the worker wrote %d links at the paces %v, want 100 at %v and no step after the pause", written, paces, want)
	}
	changeRow(t, database, `update key_fill_control set paused = false`)
	if drain(); sessionTupleMarked(t, database, "paused") {
		t.Error("the mark is there after the pause ended, want it gone")
	}
	requireSessionTupleProject(t, database, "paused", "ALPHA")
}

func fillGraphTuples(database *Store, classes RowSecurityList, log *slog.Logger, around aroundBatch) error {
	return database.fillKeys(context.Background(), log, classes, inBackground([]keyFill{{table: filledLast}}, database.keyFillTurn(), database.inTurn(database.clk(), around)))
}

func storeTuplesWithoutKeys(t *testing.T, database *Store, rows int) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'person', 'carol', 'mentions', 'person', 'dave', now(), '{"kind":"user","id":"carol"}', 0 from generate_series(1, $1::int)`, rows)
		return err
	}); err != nil {
		t.Fatalf("store tuples without keys: %v", err)
	}
}

func TestTheKeyFillWritesNoGraphTupleWhileAMarkIsLeft(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	fillClock(t, database)
	storeTuplesWithoutKeys(t, database, 300)
	mark := func(session string) {
		t.Helper()
		sessionTupleSeed(t, database, session, 201, 0, 0)
		sessionTupleUse(t, database, session, "ALPHA")
		if !sessionTupleMarked(t, database, session) {
			t.Fatalf("the session %s has no mark", session)
		}
	}
	mark("first")
	looks, batches := 0, 0
	var held keyFillRecord
	around := func(_ context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		record := readKeyFill(t, database, filledLast)
		switch {
		case errors.Is(err, errSessionTupleMarkLeft):
			if looks++; record != held {
				t.Errorf("while a mark is left the fill's record went from %+v to %+v, want no batch written", held, record)
			}
			if looks%3 != 0 {
				break
			}
			if err := database.DrainSessionTuplesInBackground(t.Context(), discardLog, database.clk(), func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
				t.Fatal(err)
			}
			for _, session := range []string{"first", "second"} {
				if sessionTupleMarked(t, database, session) {
					t.Fatalf("the mark of %s is left while the fill waits for it: the two wait for each other", session)
				}
			}
		case err == nil && looks != 0:
			if batches++; batches == 1 {
				if record.filled == 0 || record.done {
					t.Errorf("the first batch after the mark went leaves %+v, want rows filled and the table not done", record)
				}
				held = record
				mark("second")
			}
		}
		return done, err
	}
	if err := fillGraphTuples(database, classes, discardLog, around); err != nil {
		t.Fatal(err)
	}
	if looks != 6 || batches < 2 {
		t.Errorf("the fill looked %d times at a mark and wrote %d batches, want 3 looks before its first batch, 3 before its second, and an end", looks, batches)
	}
	if record := readKeyFill(t, database, filledLast); !record.done {
		t.Errorf("the fill's record is %+v, want done", record)
	}
	requireSessionTupleProject(t, database, "first", "ALPHA")
	requireSessionTupleProject(t, database, "second", "ALPHA")
}

func TestAMarkThatStaysIsNamedEachMinuteUntilAPause(t *testing.T) {
	database, classes := openSessionTuplesStore(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	sessionTupleSeed(t, database, "stays", 201, 0, 0)
	sessionTupleUse(t, database, "stays", "ALPHA")
	const looks = 130
	seen := 0
	var logged bytes.Buffer
	err := fillGraphTuples(database, classes, slog.New(slog.NewTextHandler(&logged, nil)), database.pausedAndPaced(clock, func(float64, int64, time.Duration, int64) time.Duration {
		if seen++; seen == looks {
			changeRow(t, database, `update key_fill_control set paused = true`)
		}
		return 0
	}))
	if !errors.Is(err, ErrKeyFillPaused) || seen != looks {
		t.Errorf("the waiting fill ended with %v after %d looks, want its pause after %d", err, seen, looks)
	}
	if said := strings.Count(logged.String(), `msg="dispatch: the key fill waits until no session tuple mark is left" table=graph_tuples marks=1 oldest=stays`); said != 3 {
		t.Errorf("over two minutes the fill said %d times what it waits for, want 3: %s", said, logged.String())
	}
	if !sessionTupleMarked(t, database, "stays") {
		t.Error("the mark is gone, so the fill had nothing to wait for")
	}
}
