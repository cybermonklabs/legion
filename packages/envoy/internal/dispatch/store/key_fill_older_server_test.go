//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const olderServer = `insert into server_processes (instance, commit, started_at, owner_lock_protocol, schema_version) values ('9e000000-0000-4000-8000-000000000001', 'older1', '2026-12-01T10:00:00Z', 1, 25)`

const recordsSessions = `insert into server_process_session_recording (instance, session_recording) select instance, 1 from server_processes`

func requireOlderServerStop(t *testing.T, database *Store, err error) {
	t.Helper()
	if !errors.Is(err, ErrKeyFillOlderServer) {
		t.Fatalf("beside a server that records no session's use the fill answers %v, want %v", err, ErrKeyFillOlderServer)
	}
	contentWant(t, database, `select paused || ' ' || stopped_because from key_fill_control`,
		"true the key fill stopped itself, because a server runs that does not record a session's use: instance 9e000000-0000-4000-8000-000000000001, commit older1, started at 2026-12-01T10:00:00Z")
}

func TestTheKeyFillStopsBesideAServerThatRecordsNoSessionUse(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	changeRow(t, database, `delete from key_fills`)
	changeRow(t, database, olderServer)
	fills := []keyFill{{table: guardedParent}, {table: guardedChild}}
	const begun = `select count(started_at)::text || ' ' || count(done_at) from key_fills`
	goOn := func() {
		t.Helper()
		var stop string
		if err := database.Pool.QueryRow(t.Context(), `select stopped_because from key_fill_control`).Scan(&stop); err != nil {
			t.Fatal(err)
		}
		if err := database.ClearKeyFillStop(t.Context(), stop, "the older server has ended"); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `update key_fill_control set paused = false`)
	}

	requireOlderServerStop(t, database, database.fillKeys(t.Context(), discardLog, classes, fills))
	contentWant(t, database, begun, "0 0")

	changeRow(t, database, recordsSessions)
	goOn()
	batches := 0
	fills[1].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
		if batches++; batches == 4 {
			changeRow(t, database, `delete from server_process_session_recording`)
		}
		return batch()
	}
	requireOlderServerStop(t, database, database.fillKeys(t.Context(), discardLog, classes, fills))
	contentWant(t, database, begun, "2 1")

	fills[1].around = nil
	changeRow(t, database, recordsSessions)
	goOn()
	if err := database.fillKeys(t.Context(), discardLog, classes, fills); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, begun, "2 2")
	changeRow(t, database, `delete from server_process_session_recording`)
	if err := database.fillKeys(t.Context(), discardLog, classes, fills); err != nil {
		t.Errorf("an older server after the fill's end stops it: %v", err)
	}
	contentWant(t, database, `select paused::text from key_fill_control`, "false")
}

// TestAStopOfTheKeyFillSkipsThePauseAfterItsBatch: a server that ends in that pause would lose the reason of the stop.
func TestAStopOfTheKeyFillSkipsThePauseAfterItsBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `update key_fill_control set paused = false, watched_until = null`)
	wait := func(float64, int64, time.Duration, int64) time.Duration { return time.Hour }
	for _, stop := range []error{ErrKeyFillOlderServer, ErrKeyFillStrayed} {
		ctx, end := context.WithCancel(t.Context())
		_, err := database.pausedAndPaced(clock.Real(), wait)(ctx, func() (bool, error) { end(); return false, stop })
		if err != stop {
			t.Errorf("after a batch that stops the fill, in a server that ends, the fill is told %v, want %v alone", err, stop)
		}
	}
}

// TestAStopOfTheKeyFillIsKeptInAServerThatEnds: the batch that finds the older server ends beside its server's own end.
func TestAStopOfTheKeyFillIsKeptInAServerThatEnds(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	changeRow(t, database, `delete from key_fills`)
	ctx, end := context.WithCancel(t.Context())
	batches := 0
	fill := keyFill{table: guardedParent, around: func(_ context.Context, batch func() (bool, error)) (bool, error) {
		if batches++; batches == 4 {
			changeRow(t, database, olderServer)
		}
		done, err := batch()
		if errors.Is(err, ErrKeyFillOlderServer) {
			end()
		}
		return done, err
	}}
	requireOlderServerStop(t, database, database.fillKeys(ctx, discardLog, classes, []keyFill{fill}))
}

func TestTheKeyFillStopsWhereItCannotReadWhichServersRecordSessions(t *testing.T) {
	t.Parallel()
	database, classes := openGuardedFill(t, nil)
	fillClock(t, database)
	changeRow(t, database, `drop table server_process_session_recording`)
	if err := database.fillKeys(t.Context(), discardLog, classes, []keyFill{{table: guardedParent}}); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Errorf("without the table the fill answers %v, want %s", err, pgerrcode.UndefinedTable)
	}
	contentWant(t, database, `select concat_ws(' ', paused, stopped_because like '%server_process_session_recording%', (select count(*) from guarded_parent where project_key is not null)) from key_fill_control`, "t t 0")
}

// TestTheGuidesStatementFindsTheProjectOfASessionThatOnlyAMigrationNamed: a migration made the session's row, so the
// session's first entry is younger than the row, and the server that stored the entry recorded no use.
func TestTheGuidesStatementFindsTheProjectOfASessionThatOnlyAMigrationNamed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	fillClock(t, database)
	fill := func() {
		t.Helper()
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
	}
	fill()
	for _, statement := range []string{
		`insert into agent_sessions (id, person, target_project_keys) values ('listed', null, '{SEEDA}'), ('migrated', null, '{}'), ('own', 'carol', '{}')`,
		`insert into events (type, issue_key, seq, actor, payload, notify)
			select 'issue.updated', 'KEYCASE-1', 2000 + row_number() over (), jsonb_build_object('kind', 'session', 'id', session, 'project', 'SEEDB'), '{}', false
			from unnest(array['listed', 'migrated', 'own']) session`,
		`insert into asks (id, issue_key, author, question) values ('9f000000-0000-4000-8000-000000000004', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which store?')`,
		`insert into definitions (id, person, ask_id, words, writer, agent_question, agent_answer, agent_answered_at)
			values ('9f000000-0000-4000-8000-000000000005', 'carol', '9f000000-0000-4000-8000-000000000004', '{store}', 'migrated', 'What is the store?', 'Words of the agent', now())`,
	} {
		contentExec(t, database, statement)
	}
	const answer = `select concat_ws(' ', target_project_keys @> '{SEEDB}') from definitions where writer = 'migrated'`
	contentWant(t, database, answer, "f")
	changeRow(t, database, stepsToBeginAgain(t))
	fill()
	contentWant(t, database, answer, "t")
	contentWant(t, database, `select string_agg(concat_ws(' ', id, coalesce(person, 'nobody'), target_project_keys), ', ' order by id) from agent_sessions where id in ('listed', 'migrated', 'own')`,
		"listed nobody {SEEDA,SEEDB}, migrated nobody {SEEDB}, own carol {SEEDB}")
}

func stepsToBeginAgain(t *testing.T) string {
	t.Helper()
	guide, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for block := range strings.SplitSeq(string(guide), "```sql\n") {
		if statement, _, closed := strings.Cut(block, "```"); closed && strings.HasPrefix(statement, "update key_fills set next_block = 0") {
			return statement
		}
	}
	t.Fatal("the guide holds no statement that begins steps of the key fill again")
	return ""
}

// TestTheGuidesStatementCorrectsWhatAnOlderServerLeft: a server that records no session's use writes behind the ended fill.
// The control is the fill without the statement, which passes over all of it.
func TestTheGuidesStatementCorrectsWhatAnOlderServerLeft(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	messagesAlone(t, database)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	fillClock(t, database)
	fill := func() {
		t.Helper()
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
	}
	fill()
	const id = "9f000000-0000-4000-8000-000000000003"
	for _, statement := range []string{
		`insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"carol"}', 'Can this ship?', 'person:dave')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'steer', 'the addressee', 'failed', 'Words of the agent')`,
		`insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"session","id":"late"}', 'A note of the agent')`,
		`insert into messages (id, author, body, target) values (md5($1)::uuid, '{"kind":"session","id":"late"}', 'An answer of the agent', 'person:carol')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error) values ($1, 'role:tester', 1, 'steer', 'the addressee', 'failed', 'Words of the agent')`,
		`insert into events (type, issue_key, seq, actor, payload, notify)
			select kind || '.delivery', case kind when 'comment' then 'KEYCASE-1' end, 1000 + row_number() over (), '{"kind":"session","id":"late"}',
				jsonb_build_object(kind || '_id', $1::text, 'target', 'role:tester', 'attempt', 1, 'state', 'failed', 'error', 'Words of the agent'), false
			from unnest(array['message', 'comment']) kind`,
		`insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which store?')`,
		`insert into definitions (id, person, ask_id, words, writer, agent_question, agent_answer, agent_answered_at)
			values ($1, 'carol', $1, '{store}', 'late', 'What is the store?', 'Words of the agent', now())`,
	} {
		contentExec(t, database, statement, id)
	}
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late", Person: "carol", Project: "SEEDB", Projects: []string{"SEEDB"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	const (
		words = `select concat_ws(' ', (select target_project_keys @> '{SEEDB}' from message_deliveries), (select target_project_keys @> '{SEEDB}' from comment_deliveries),
			(select bool_and(target_project_keys @> '{SEEDB}') from events where type like '%.delivery'), (select target_project_keys @> '{SEEDB}' from definitions))`
		own = `select concat_ws(' ', (select owner || coalesce(project_key, ' alone') from messages where author ->> 'kind' = 'session'))`
	)
	contentWant(t, database, words, "f f f f")
	contentWant(t, database, own, "session:late alone")
	fill()
	contentWant(t, database, words, "f f f f")

	changeRow(t, database, stepsToBeginAgain(t))
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Errorf("after the statement the fill is done: %t (%v), want steps left", done, err)
	}
	fill()
	contentWant(t, database, words, "t t t t")
	contentWant(t, database, own, "session:late alone")
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("after the steps ran again the fill is done: %t (%v), want no step left", done, err)
	}
	requireNoKeysOwed(t, database)
}

func requireNoKeysOwed(t *testing.T, database *Store) {
	t.Helper()
	for _, table := range KeyedTablesForTest() {
		if len(RowSecurityClasses[table].CustomKeyColumns) != 0 {
			continue
		}
		if owed := keysOwed(t, database, table); owed != 0 {
			t.Errorf("the fill has ended and owes %d rows of %s other keys, want none", owed, table)
		}
	}
}

func keysOwed(t *testing.T, database *Store, table string) (owed int) {
	t.Helper()
	condition, err := RowSecurityClasses.KeysOwedSQL(table)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.`+table+` t where `+condition).Scan(&owed); err != nil {
		t.Fatalf("count the rows of %s that are owed keys: %v", table, err)
	}
	return owed
}

// TestKeysOwedCountsWhatTheFillWouldChange: a placement that a row stored on purpose is not owed, though the session's
// project of today would give another key, which is what the metadata's ExpectedKeys compares with.
func TestKeysOwedCountsWhatTheFillWouldChange(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	messagesAlone(t, database)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	const id = "9f000000-0000-4000-8000-000000000004"
	contentExec(t, database, `insert into messages (id, author, body, target) values ($1, '{"kind":"session","id":"late"}', 'An answer of the agent', 'person:carol')`, id)
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A note')`, id)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late", Person: "carol", Project: "SEEDB", Projects: []string{"SEEDB"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	found, err := database.MisKeyedRowsForTest(t.Context(), "messages")
	if err != nil || len(found) != 1 {
		t.Fatalf("control: the comparison with today's sources finds %q (%v), want the agent's message", found, err)
	}
	requireNoKeysOwed(t, database)
	for _, change := range []struct{ name, sql string }{
		{"a key of another project", `update comments set project_key = 'SEEDB' where id = $1`},
		{"no key", `update comments set project_key = null where id = $1`},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), change.sql, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if owed := keysOwed(t, database, "comments"); owed != 1 {
			t.Errorf("%s: %d rows of comments are owed keys, want 1", change.name, owed)
		}
	}
	if _, err := RowSecurityClasses.KeysOwedSQL("search_records"); err == nil {
		t.Error("search_records, whose own columns state its keys, has a condition, want an error")
	}
}

func TestTheGuideBeginsTheListedStepsAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = now(), done_at = now(), next_block = 7`)
	changeRow(t, database, stepsToBeginAgain(t))
	var begun []string
	if err := database.Pool.QueryRow(t.Context(), `select array(select table_name from key_fills
		where done_at is null and next_block = 0 and started_at is not null order by table_name)`).Scan(&begun); err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(slices.Values(KeyFillStepsToBeginAgain())); !slices.Equal(begun, want) {
		t.Errorf("the guide's statement begins the steps %q again, want those of KeyFillStepsToBeginAgain: %q", begun, want)
	}
}

// TestAnUnrecordedAgentsWordsTakeTheProjectOfItsCredential: after the fill has ended, a request stores an agent's words in
// somebody else's item, and the agent's session has no row. The control is a write that carries no viewer.
func TestAnUnrecordedAgentsWordsTakeTheProjectOfItsCredential(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	messagesAlone(t, database)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	fillClock(t, database)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	for index, writer := range []struct {
		name, author, want string
		viewer             *Viewer
	}{
		{"a request of a credential for one project", `{"kind":"session","id":"unrecorded"}`, "t t", &Viewer{Session: "unrecorded", HeldTo: "SEEDB", Open: true, Sees: []string{"SEEDA", "SEEDB"}}},
		{"the server's own write of an error, whose author names the project", `{"kind":"session","id":"unrecorded","project":"SEEDB"}`, "t f", nil},
		{"control: a write that carries no viewer", `{"kind":"session","id":"unrecorded"}`, "f f", nil},
	} {
		t.Run(writer.name, func(t *testing.T) {
			id := fmt.Sprintf("9f000000-0000-4000-8000-00000000001%d", index)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if writer.viewer != nil {
					if err := SetViewer(t.Context(), tx, *writer.viewer); err != nil {
						return err
					}
				}
				for _, statement := range []string{
					`insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"carol"}', 'Can this ship?', 'person:dave')`,
					`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', 'unrecorded', 'sent')`,
					`update message_deliveries set state = 'failed', error = 'Words of the agent', error_author = '` + writer.author + `' where message_id = $1`,
					`insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which store?')`,
					`insert into definitions (id, person, ask_id, words, writer, agent_question) values ($1, 'carol', $1, '{store}', 'unrecorded', 'What is the store?')`,
					`update definitions set agent_answer = 'Words of the agent', agent_answered_at = now() where id = $1`,
				} {
					if _, err := tx.Exec(t.Context(), statement, id); err != nil {
						return fmt.Errorf("%s: %w", statement, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select concat_ws(' ', (select target_project_keys @> '{SEEDB}' from message_deliveries where message_id = '`+id+`'),
				(select target_project_keys @> '{SEEDB}' from definitions where id = '`+id+`'), (select 'recorded' from agent_sessions where id = 'unrecorded'))`, writer.want)
		})
	}
}
