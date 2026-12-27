package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	planCancellationAnswersTableMigration = "20261227072855_plan_cancellation_answers_table"
	planCancellationAnswersTableVersion   = 20261227072855
	planCancellationAnswersColumnVersion  = 20261225092611
	// otherTextChecksum is the SHA-256 of d4c493a1's text of 20261225092611, which made the table and
	// no column; a runner that applied it records it under the shipped file's name.
	otherTextChecksum = "5bf1bfd56b83d677d07b1b3b749c801782471c13a8122416027bfbbcd5c8ac1c"
)

// The statements that keep an accepted plan cancellation in each shape. columnWriterEveryEvent is
// #13801's api.commitPlanDisposition (acbff2a2 and its released images), which may run beside or
// after this build; columnWriterOneEvent is the member the migration's table trigger leaves for a
// row that keeps no event but its plan event; the table writers are this build's
// api.commitPlanCancellation and d4c493a1's, which kept no event_ids. Each must reach the other
// shape.
const (
	columnWriterOneEvent = `update workflow_nodes
		set plan_cancellation_answers = plan_cancellation_answers ||
		    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb, 'event_id', $5::bigint))
		where kind = 'plan' and id = $1`
	columnWriterEveryEvent = `update workflow_nodes
		set plan_cancellation_answers = plan_cancellation_answers ||
		    jsonb_build_object($2::bigint::text, jsonb_build_object('body', $3::jsonb, 'record', $4::jsonb,
		        'event_id', $5::bigint, 'event_ids', to_jsonb($6::bigint[])))
		where kind = 'plan' and id = $1`
	tableWriterOneEvent = `insert into workflow_plan_cancellation_answers
		(plan_id, plan_version, request_body, answer, event_id)
		values ($1, $2, $3, $4, $5)`
	tableWriterEveryEvent = `insert into workflow_plan_cancellation_answers
		(plan_id, plan_version, request_body, answer, event_id, event_ids)
		values ($1, $2, $3, $4, $5, $6)`
	// tableShapeOfTheOtherText is the schema the other text of version 20261225092611 made.
	tableShapeOfTheOtherText = `create table workflow_plan_cancellation_answers (
		  plan_kind text generated always as ('plan'::text) stored not null,
		  plan_id text not null,
		  plan_version bigint not null,
		  request_body jsonb not null,
		  answer jsonb not null,
		  event_id bigint not null,
		  primary key (plan_id, plan_version),
		  foreign key (plan_kind, plan_id) references workflow_nodes (kind, id) on delete cascade
		)`
)

// cancellationAnswer is one accepted plan cancellation: the plan and document version it
// cancelled under, the request, the answer, the plan event of the write and every event the write
// committed. ids is nil where the writer kept only the plan event.
type cancellationAnswer struct {
	plan    string
	version int64
	body    string
	record  string
	eventID int64
	ids     []int64
}

func (a cancellationAnswer) writeToColumn(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	var err error
	if a.ids == nil {
		_, err = store.Pool.Exec(ctx, columnWriterOneEvent, a.plan, a.version, a.body, a.record, a.eventID)
	} else {
		_, err = store.Pool.Exec(ctx, columnWriterEveryEvent, a.plan, a.version, a.body, a.record, a.eventID, a.ids)
	}
	if err != nil {
		t.Fatalf("write %s version %d through the column: %v", a.plan, a.version, err)
	}
}

func (a cancellationAnswer) writeToTable(t *testing.T, store *Store) {
	t.Helper()
	if err := a.tryTable(store); err != nil {
		t.Fatalf("write %s version %d through the table: %v", a.plan, a.version, err)
	}
}

func (a cancellationAnswer) tryTable(store *Store) error {
	ctx := context.Background()
	if a.ids == nil {
		_, err := store.Pool.Exec(ctx, tableWriterOneEvent, a.plan, a.version, a.body, a.record, a.eventID)
		return err
	}
	_, err := store.Pool.Exec(ctx, tableWriterEveryEvent, a.plan, a.version, a.body, a.record, a.eventID, a.ids)
	return err
}

// asColumnHoldsIt is the member the column holds for the answer, as the database prints it: with
// event_ids where the fixture names any, without where it names none. It is built here from the
// fixture, not from the migration's functions, so a change of the shape they write fails the
// comparison.
func (a cancellationAnswer) asColumnHoldsIt(t *testing.T, store *Store) string {
	t.Helper()
	member := map[string]any{"body": json.RawMessage(a.body), "record": json.RawMessage(a.record), "event_id": a.eventID}
	if len(a.ids) > 0 {
		member["event_ids"] = a.ids
	}
	encoded, err := json.Marshal(member)
	if err != nil {
		t.Fatalf("encode %s version %d: %v", a.plan, a.version, err)
	}
	var text string
	if err := store.Pool.QueryRow(context.Background(), `select $1::jsonb::text`, string(encoded)).Scan(&text); err != nil {
		t.Fatalf("print %s version %d as the column holds it: %v", a.plan, a.version, err)
	}
	return text
}

// asTableHoldsIt is the row a table holds, as tableRows prints it.
func (a cancellationAnswer) asTableHoldsIt(t *testing.T, store *Store) string {
	t.Helper()
	var text string
	ids := a.ids
	if ids == nil {
		ids = []int64{}
	}
	if err := store.Pool.QueryRow(context.Background(), `select concat_ws(' ', $1::text, $2::bigint, $3::jsonb::text, $4::jsonb::text, $5::bigint, $6::bigint[]::text)`,
		a.plan, a.version, a.body, a.record, a.eventID, ids).Scan(&text); err != nil {
		t.Fatalf("print %s version %d as the table holds it: %v", a.plan, a.version, err)
	}
	return text
}

func columnAnswers(t *testing.T, store *Store) []string {
	t.Helper()
	return planCancellationRows(t, store, `select concat_ws(' ', plan.id, saved.key, saved.value::text)
		from workflow_nodes plan, jsonb_each(plan.plan_cancellation_answers) saved
		where plan.kind = 'plan' order by plan.id, saved.key::bigint, saved.key`)
}

// tableAnswers reads the table's rows, also from the other text's table, which has no event_ids:
// there each row reads as one that kept no event but its plan event.
func tableAnswers(t *testing.T, store *Store) []string {
	t.Helper()
	return planCancellationRows(t, store, `select concat_ws(' ', plan_id, plan_version, request_body::text, answer::text, event_id,
		  coalesce((select array_agg(id::bigint order by place) from jsonb_array_elements_text(to_jsonb(held)->'event_ids') with ordinality listed (id, place)), '{}')::text)
		from workflow_plan_cancellation_answers held order by plan_id, plan_version`)
}

func planCancellationRows(t *testing.T, store *Store, query string) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the plan cancellation answers: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the plan cancellation answers: %v", err)
	}
	return read
}

func expectedColumn(t *testing.T, store *Store, answers ...cancellationAnswer) []string {
	t.Helper()
	var lines []string
	for _, answer := range sortedAnswers(answers) {
		lines = append(lines, answer.plan+" "+strconv.FormatInt(answer.version, 10)+" "+answer.asColumnHoldsIt(t, store))
	}
	return lines
}

func expectedTable(t *testing.T, store *Store, answers ...cancellationAnswer) []string {
	t.Helper()
	var lines []string
	for _, answer := range sortedAnswers(answers) {
		lines = append(lines, answer.asTableHoldsIt(t, store))
	}
	return lines
}

func sortedAnswers(answers []cancellationAnswer) []cancellationAnswer {
	sorted := slices.Clone(answers)
	slices.SortFunc(sorted, func(a, b cancellationAnswer) int {
		if c := strings.Compare(a.plan, b.plan); c != 0 {
			return c
		}
		return int(a.version - b.version)
	})
	return sorted
}

func requireAnswers(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func makePlanNodes(t *testing.T, store *Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := store.Pool.Exec(context.Background(), `insert into workflow_nodes
			(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('plan', $1, 'plan', 'public', 'live', '{"issue":"CORE-1"}', now(), '{"kind":"session","id":"s1"}', 1)`, id); err != nil {
			t.Fatalf("make plan node %s: %v", id, err)
		}
	}
}

func recordedVersion(t *testing.T, store *Store, version int) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from schema_migrations where version = $1)`, version).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return recorded
}

// sampleAnswers are answers of two plans in each shape a column writer leaves: every event, and
// the plan event alone.
func sampleAnswers() []cancellationAnswer {
	return []cancellationAnswer{
		{plan: "p1", version: 0, body: `{"cancellations":[{"task":"drop","reason":"Out of scope."}]}`, record: `{"id":"p1","generation":2}`, eventID: 5, ids: []int64{5, 6, 7}},
		{plan: "p1", version: 1, body: `{"cancellations":[{"task":"other","reason":"Done elsewhere."}]}`, record: `{"id":"p1","generation":3}`, eventID: 9},
		{plan: "p2", version: 3, body: `{"cancellations":[{"task":"x","reason":"Superseded."}]}`, record: `{"id":"p2","generation":1}`, eventID: 11, ids: []int64{11}},
	}
}

// A database that recorded the column's text of version 20261225092611 holds each accepted
// cancellation in workflow_nodes.plan_cancellation_answers. The migration copies each into
// workflow_plan_cancellation_answers with its request, answer, plan event and every event the write
// committed, and leaves the column as it was. Control: the table does not exist before the
// migration, so a reading of it after cannot be a reading of rows that were already there.
func TestThePlanCancellationAnswersTableTakesEachAnswerTheColumnHolds(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion-1)
	makePlanNodes(t, store, "p1", "p2")
	answers := sampleAnswers()
	for _, answer := range answers {
		answer.writeToColumn(t, store)
	}
	before := columnAnswers(t, store)
	requireAnswers(t, "the column before the migration", before, expectedColumn(t, store, answers...))
	if tableExists(t, store, "workflow_plan_cancellation_answers") {
		t.Fatalf("workflow_plan_cancellation_answers exists before %s", planCancellationAnswersTableMigration)
	}
	migrateAbove(t, store, planCancellationAnswersTableVersion-1, planCancellationAnswersTableVersion)
	requireAnswers(t, "the table after the migration", tableAnswers(t, store), expectedTable(t, store, answers...))
	requireAnswers(t, "the column after the migration", columnAnswers(t, store), before)
}

// The table is new when the migration runs, so the one place it can meet two answers for one plan
// version is the column, under two keys that read as one number. It keeps such an answer once when
// the two agree and refuses, before it writes anything, when they differ, naming the plan, the
// version and both answers. A refused run leaves the column and the version table as they were and
// no table; once the differing member is gone the same migration runs and keeps the agreed answer
// once. Control: the agreed pair alone does not stop the migration.
func TestThePlanCancellationAnswersTableRefusesTwoDifferentAnswersBeforeWritingAny(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion-1)
	makePlanNodes(t, store, "p1", "p2")
	answers := sampleAnswers()
	for _, answer := range answers {
		answer.writeToColumn(t, store)
	}
	addMember := func(plan, key string, answer cancellationAnswer) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `update workflow_nodes set plan_cancellation_answers = plan_cancellation_answers || jsonb_build_object($2::text, $3::jsonb)
			where kind = 'plan' and id = $1`, plan, key, answer.asColumnHoldsIt(t, store)); err != nil {
			t.Fatalf("add the member %s of %s: %v", key, plan, err)
		}
	}
	addMember("p1", "01", answers[1])
	differing := cancellationAnswer{plan: "p2", version: 3, body: answers[2].body, record: `{"id":"p2","generation":9}`, eventID: 40}
	addMember("p2", "03", differing)
	column := columnAnswers(t, store)

	err := store.applyMigration(ctx, shippedMigrations(t), migrationNamed(t, planCancellationAnswersTableMigration))
	if err == nil {
		t.Fatalf("%s ran over two different answers for p2 version 3", planCancellationAnswersTableMigration)
	}
	for _, part := range []string{"plan p2 version 3", `"generation": 9`, `"generation": 1`} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal %q does not name %s", err, part)
		}
	}
	if strings.Contains(err.Error(), "plan p1") {
		t.Errorf("the refusal %q names the agreed answer of p1 version 1", err)
	}
	requireAnswers(t, "the column after the refusal", columnAnswers(t, store), column)
	if tableExists(t, store, "workflow_plan_cancellation_answers") || recordedVersion(t, store, planCancellationAnswersTableVersion) {
		t.Fatalf("the refused run left workflow_plan_cancellation_answers or recorded %d", planCancellationAnswersTableVersion)
	}

	if _, err := store.Pool.Exec(ctx, `update workflow_nodes set plan_cancellation_answers = plan_cancellation_answers - '03' where kind = 'plan' and id = 'p2'`); err != nil {
		t.Fatalf("remove the differing member: %v", err)
	}
	column = columnAnswers(t, store)
	migrateAbove(t, store, planCancellationAnswersTableVersion-1, planCancellationAnswersTableVersion)
	requireAnswers(t, "the table once the differing member is gone", tableAnswers(t, store), expectedTable(t, store, answers...))
	requireAnswers(t, "the column once the differing member is gone", columnAnswers(t, store), column)
}

// After the migration each writer of either shape runs beside this build, and each answer it keeps
// reaches the other shape in the same transaction: a column writer's answer becomes a row, with
// every event it kept, and a table writer's row becomes a member of the column, the plan event
// alone where the row keeps no other. A write that would give one plan version a second, different
// answer in either shape is refused and changes neither; writing the same answer again changes
// nothing. Control: the table writer's row with no event_ids reaches the column without them, as
// the one-event column writer leaves it, so the comparison tells the two forms apart.
func TestEachShapeOfAPlanCancellationAnswerReachesTheOtherAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion)
	makePlanNodes(t, store, "p1")
	everyColumn := cancellationAnswer{plan: "p1", version: 4, body: `{"cancellations":[{"task":"a","reason":"r4"}]}`, record: `{"v":4}`, eventID: 14, ids: []int64{14, 15}}
	oneColumn := cancellationAnswer{plan: "p1", version: 5, body: `{"cancellations":[{"task":"a","reason":"r5"}]}`, record: `{"v":5}`, eventID: 16}
	oneTable := cancellationAnswer{plan: "p1", version: 6, body: `{"cancellations":[{"task":"a","reason":"r6"}]}`, record: `{"v":6}`, eventID: 17}
	everyTable := cancellationAnswer{plan: "p1", version: 7, body: `{"cancellations":[{"task":"a","reason":"r7"}]}`, record: `{"v":7}`, eventID: 18, ids: []int64{18, 19, 20}}
	everyColumn.writeToColumn(t, store)
	oneColumn.writeToColumn(t, store)
	oneTable.writeToTable(t, store)
	everyTable.writeToTable(t, store)
	all := []cancellationAnswer{everyColumn, oneColumn, oneTable, everyTable}
	requireAnswers(t, "the table", tableAnswers(t, store), expectedTable(t, store, all...))
	requireAnswers(t, "the column", columnAnswers(t, store), expectedColumn(t, store, all...))

	everyColumn.writeToColumn(t, store)
	oneTable.writeToColumn(t, store)
	requireAnswers(t, "the table after the same answers again", tableAnswers(t, store), expectedTable(t, store, all...))
	requireAnswers(t, "the column after the same answers again", columnAnswers(t, store), expectedColumn(t, store, all...))

	for _, second := range []cancellationAnswer{
		{plan: "p1", version: 4, body: everyColumn.body, record: `{"v":"other"}`, eventID: 14, ids: []int64{14, 15}},
		{plan: "p1", version: 4, body: `{"cancellations":[{"task":"a","reason":"another"}]}`, record: everyColumn.record, eventID: 14, ids: []int64{14, 15}},
		{plan: "p1", version: 6, body: oneTable.body, record: oneTable.record, eventID: 17, ids: []int64{17, 99}},
	} {
		var err error
		if _, err = store.Pool.Exec(ctx, columnWriterEveryEvent, second.plan, second.version, second.body, second.record, second.eventID, second.ids); err == nil {
			t.Errorf("the column took a second, different answer for %s version %d", second.plan, second.version)
		} else if !strings.Contains(err.Error(), "plan "+second.plan+" version "+strconv.FormatInt(second.version, 10)) {
			t.Errorf("the refusal %q does not name %s version %d", err, second.plan, second.version)
		}
	}
	if err := (cancellationAnswer{plan: "p1", version: 5, body: oneColumn.body, record: `{"v":"other"}`, eventID: 16}).tryTable(store); err == nil {
		t.Errorf("the table took a second, different answer for p1 version 5")
	}
	for _, change := range []struct{ what, statement string }{
		{"change its answer", `update workflow_plan_cancellation_answers set answer = '{"v":"other"}' where plan_id = 'p1' and plan_version = 7`},
		{"move to another version", `update workflow_plan_cancellation_answers set plan_version = 70 where plan_id = 'p1' and plan_version = 7`},
	} {
		if _, err := store.Pool.Exec(ctx, change.statement); err == nil {
			t.Errorf("the table let p1 version 7's row %s", change.what)
		} else if !strings.Contains(err.Error(), "plan p1 version 7") {
			t.Errorf("the refusal %q does not name p1 version 7", err)
		}
	}
	requireAnswers(t, "the table after the refused writes", tableAnswers(t, store), expectedTable(t, store, all...))
	requireAnswers(t, "the column after the refused writes", columnAnswers(t, store), expectedColumn(t, store, all...))
}

// Two writers of one plan on the two shapes cannot deadlock: a column writer holds the plan node's
// row (as #13801's PutPlan does) before it writes the column, and a table writer that comes between
// waits for that row before it takes the table's key, so the column writer finishes and the table
// writer then meets its answer under the key. Control: the table writer is seen waiting on a lock
// before the column writer goes on, so the order the test claims is the order that ran.
func TestAColumnWriterAndATableWriterOfOnePlanTakeTheNodeFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion)
	makePlanNodes(t, store, "p1")
	answer := cancellationAnswer{plan: "p1", version: 3, body: `{"cancellations":[{"task":"f","reason":"r3"}]}`, record: `{"v":3}`, eventID: 50, ids: []int64{50, 51}}
	column, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer column.Rollback(ctx)
	if _, err := column.Exec(ctx, `select from workflow_nodes where kind = 'plan' and id = 'p1' for update`); err != nil {
		t.Fatalf("hold the plan node: %v", err)
	}
	tableConn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tableConn.Release()
	var tablePID uint32
	if err := tableConn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&tablePID); err != nil {
		t.Fatal(err)
	}
	tableDone := make(chan error, 1)
	go func() {
		_, err := tableConn.Exec(ctx, tableWriterEveryEvent, answer.plan, answer.version, answer.body, answer.record, answer.eventID, answer.ids)
		tableDone <- err
	}()
	testwait.Eventually(t, "the table writer waits for the plan node the column writer holds", func() bool {
		var waiting bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and not granted)`, tablePID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if _, err := column.Exec(ctx, columnWriterEveryEvent, answer.plan, answer.version, answer.body, answer.record, answer.eventID, answer.ids); err != nil {
		t.Fatalf("the column writer, holding the plan node: %v", err)
	}
	if err := column.Commit(ctx); err != nil {
		t.Fatalf("commit the column writer: %v", err)
	}
	var pgErr *pgconn.PgError
	if err := <-tableDone; !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("the table writer after the column writer = %v, want the primary key's refusal (23505), not a deadlock (40P01)", err)
	}
	requireAnswers(t, "the table", tableAnswers(t, store), expectedTable(t, store, answer))
	requireAnswers(t, "the column", columnAnswers(t, store), expectedColumn(t, store, answer))
}

// The migration's down file gives the column every answer the table holds, also one the table
// took while its writes reached no trigger (a replica session, as a logical replica's apply or a
// restore runs), and then drops the table, its triggers and their functions, so a column writer
// writes as it did before the migration. The up file run again rebuilds the same table. Control:
// before the down file the column lacks the answer written past the triggers.
func TestThePlanCancellationAnswersTablesDownFileHandsEveryAnswerBackToTheColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion-1)
	makePlanNodes(t, store, "p1", "p2")
	answers := sampleAnswers()
	for _, answer := range answers {
		answer.writeToColumn(t, store)
	}
	migrateAbove(t, store, planCancellationAnswersTableVersion-1, planCancellationAnswersTableVersion)
	viaTable := cancellationAnswer{plan: "p1", version: 8, body: `{"cancellations":[{"task":"b","reason":"r8"}]}`, record: `{"v":8}`, eventID: 30, ids: []int64{30, 31}}
	viaTable.writeToTable(t, store)
	pastTriggers := cancellationAnswer{plan: "p2", version: 9, body: `{"cancellations":[{"task":"c","reason":"r9"}]}`, record: `{"v":9}`, eventID: 32, ids: []int64{32, 34}}
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	if _, err := conn.Exec(ctx, `set session_replication_role = replica`); err != nil {
		t.Fatalf("enter a replica session: %v", err)
	}
	if _, err := conn.Exec(ctx, tableWriterEveryEvent, pastTriggers.plan, pastTriggers.version, pastTriggers.body, pastTriggers.record, pastTriggers.eventID, pastTriggers.ids); err != nil {
		t.Fatalf("write past the triggers: %v", err)
	}
	if _, err := conn.Exec(ctx, `reset session_replication_role`); err != nil {
		t.Fatalf("leave the replica session: %v", err)
	}
	conn.Release()
	all := append(slices.Clone(answers), viaTable, pastTriggers)
	if column := columnAnswers(t, store); slices.Equal(column, expectedColumn(t, store, all...)) {
		t.Fatalf("the column holds the answer written past the triggers before the down file ran")
	}
	table := tableAnswers(t, store)
	requireAnswers(t, "the table before the down file", table, expectedTable(t, store, all...))

	if _, err := store.Pool.Exec(ctx, readMigrationText(t, planCancellationAnswersTableMigration+".down.sql")); err != nil {
		t.Fatalf("run %s.down.sql: %v", planCancellationAnswersTableMigration, err)
	}
	if tableExists(t, store, "workflow_plan_cancellation_answers") {
		t.Fatalf("workflow_plan_cancellation_answers survived its down file")
	}
	requireAnswers(t, "the column after the down file", columnAnswers(t, store), expectedColumn(t, store, all...))
	later := cancellationAnswer{plan: "p1", version: 10, body: `{"cancellations":[{"task":"d","reason":"r10"}]}`, record: `{"v":10}`, eventID: 33, ids: []int64{33}}
	later.writeToColumn(t, store)

	if _, err := store.Pool.Exec(ctx, "delete from schema_migrations where version = $1", planCancellationAnswersTableVersion); err != nil {
		t.Fatalf("delete the version row after the down file: %v", err)
	}
	migrateAbove(t, store, planCancellationAnswersTableVersion-1, planCancellationAnswersTableVersion)
	requireAnswers(t, "the table after the up file again", tableAnswers(t, store), expectedTable(t, store, append(all, later)...))
}

// A replica session that changes a row past the triggers can leave the two shapes with different
// answers for one plan version. The down file then refuses, naming the plan, the version and both
// answers, before it changes anything: the table, its triggers and the column stay as they were.
// Control: the same store's down file runs once the two answers agree again.
func TestThePlanCancellationAnswersTablesDownFileRefusesTwoDifferentAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersTableVersion)
	makePlanNodes(t, store, "p1")
	kept := cancellationAnswer{plan: "p1", version: 2, body: `{"cancellations":[{"task":"e","reason":"r2"}]}`, record: `{"v":2}`, eventID: 40, ids: []int64{40, 41}}
	kept.writeToColumn(t, store)
	asReplica := func(statement string) {
		t.Helper()
		conn, err := store.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection: %v", err)
		}
		defer conn.Release()
		for _, step := range []string{`set session_replication_role = replica`, statement, `reset session_replication_role`} {
			if _, err := conn.Exec(ctx, step); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
		}
	}
	asReplica(`update workflow_plan_cancellation_answers set answer = '{"v":"changed"}' where plan_id = 'p1' and plan_version = 2`)
	column, table := columnAnswers(t, store), tableAnswers(t, store)

	_, err := store.Pool.Exec(ctx, readMigrationText(t, planCancellationAnswersTableMigration+".down.sql"))
	if err == nil {
		t.Fatalf("the down file ran over two different answers for p1 version 2")
	}
	for _, part := range []string{"plan p1 version 2", `"v": "changed"`, `"v": 2`} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal %q does not name %s", err, part)
		}
	}
	requireAnswers(t, "the column after the refusal", columnAnswers(t, store), column)
	requireAnswers(t, "the table after the refusal", tableAnswers(t, store), table)

	asReplica(`update workflow_plan_cancellation_answers set answer = '{"v":2}' where plan_id = 'p1' and plan_version = 2`)
	if _, err := store.Pool.Exec(ctx, readMigrationText(t, planCancellationAnswersTableMigration+".down.sql")); err != nil {
		t.Fatalf("run the down file once the answers agree: %v", err)
	}
	requireAnswers(t, "the column after the down file", columnAnswers(t, store), expectedColumn(t, store, kept))
}

// A database that recorded the other text of 20261225092611, which made the table and no column,
// is a distinct input this set does not take: it is refused at boot, naming the version, before
// anything is written, so its table's rows stay as they were, no column is added and no later
// version is recorded. The other tests run the column history through the same runner, so the
// refusal comes from the recorded identity alone.
func TestADatabaseThatRanTheOtherTextIsRefusedAtBootWithNothingWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, planCancellationAnswersColumnVersion-1)
	if _, err := store.Pool.Exec(ctx, tableShapeOfTheOtherText); err != nil {
		t.Fatalf("make the other text's table: %v", err)
	}
	migrateAbove(t, store, planCancellationAnswersColumnVersion, planCancellationAnswersTableVersion-1)
	column := migrationNamed(t, "20261225092611_plan_cancellation_answers")
	if _, err := store.Pool.Exec(ctx, `insert into schema_migrations (version, name, checksum, applied_checksum) values ($1, $2, $3, $3)`,
		planCancellationAnswersColumnVersion, column.Name, otherTextChecksum); err != nil {
		t.Fatalf("record the other text: %v", err)
	}
	makePlanNodes(t, store, "p1", "p2")
	rows := []cancellationAnswer{
		{plan: "p1", version: 0, body: `{"cancellations":[{"task":"drop","reason":"r0"}]}`, record: `{"v":0}`, eventID: 3},
		{plan: "p2", version: 2, body: `{"cancellations":[{"task":"drop","reason":"r2"}]}`, record: `{"v":2}`, eventID: 4},
	}
	for _, row := range rows {
		row.writeToTable(t, store)
	}
	table := tableAnswers(t, store)
	requireAnswers(t, "the other text's table", table, expectedTable(t, store, rows...))
	hasColumn := func() bool {
		t.Helper()
		var has bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from pg_attribute
			where attrelid = 'workflow_nodes'::regclass and attname = 'plan_cancellation_answers' and not attisdropped)`).Scan(&has); err != nil {
			t.Fatalf("look for the column: %v", err)
		}
		return has
	}

	err := store.Migrate(ctx)
	if !pgmigrate.IsRefusal(err) || !strings.Contains(err.Error(), "version "+strconv.Itoa(planCancellationAnswersColumnVersion)+" is recorded as") {
		t.Fatalf("migrate over the other text = %v; want the refusal of version %d", err, planCancellationAnswersColumnVersion)
	}
	requireAnswers(t, "the table after the refusal", tableAnswers(t, store), table)
	if hasColumn() || recordedVersion(t, store, planCancellationAnswersTableVersion) {
		t.Fatalf("the refused boot added the column or recorded %d", planCancellationAnswersTableVersion)
	}
}

func migrationNamed(t *testing.T, stem string) pgmigrate.Migration {
	t.Helper()
	for _, migration := range shippedMigrations(t) {
		if migration.Name == stem+".up.sql" {
			return migration
		}
	}
	t.Fatalf("the shipped set holds no %s.up.sql", stem)
	return pgmigrate.Migration{}
}
