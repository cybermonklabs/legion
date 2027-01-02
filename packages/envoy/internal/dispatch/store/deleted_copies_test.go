//go:build testhooks

package store

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const deletedCopiesStand = 20270102095900

func openWithCopies(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, deletedCopiesStand))
	seedCopiedCommandBar(t, database)
	seedItems(t, database)
	seedAnswers(t, database)
	return database
}

func takeAwayFacts(ask, kind string) string {
	return `delete from graph_tuples where from_kind = 'ask' and from_id = '` + ask + `' and kind in ('` + kind + `')`
}

func TestNoCopyIsDeletedThatTheGraphLacks(t *testing.T) {
	t.Parallel()
	const answered, shortAnswer, reader = "question " + factsAnsweredAsk + ": ", "short answer " + factsRequest + ": ", "follower reader of question " + factsAnsweredAsk + ": since"
	const request = ` where kind = 'interaction' and id = '` + factsRequest + `'`
	for _, test := range []struct{ name, take, want string }{
		{"who answered", takeAwayFacts(factsAnsweredAsk, "answered_by"), answered + "user"},
		{"the selected option", takeAwayFacts(factsAnsweredAsk, "selected"), answered + "selected"},
		{"the words of an answer", takeAwayFacts(factsAnsweredAsk, "answer"), answered + "text"},
		{"the time of an answer", takeAwayFacts(factsAnsweredAsk, "answered_at"), answered + "at"},
		{"who acted", takeAwayFacts(factsAnsweredAsk, "answer_act"), answered + "act"},
		{"a member of an answer that no fact holds", `update asks set answer = answer || '{"option":"a"}' where id = '` + factsAnsweredAsk + `'`, answered + "a member that the graph does not know"},
		{"a resolution", takeAwayFacts(factsResolvedAsk, "resolution"), "question " + factsResolvedAsk + ": resolution"},
		{"a follower", takeAwayFacts(factsAnsweredAsk, "followed_by"), reader},
		{"the time of a follower", `update graph_tuples set at = now() where kind = 'followed_by'`, reader},
		{"the words of a short answer", `update graph_nodes set attributes = attributes - 'words'` + request, shortAnswer + "words"},
		{"the time of a short answer", `update graph_nodes set made_at = now()` + request, shortAnswer + "created_at"},
		{"the end of a short answer", `update graph_nodes set attributes = attributes - 'ends_at'` + request, shortAnswer + "ends_at"},
		{"the person of a short answer", `update graph_nodes set made_by = '{"kind":"user","id":"bob@example.com"}'` + request, shortAnswer + "card_person"},
		{"the node of a short answer", `delete from graph_nodes` + request, shortAnswer + "words, created_at, ends_at, card_person"},
		{"a part of a short answer", `delete from graph_tuples where kind = 'frame'`, "part 1 of short answer " + factsRequest + ": name, data or created_at"},
		{"two rows", takeAwayFacts(factsAnsweredAsk, `followed_by', 'answered_by`), reader + "; " + answered + "user"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openWithCopies(t)
			execFixture(t, t.Context(), database, "take a fact away", `set local session_replication_role = replica; `+test.take)
			stored := func() string {
				return itemsOf(t, database) + commandBarOf(t, database) + copiedPartsOf(t, database) + readWholeRows(t, database, "ask_followers")
			}
			before := stored()
			err := database.migrate(t.Context(), migrationsThrough(t, math.MaxInt))
			if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || !strings.HasSuffix(state.PgError().Message, ", the first by kind and id: "+test.want) {
				t.Errorf("the migrations answer %v, want them to stop and name %q alone", err, test.want)
			}
			if after := stored(); after != before {
				t.Errorf("the refused migrations left\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestTheCheckBeforeTheDeletionsSaysHowManyRowsItRead(t *testing.T) {
	t.Parallel()
	database := openWithCopies(t)
	execFixture(t, t.Context(), database, "add followers that the graph lacks", `set local session_replication_role = replica;
		insert into ask_followers (ask_id, session_id) select '`+factsAnsweredAsk+`', 'reader-' || n from generate_series(1, 7) n;
		delete from going_events`)
	var asks, followers, requests int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from asks where answer is not null or resolution is not null),
		(select count(*) from ask_followers), (select count(*) from going_requests)`).Scan(&asks, &followers, &requests); err != nil {
		t.Fatal(err)
	}
	var said []string
	config := database.Pool.Config().ConnConfig
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		said = append(said, notice.SeverityUnlocalized+" "+notice.Message)
	}
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	_, err = conn.Exec(t.Context(), readMigrationText(t, "20270102095900_deleted_copies_stand_in_the_graph.up.sql"))
	if !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("the check answers %v, want it to stop for the seven followers", err)
	}
	want := fmt.Sprintf("WARNING deleted_copies_stand_in_the_graph: compared %d rows of asks, %d of ask_followers, %d of going_requests and 0 of going_events with the graph",
		asks, followers, requests)
	if asks == 0 || requests == 0 || !slices.Equal(said, []string{want}) {
		t.Errorf("the check says %q, want %q with questions and short answers in it", said, want)
	}
}

func TestCopiesAreDeletedOnceTheGraphHoldsThem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, change string }{
		{"every copy equal to the graph", `select 1`},
		{"an answer that the release before changed", answerFactSQL(factsAnsweredAsk, "answer", "yes", 2, false) + answerFactSQL(factsAnsweredAsk, "answer", "no", 2, true) +
			answerFactSQL(factsAnsweredAsk, "answer_act", factsFirstAct, 2, false) + answerFactSQL(factsAnsweredAsk, "answered_at", "later", 2, true)},
		{"a question that the release before opened again", answerFactSQL(factsResolvedAsk, "answer_state", "resolved", 2, false) + answerFactSQL(factsResolvedAsk, "resolution", "{}", 2, false)},
		{"a follower who follows no more", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, now(), who, source_event, false from graph_tuples where kind = 'followed_by'`},
		{"a short answer that the release before wrote", requestNodeSQL(factsNewRequest) + `insert into going_requests (id) values ('` + factsNewRequest + `');`},
		{"a short answer from before the card had a person", `update going_requests set card_person = null`},
		{"an answer with no selected option", `update asks set answer = answer || '{"selected":null,"act":null,"text":null}' where id = '` + factsAnsweredAsk + `'`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openWithCopies(t)
			execFixture(t, t.Context(), database, "change the rows", test.change)
			if err := database.migrate(t.Context(), migrationsThrough(t, math.MaxInt)); err != nil {
				t.Fatal(err)
			}
			var left string
			if err := database.Pool.QueryRow(t.Context(), `
				select concat_ws(' ', to_regclass('public.ask_followers'), to_regclass('public.going_events'), (
					select string_agg(attrelid::regclass || '.' || attname, ' ') from pg_attribute
					where not attisdropped and (attrelid = 'public.asks'::regclass and attname in ('answer', 'resolution')
						or attrelid = 'public.going_requests'::regclass and attname in ('words', 'created_at', 'ends_at', 'card_person'))))`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left != "" {
				t.Errorf("the migrations left %s, want none of the copies", left)
			}
		})
	}
}
