package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	asksStateAlone   = 20270101150100
	asksStateFollows = 20270102070100
	asksStateCompare = 20270102070200
	shortAnswerAlone = 20270101150400
	stateAsk         = "90000000-0000-4000-8000-000000000011"
	stateRivalAsk    = "90000000-0000-4000-8000-000000000012"
	stateReply       = "80000000-0000-4000-8000-000000000011"
	stateProject     = "STATE"
	stateAsker       = "alice@example.com"
	stateReader      = "bob@example.com"
	stateAnswerer    = "carol@example.com"
	stateNamed       = "dave@example.com"
	stateDismisser   = "erin@example.com"
	stateNamedLater  = "frank@example.com"
	stateSnoozer     = "snoozer@example.com"
	stateSnoozerLeft = "grace@example.com"
	stateAskedAt     = "2026-12-01T09:00:00Z"
	stateRepliedAt   = "2026-12-01T09:30:00Z"
	stateSearchWords = "zebra"
)

type statedAnswer struct{ user, words, at string }

type askEnding struct {
	name, state string
	given, held *statedAnswer
	resolution  bool
	named       string
}

var (
	firstAnswer  = &statedAnswer{stateAnswerer, "the zebra", "2026-12-01T10:00:00.123456Z"}
	secondAnswer = &statedAnswer{stateAnswerer, "an okapi", "2026-12-01T11:00:00.123456Z"}
	thirdAnswer  = &statedAnswer{stateReader, "a giraffe", "2026-12-01T12:00:00.123456Z"}
	fourthAnswer = &statedAnswer{stateAnswerer, "a heron", "2026-12-01T13:00:00.123456Z"}
)

var askEndings = []askEnding{
	{name: "an answer that names a person", state: "answered", given: firstAnswer, named: stateNamed},
	{name: "another answer that names one more", state: "answered", given: secondAnswer, held: firstAnswer, named: stateNamedLater},
	{name: "the same answer again", state: "answered", given: secondAnswer, held: secondAnswer},
	{name: "a reopening", state: "open", held: secondAnswer},
	{name: "a decline", state: "resolved", resolution: true},
	{name: "a reopening after the decline", state: "open"},
	{name: "an answer of a person who reads the thread", state: "answered", given: thirdAnswer},
	{name: "a reopening after that answer", state: "open", held: thirdAnswer},
	{name: "a closed block", state: "resolved", resolution: true},
	{name: "a block that comes back with its answer", state: "answered", given: thirdAnswer},
	{name: "an answer of another person in its place", state: "answered", given: fourthAnswer, held: thirdAnswer, named: stateSnoozer},
}

func quotedSQL(value string) string { return `'` + strings.ReplaceAll(value, `'`, `''`) + `'` }

func (ending askEnding) facts(ask string, event int) (people, values []string) {
	at := stateAskedAt
	if ending.given != nil {
		at = ending.given.at
	}
	fact := func(kind, toKind, to string, asserted bool) {
		stated := fmt.Sprintf(`('ask', '%s', '%s', '%s', %s, '%s', '{}', %d, %t)`, ask, kind, toKind, quotedSQL(to), at, event, asserted)
		if toKind == "person" {
			people = append(people, stated)
		} else {
			values = append(values, stated)
		}
	}
	if given := ending.given; given != nil {
		fact("answered_by", "person", given.user, true)
		fact("decided_by", "person", given.user, true)
	}
	if held := ending.held; held != nil && (ending.given == nil || ending.given.user != held.user) {
		fact("answered_by", "person", held.user, false)
		fact("decided_by", "person", held.user, false)
	}
	fact("answer_state", "value", ending.state, true)
	answer := func(stated *statedAnswer, asserted bool) {
		fact("answer", "value", stated.words, asserted)
		fact("selected", "value", `["Yes"]`, asserted)
		fact("answered_at", "value", stated.at, asserted)
	}
	if ending.given != nil {
		answer(ending.given, true)
	} else if ending.held != nil {
		answer(ending.held, false)
	}
	return people, values
}

func statedSQL(facts []string) string {
	if len(facts) == 0 {
		return ""
	}
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ` + strings.Join(facts, ", ") + `;`
}

func (ending askEnding) factsSQL(ask string, event int) string {
	people, values := ending.facts(ask, event)
	return statedSQL(append(people, values...))
}

// factsInTwoSQL stores the facts as the graph's writer does: those that name a person come last, in a
// statement of their own.
func (ending askEnding) factsInTwoSQL(ask string, event int) string {
	people, values := ending.facts(ask, event)
	return statedSQL(values) + statedSQL(people)
}

func (ending askEnding) rowSQL(ask string) string {
	answer, resolution := "null", "null"
	if given := ending.given; given != nil {
		answer = quotedSQL(`{"user":"` + given.user + `","selected":["Yes"],"text":"` + given.words + `","at":"` + given.at + `"}`)
	}
	if ending.resolution {
		resolution = `'{"kind":"declined"}'`
	}
	return `update asks set state = '` + ending.state + `', answer = ` + answer + `, resolution = ` + resolution + ` where id = '` + ask + `';`
}

func (ending askEnding) peopleSQL(ask string) string {
	var people string
	if ending.named != "" {
		people = `insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id) values
			('` + ending.named + `', '` + ask + `', 'ask', '` + stateProject + `', 'STATE-1', null, '-infinity', '-infinity', '` + ask + `')
			on conflict (login, thread_id) do update
			set read_through = excluded.read_through, replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id
			where user_threads.read_through is null;`
	}
	if ending.given != nil {
		people += `update user_threads set dismissed_at = now(), read_through = greatest(read_through, now())
			where login = '` + ending.given.user + `' and thread_id = '` + ask + `' and replied_at is not null and replied_at <= greatest(read_through, now());`
	}
	return people
}

type askWriter struct {
	name string
	sql  func(ending askEnding, ask string, event int) string
}

var (
	rowFirstWriter = askWriter{"the row first", func(ending askEnding, ask string, event int) string {
		return ending.rowSQL(ask) + ending.peopleSQL(ask) + ending.factsSQL(ask, event)
	}}
	factsFirstWriter = askWriter{"the facts first", func(ending askEnding, ask string, event int) string {
		return ending.peopleSQL(ask) + ending.factsSQL(ask, event) + ending.rowSQL(ask)
	}}
	factsAloneWriter = askWriter{"the facts alone", func(ending askEnding, ask string, event int) string {
		return ending.peopleSQL(ask) + ending.factsSQL(ask, event)
	}}
	rowThenPeopleLastWriter = askWriter{"the row first, the people of the facts last", func(ending askEnding, ask string, event int) string {
		return ending.rowSQL(ask) + ending.peopleSQL(ask) + ending.factsInTwoSQL(ask, event)
	}}
	peopleLastWriter = askWriter{"the facts alone, their people last", func(ending askEnding, ask string, event int) string {
		return ending.peopleSQL(ask) + ending.factsInTwoSQL(ask, event)
	}}
	askWriters = []askWriter{rowFirstWriter, factsFirstWriter, factsAloneWriter, rowThenPeopleLastWriter, peopleLastWriter}
)

const stateAuthorSQL = `'{"kind":"user","id":"` + stateAsker + `"}'`

func stateNodeSQL(ask string) string {
	return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('ask', '` + ask + `', 'ask', 'project', 'live', '` + stateAskedAt + `', ` + stateAuthorSQL + `, 0, '` + stateProject + `');`
}

func stateRowSQL(ask, state string) string {
	return `insert into asks (id, node_kind, node_address, issue_key, question, options, state, author, created_at) values
		('` + ask + `', 'ask', '` + ask + `', 'STATE-1', 'which animal', '[{"label":"Yes"}]', '` + state + `', ` + stateAuthorSQL + `, '` + stateAskedAt + `');`
}

func seedStateQuestion(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed a question with a thread", `
		insert into projects (key, name, default_assignee) values ('`+stateProject+`', 'state', '`+stateAsker+`');
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('STATE-1', '`+stateProject+`', 1, 't', 'todo', '{}', 'a0');`+
		stateNodeSQL(stateAsk)+stateRowSQL(stateAsk, "open")+`
		alter table user_threads alter column read_through drop not null;
		insert into user_threads (login, thread_id, kind, project_key, issue_key, version) values
			('`+stateSnoozer+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', 2),
			('`+stateSnoozerLeft+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', 4);
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) values
			('`+stateReader+`', '`+stateAsk+`', 'comment', '`+stateProject+`', 'STATE-1', '`+stateRepliedAt+`');
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id, dismissed_at, version) values
			('`+stateAnswerer+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', '`+stateAskedAt+`', '`+stateRepliedAt+`', '`+stateReply+`', null, 3),
			('`+stateDismisser+`', '`+stateAsk+`', 'ask', '`+stateProject+`', 'STATE-1', '`+stateRepliedAt+`', '`+stateRepliedAt+`', '`+stateReply+`', '`+stateRepliedAt+`', 5);`)
}

func clearedMarksSQL() string {
	return `delete from ask_block_state; delete from refs_forms_owed; delete from search_items_queue; delete from search_term_queue;`
}

// sinceSQL names a time that a transaction of the test took from its clock, which no two databases share.
func sinceSQL(column string) string {
	return `case when ` + column + ` = now() then 'now' when ` + column + ` > '` + stateAskedAt + `'::timestamptz + interval '1 day' then 'an earlier write' else ` + column + `::text end`
}

func stateOfSQL(what string) string {
	switch what {
	case "the threads":
		return `select coalesce(string_agg(concat_ws(' ', login, 'read', ` + sinceSQL("read_through") + `, 'replied', replied_at, 'by', last_reply_id,
			'dismissed', ` + sinceSQL("dismissed_at") + `, 'version', version, 'unread', unread), E'\n' order by login), '') from user_threads`
	case "the marks":
		return `select concat_ws(' ', 'blocks', (select count(*) from ask_block_state where owed_at is not null and windows_owed_at is not null),
			'forms', (select count(*) from refs_forms_owed), 'search row', (select count(distinct item_id) from search_items_queue))`
	case "the search":
		return `select search::text from asks where id = '` + stateAsk + `'`
	default:
		return `select concat_ws(' ', state, project_key) from asks where id = '` + stateAsk + `'`
	}
}

// statesAfter gives what the database holds after each ending of one question, read in the transaction
// that writes it.
func statesAfter(t *testing.T, database *Store, writer askWriter) map[string]string {
	t.Helper()
	seedStateQuestion(t, database)
	held := map[string]string{}
	for index, ending := range askEndings {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), clearedMarksSQL()+writer.sql(ending, stateAsk, index+1)); err != nil {
			t.Fatalf("%s, %s: %v", writer.name, ending.name, err)
		}
		for _, what := range []string{"the row", "the search", "the threads", "the marks"} {
			var found string
			if err := tx.QueryRow(t.Context(), stateOfSQL(what)).Scan(&found); err != nil {
				t.Fatalf("read %s after %s: %v", what, ending.name, err)
			}
			held[what+" after "+ending.name] = found
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("%s, %s: %v", writer.name, ending.name, err)
		}
	}
	return held
}

// TestTheStateFollowsItsFactsAsTheReleaseBeforeWroteIt compares each ending with the schema on which the
// row alone starts the search text, the Reply rows and the marks.
func TestTheStateFollowsItsFactsAsTheReleaseBeforeWroteIt(t *testing.T) {
	t.Parallel()
	want := statesAfter(t, openMigratedTestStore(t, asksStateAlone), rowFirstWriter)
	for _, writer := range askWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			got := statesAfter(t, openTestStore(t), writer)
			for what, held := range want {
				if got[what] != held {
					t.Errorf("%s:\n%s\nwant:\n%s", what, got[what], held)
				}
			}
		})
	}
}

func TestTheStateFollowsItsFactsWithAPartForTheNamedSnoozerAlone(t *testing.T) {
	t.Parallel()
	ending := askEnding{state: "answered", given: firstAnswer, named: stateSnoozer}
	for _, writer := range askWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedStateQuestion(t, database)
			rowOf := func(login, columns string) string {
				t.Helper()
				var row string
				if err := database.Pool.QueryRow(t.Context(), `select (`+columns+`)::text from user_threads where login = $1 and thread_id = $2`, login, stateAsk).Scan(&row); err != nil {
					t.Fatalf("read the Reply row of %s: %v", login, err)
				}
				return row
			}
			left := rowOf(stateSnoozerLeft, "to_jsonb(user_threads)")
			if err := commitOf(t.Context(), database, writer.sql(ending, stateAsk, 1)); err != nil {
				t.Fatal(err)
			}
			if held := rowOf(stateSnoozerLeft, "to_jsonb(user_threads)"); held != left {
				t.Errorf("the row of the person whom the answer does not name is %s, want %s", held, left)
			}
			times := `replied_at = '` + firstAnswer.at + `' and read_through = '` + firstAnswer.at + `'::timestamptz - interval '1 microsecond' and last_reply_id = thread_id and unread`
			if rowOf(stateSnoozer, times) != "true" || rowOf(stateSnoozer, "version") != "2" {
				t.Errorf("the row of the named person is %s, want the times of the answer, unread, and version 2", rowOf(stateSnoozer, "to_jsonb(user_threads)"))
			}
		})
	}
}

// TestTheStateFollowsItsFactsWithOneWrite counts the writes of each ending. A server that still writes the
// row leaves the fill at most the search text.
func TestTheStateFollowsItsFactsWithOneWrite(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		askWriter
		own int
	}{{rowFirstWriter, 1}, {factsFirstWriter, 1}, {factsAloneWriter, 0}, {rowThenPeopleLastWriter, 1}, {peopleLastWriter, 0}} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedStateQuestion(t, database)
			execFixture(t, t.Context(), database, "count the writes", `
				create table counted_writes (what text);
				create function count_write() returns trigger language plpgsql as $$ begin insert into public.counted_writes values (tg_argv[0]); return null; end $$;
				create trigger zzz_row after update on asks for each row execute function count_write('row');
				create trigger zzz_state after update on asks for each row when (old.state is distinct from new.state) execute function count_write('state');
				create trigger zzz_bob after update on user_threads for each row when (old.login = '`+stateReader+`') execute function count_write('reply');`)
			for index, want := range []struct{ filled, states, replies int }{{1, 1, 1}, {1, 0, 1}, {0, 0, 0}} {
				ending := askEndings[index]
				if err := commitOf(t.Context(), database, `delete from counted_writes;`+writer.sql(ending, stateAsk, index+1)); err != nil {
					t.Fatalf("%s: %v", ending.name, err)
				}
				var rows, states, replies int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where what = 'row'), count(*) filter (where what = 'state'), count(*) filter (where what = 'reply') from counted_writes`).
					Scan(&rows, &states, &replies); err != nil {
					t.Fatal(err)
				}
				if rows != writer.own+want.filled || states != want.states || replies != want.replies {
					t.Errorf("%s writes the row %d times, its state %d times and a reader's Reply row %d times, want %d, %d and %d",
						ending.name, rows, states, replies, writer.own+want.filled, want.states, want.replies)
				}
			}
		})
	}
}

func TestTheStateFollowsItsFactsToTheLastOfTwoEndings(t *testing.T) {
	t.Parallel()
	answered, reopened := askEndings[0], askEnding{state: "open", held: firstAnswer}
	first, second := answered.factsSQL(stateAsk, 1), askEndings[1].factsSQL(stateAsk, 2)
	for _, test := range []struct{ name, state, write string }{
		{"the facts alone", "open", answered.factsSQL(stateAsk, 1) + reopened.factsSQL(stateAsk, 2)},
		{"both rows first", "open", answered.rowSQL(stateAsk) + reopened.rowSQL(stateAsk) + answered.factsSQL(stateAsk, 1) + reopened.factsSQL(stateAsk, 2)},
		{"each row before its facts", "open", answered.rowSQL(stateAsk) + answered.factsSQL(stateAsk, 1) + reopened.rowSQL(stateAsk) + reopened.factsSQL(stateAsk, 2)},
		{"two answers in one statement", "answered", strings.TrimSuffix(first, ";") + ", " + second[strings.Index(second, "values ")+len("values "):]},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedStateQuestion(t, database)
			if err := commitOf(t.Context(), database, test.write); err != nil {
				t.Fatal(err)
			}
			var state string
			var answered bool
			var version int
			if err := database.Pool.QueryRow(t.Context(), `select asked.state, asked.search @@ to_tsquery('english', '`+stateSearchWords+`'), thread.version
				from asks asked join user_threads thread on thread.thread_id = asked.id and thread.login = '`+stateDismisser+`' where asked.id = '`+stateAsk+`'`).Scan(&state, &answered, &version); err != nil {
				t.Fatal(err)
			}
			if state != test.state || answered || version != 6 {
				t.Errorf("the question is %s, search finds its first answer: %t, and the Reply row has version %d, want %s, false and 6", state, answered, version, test.state)
			}
		})
	}
}

func TestTheStateFollowsItsFactsWithNoAnswerInTheRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	for event, state := range []string{"answered", "resolved", "open"} {
		t.Run(state, func(t *testing.T) {
			if err := commitOf(t.Context(), database, askStateSQL(stateAsk, state)+numberedStateSQL(stateAsk, 1000000+event, state)); err != nil {
				t.Fatal(err)
			}
			var held string
			if err := database.Pool.QueryRow(t.Context(), `select state from asks where id = $1 and answer is null and resolution is null`, stateAsk).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != state {
				t.Errorf("the question is %s, want %s", held, state)
			}
		})
	}
}

func askStateSQL(ask, state string) string {
	return `update asks set state = '` + state + `' where id = '` + ask + `';`
}

func numberedStateSQL(ask string, number int, state string) string {
	return `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		(` + strconv.Itoa(number) + `, 'ask', '` + ask + `', 'answer_state', 'value', '` + state + `', '` + stateAskedAt + `', '{}', ` + strconv.Itoa(number) + `);`
}

func TestTheStateFollowsItsFactsOrTheCommitIsRefused(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	execFixture(t, t.Context(), database, "answer and resolve the question", numberedStateSQL(stateAsk, 1000000, "answered")+numberedStateSQL(stateAsk, 1000001, "resolved"))
	const facts = ` where from_kind = 'ask' and from_id = '` + stateAsk + `' and kind = 'answer_state'`
	for _, test := range []struct{ name, write string }{
		{"another state in the row", askStateSQL(stateAsk, "answered")},
		{"another number that makes an older fact the newest", `update graph_tuples set seq = 1000002` + facts + ` and seq = 1000000`},
		{"another state in the newest fact", `update graph_tuples set to_id = 'open'` + facts + ` and seq = 1000001`},
		{"the newest fact taken back", `update graph_tuples set asserted = false` + facts + ` and seq = 1000001`},
		{"the newest fact removed", `delete from graph_tuples` + facts + ` and seq = 1000001`},
		{"the newest fact under another name", `update graph_tuples set kind = 'mentions'` + facts + ` and seq = 1000001`},
		{"a fact that gets the name of a state", `insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			(1000003, 'ask', '` + stateAsk + `', 'mentions', 'value', 'open', now(), '{}', 0); update graph_tuples set kind = 'answer_state' where seq = 1000003`},
		{"a question that starts as answered", stateNodeSQL(stateRivalAsk) + stateRowSQL(stateRivalAsk, "answered")},
	} {
		t.Run(test.name, func(t *testing.T) {
			ask := stateAsk
			if strings.Contains(test.write, stateRivalAsk) {
				ask = stateRivalAsk
			}
			err := commitOf(t.Context(), database, test.write)
			requireGuardRefused(t, err, factsAskGuard, ask)
			if !strings.Contains(err.Error(), "differs from the graph: state") {
				t.Errorf("the message is %q, want it to name the state", err)
			}
		})
	}
}

func TestTheStateFollowsItsFactsWithTheHighestNumber(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	lower := openFactsWriter(t, database, `select 1`)
	if err := commitOf(t.Context(), database, numberedStateSQL(stateAsk, 1000001, "resolved")); err != nil {
		t.Fatal(err)
	}
	if err := lower.execAndCommit(t.Context(), numberedStateSQL(stateAsk, 1000000, "answered")); err != nil {
		t.Fatalf("a fact with a lower number that comes later: %v", err)
	}
	requireAskState(t, database, stateAsk, "resolved")
}

func requireAskState(t *testing.T, database *Store, ask, want string) {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(t.Context(), `select state from asks where id = $1`, ask).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != want {
		t.Errorf("the question is %s, want %s", state, want)
	}
}

func TestTheStateFollowsItsFactsWhereTwoWritersMeet(t *testing.T) {
	t.Parallel()
	answered, resolved := askEndings[0], askEnding{state: "resolved", resolution: true}
	for _, writer := range []askWriter{rowFirstWriter, factsAloneWriter} {
		for _, factFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, a fact beside it first: %t", writer.name, factFirst), func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedStateQuestion(t, database)
				answers, states := writer.sql(answered, stateAsk, 1), resolved.factsSQL(stateAsk, 2)
				if factFirst {
					answers, states = states, answers
				}
				first := openFactsWriter(t, database, answers)
				second := openFactsWriter(t, database, `select 1`)
				second.untilItEndsOrWaits(t, database, func() error { return second.execAndCommit(context.WithoutCancel(t.Context()), states) })
				if err := first.tx.Commit(t.Context()); err != nil {
					t.Fatalf("the first writer: %v", err)
				}
				<-second.ended
				if second.err != nil {
					t.Fatalf("the second writer: %v", second.err)
				}
				want := "resolved"
				if factFirst {
					want = "answered"
				}
				requireAskState(t, database, stateAsk, want)
			})
		}
	}
}

func TestTheStateFollowsItsFactsWhereTheLowerNumberWaits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	higher := openFactsWriter(t, database, numberedStateSQL(stateAsk, 1000001, "resolved"))
	lower := openFactsWriter(t, database, `select 1`)
	lower.untilItEndsOrWaits(t, database, func() error {
		return lower.execAndCommit(context.WithoutCancel(t.Context()), numberedStateSQL(stateAsk, 1000000, "answered"))
	})
	if err := higher.tx.Commit(t.Context()); err != nil {
		t.Fatalf("the writer of the higher number: %v", err)
	}
	<-lower.ended
	if lower.err != nil {
		t.Fatalf("the writer of the lower number: %v", lower.err)
	}
	requireAskState(t, database, stateAsk, "resolved")
}

func TestTheStateFollowsItsFactsWhereAQuestionComesBesideThem(t *testing.T) {
	t.Parallel()
	question, fact := stateNodeSQL(stateRivalAsk)+stateRowSQL(stateRivalAsk, "open"), numberedStateSQL(stateRivalAsk, 1000000, "answered")
	for _, test := range []struct{ name, first, second string }{
		{"the question commits first", question, fact},
		{"the fact commits first", fact, question},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedStateQuestion(t, database)
			first, second := openFactsWriter(t, database, test.first), openFactsWriter(t, database, test.second)
			if err := first.tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireGuardRefused(t, second.tx.Commit(t.Context()), factsAskGuard, stateRivalAsk)
		})
	}
}

func TestTheStateFollowsItsFactsAtReadCommittedAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	for _, isolation := range []string{"repeatable read", "serializable"} {
		t.Run(isolation, func(t *testing.T) {
			err := commitOf(t.Context(), database, `set transaction isolation level `+isolation+`;`+numberedStateSQL(stateAsk, 1000000, "answered"))
			if err == nil || !strings.Contains(err.Error(), "requires READ COMMITTED isolation") {
				t.Errorf("the commit answered %v, want a refusal of the isolation", err)
			}
		})
	}
}

// TestTheStateFollowsItsFactsAndStartsNothingElse replaces the fill, the guard and the stamp of the row's
// protection with functions that fail.
func TestTheStateFollowsItsFactsAndStartsNothingElse(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	execFixture(t, t.Context(), database, "answer the question", askEndings[0].factsSQL(stateAsk, 1))
	const facts = ` where from_kind = 'ask' and from_id = '` + stateAsk + `'`
	for _, test := range []struct {
		name, write string
		failing     []string
		starts      bool
	}{
		{"a fact of another kind, and a state of another item", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select kind.item, '` + stateAsk + `', kind.fact, 'value', 'x', now(), '{}', 0 from (values ('ask', 'answer'), ('ask', 'selected'), ('issue', 'answer_state'), ('comment', 'answer_state')) kind (item, fact)`, []string{"graph_tuples_state_fill", "graph_tuples_item_guard"}, false},
		{"a state", numberedStateSQL(stateAsk, 1000000, "open"), []string{"graph_tuples_state_fill"}, true},
		{"a person who answered", statedSQL([]string{`('ask', '` + stateAsk + `', 'answered_by', 'person', '` + stateReader + `', now(), '{}', 3, true)`}), []string{"graph_tuples_state_fill"}, true},
		{"a person who answered no more", statedSQL([]string{`('ask', '` + stateAsk + `', 'answered_by', 'person', '` + stateAnswerer + `', now(), '{}', 3, false)`}), []string{"graph_tuples_state_fill"}, false},
		{"the protection keys of a state", `update graph_tuples set project_key = 'ELSE', owner = 'person:alice@example.com'` + facts, []string{"graph_tuples_state_fill", "graph_tuples_item_guard"}, false},
		{"the same state in the row", askStateSQL(stateAsk, "answered"), []string{"asks_guard"}, false},
		{"a reopening, for the row's protection", askEnding{state: "open", held: firstAnswer}.factsSQL(stateAsk, 2), []string{"asks_row_security_stamp"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			for _, function := range test.failing {
				if _, err := tx.Exec(t.Context(), `create or replace function `+function+`() returns trigger language plpgsql as $$ begin raise exception 'it started'; end $$`); err != nil {
					t.Fatal(err)
				}
			}
			_, err = tx.Exec(t.Context(), test.write+`;set constraints all immediate`)
			if err != nil && !strings.Contains(err.Error(), "it started") {
				t.Fatal(err)
			}
			if started := err != nil; started != test.starts {
				t.Errorf("the write starts %s: %t, want %t", strings.Join(test.failing, " or "), started, test.starts)
			}
		})
	}
}

func TestTheStateFollowsItsFactsInSearch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	finds := func(ask, word string) bool {
		t.Helper()
		var found bool
		if err := database.Pool.QueryRow(t.Context(), `select search @@ to_tsquery('english', $2) from asks where id = $1`, ask, word).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	reworded := `update asks set question = 'which bird' where id = '` + stateAsk + `';`
	for _, step := range []struct {
		name, write string
		finds       bool
	}{
		{"an answer", rowFirstWriter.sql(askEndings[0], stateAsk, 1), true},
		{"other words of the question", reworded, true},
		{"a reopening that leaves the old answer in the row", askEnding{state: "open", held: firstAnswer}.factsSQL(stateAsk, 2), false},
		{"other words after it", strings.Replace(reworded, "bird", "fish", 1), false},
	} {
		if err := commitOf(t.Context(), database, step.write); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := finds(stateAsk, stateSearchWords); got != step.finds {
			t.Errorf("after %s search finds the old answer: %t, want %t", step.name, got, step.finds)
		}
	}
	added := stateNodeSQL(stateRivalAsk) + askEndings[0].factsSQL(stateRivalAsk, 1) + stateRowSQL(stateRivalAsk, "answered")
	if err := commitOf(t.Context(), database, added); err != nil {
		t.Fatalf("a question whose facts stand before its row: %v", err)
	}
	var answerer bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from user_threads where thread_id = $1 and login = $2)`, stateRivalAsk, stateAnswerer).Scan(&answerer); err != nil {
		t.Fatal(err)
	}
	if !finds(stateRivalAsk, stateSearchWords) || !answerer {
		t.Errorf("search finds the answer of a question whose facts stood before its row: %t, and its answerer follows it: %t, want both", finds(stateRivalAsk, stateSearchWords), answerer)
	}
}

// TestTheStateFollowsItsFactsWithTheAnswerOfTheView holds the answer that the triggers read equal to the one
// that the lists read.
func TestTheStateFollowsItsFactsWithTheAnswerOfTheView(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedStateQuestion(t, database)
	for index, ending := range askEndings {
		if err := commitOf(t.Context(), database, ending.factsSQL(stateAsk, index+1)); err != nil {
			t.Fatal(err)
		}
		var viewed, read string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select (answer - 'act')::text from ask_answers where ask_id = $1), 'none'), coalesce((select answer::text from ask_answer($1)), 'none')`, stateAsk).Scan(&viewed, &read); err != nil {
			t.Fatal(err)
		}
		if viewed != read || (ending.given != nil) != (read != "none") {
			t.Errorf("after %s the triggers read the answer %s, and the view gives %s", ending.name, read, viewed)
		}
	}
}

func TestTheStateFollowsItsFactsOrTheMigrationStops(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, asksStateFollows)
	seedStateQuestion(t, database)
	execFixture(t, t.Context(), database, "add a second question", stateNodeSQL(stateRivalAsk)+stateRowSQL(stateRivalAsk, "open"))
	const differs = ` differs from the graph: state`
	requireStops(t, database, asksStateCompare, []stoppedMigration{
		{"each question in the state of its facts", numberedStateSQL(stateAsk, 1000000, "resolved"), ""},
		{"a question in another state", askStateSQL(stateAsk, "answered"), "question " + stateAsk + differs},
		{"two questions in another state", askStateSQL(stateRivalAsk, "answered") + askStateSQL(stateAsk, "resolved"), "question " + stateAsk + differs + "; question " + stateRivalAsk + differs},
		{"a fact with a higher number that says something else", numberedStateSQL(stateAsk, 1000000, "answered") + `update graph_tuples set seq = 999999 where seq = 1000000;` +
			numberedStateSQL(stateAsk, 1000001, "open") + askStateSQL(stateAsk, "answered"), "question " + stateAsk + differs},
	})
}

func TestTheStateFollowsItsFactsAndIsComparedBesideWrites(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, asksStateFollows)
	seedStateQuestion(t, database)
	requireComparedBesideWrites(t, database, asksStateCompare, "artifacts", `update asks set urgency = 'high' where id = '`+stateAsk+`'`)
}

// TestTheStateFollowsItsFactsAndAMutedThreadStaysMuted applies the files of the release to a database that has every
// file before them, also those with a higher number. A reply after each of them leaves a muted row dismissed and read.
func TestTheStateFollowsItsFactsAndAMutedThreadStaysMuted(t *testing.T) {
	t.Parallel()
	database, migrations := openEmptyTestStore(t), shippedMigrations(t)
	files := []int{asksStateAlone, shortAnswerAlone, asksStateFollows, asksStateCompare}
	if _, err := database.applyPending(t.Context(), migrations, func(version int) bool {
		return version <= asksStateCompare && !slices.Contains(files, version)
	}); err != nil {
		t.Fatal(err)
	}
	seedStateQuestion(t, database)
	changeRow(t, database, `update user_threads set muted = true where login = $1`, stateDismisser)
	requireMuted := func(after, at string) {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(', ', case when muted then 'muted' end, case when dismissed_at is not null then 'dismissed' end,
			case when unread then 'unread' end, case when replied_at = $2 then 'replied' end, case when read_through = $2 then 'read' end)
			from user_threads where login = $1`, stateDismisser, at).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if want := "muted, dismissed, replied, read"; held != want {
			t.Errorf("after %s the muted row is %q, want %q", after, held, want)
		}
	}
	reply := func(after, at string) {
		t.Helper()
		changeRow(t, database, `select user_threads_record($1, 'ask', 'session', 's1', $2, gen_random_uuid(), true, 'STATE-1', null)`, stateAsk, at)
		requireMuted(after, at)
	}
	reply("a reply before the files", "2026-12-01T09:40:00Z")
	for index, version := range files {
		file := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == version })
		if err := database.applyMigration(t.Context(), migrations, migrations[file]); err != nil {
			t.Fatal(err)
		}
		reply("a reply after "+migrations[file].Name, fmt.Sprintf("2026-12-01T09:5%d:00Z", index))
	}
	execFixture(t, t.Context(), database, "answer the question", factsAloneWriter.sql(askEndings[0], stateAsk, 1))
	requireMuted("an answer", firstAnswer.at)
}
