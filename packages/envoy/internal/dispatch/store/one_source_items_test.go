package store

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const itemsFactsCorrected, itemsAnswerActCorrected, itemsFollowGraph, itemsCompared = 20270101000000, 20270101000020, 20270101000100, 20270101000200

const (
	factsAnsweredAsk = "90000000-0000-4000-8000-000000000005"
	factsFirstAct    = `{"session": "s1"}`
	factsSecondAct   = `{"session": "s2"}`
)

func answerFactSQL(ask, kind, value string, event int, asserted bool) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
		('ask', '` + ask + `', '` + kind + `', 'value', '` + value + `', timestamptz '` + factsAskedAt + `' + interval '` + strconv.Itoa(event) + ` minutes',
		 '{"kind":"user","id":"answerer ` + strconv.Itoa(event) + `"}', ` + strconv.Itoa(event) + `, ` + strconv.FormatBool(asserted) + `);`
}

func answeredRowSQL(ask, answer string) string {
	return `update asks set state = 'answered', answer = '` + answer + `' where id = '` + ask + `';`
}

func actsOf(t *testing.T, database *Store, ask string) string {
	t.Helper()
	var acts string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(format('%s %s of event %s, minute %s, by %s', case when asserted then 'states' else 'ends' end, to_id::jsonb,
			source_event, extract(minute from at - $2)::int, who ->> 'id'), '; ' order by seq), '')
		from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'answer_act'`, ask, factsAskedAt).Scan(&acts); err != nil {
		t.Fatal(err)
	}
	return acts
}

type stoppedMigration struct{ name, write, want string }

func migrationText(t *testing.T, version int) string {
	t.Helper()
	set, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(set, func(migration pgmigrate.Migration) bool { return migration.Version == version })
	if at < 0 {
		t.Fatalf("no embedded migration carries version %d", version)
	}
	return set[at].SQL
}

func requireStops(t *testing.T, database *Store, version int, cases []stoppedMigration) {
	t.Helper()
	text := migrationText(t, version)
	migrating := connectForTest(t, t.Context(), database)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			tx, err := migrating.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), test.write); err != nil {
				t.Fatalf("write the rows: %v", err)
			}
			_, err = tx.Exec(t.Context(), text)
			switch {
			case test.want == "" && err != nil:
				t.Errorf("the migration stopped: %v", err)
			case test.want != "" && (err == nil || !strings.HasPrefix(err.Error(), "ERROR: items_follow_graph: "+test.want+" (SQLSTATE ")):
				t.Errorf("the migration answered %v, want it to stop and say %q alone", err, test.want)
			}
		})
	}
}

func TestOneSourceFactsStopTheMigrationAtAFactThatTheReleaseBeforeWrites(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, itemsFactsCorrected))
	seedCommandBar(t, database)
	seedItems(t, database)
	copyOfMessages := func(done string) string {
		return `drop table if exists moved_posts_copy; create table moved_posts_copy (done boolean not null); insert into moved_posts_copy values (` + done + `)`
	}
	author := func(table, id, kind string, size int) string {
		return `update ` + table + ` set author = jsonb_build_object('kind', '` + kind + `', 'id', repeat('é', ` + strconv.Itoa(size/2) + `) || repeat('s', ` + strconv.Itoa(size%2) + `)) where id = '` + id + `'`
	}
	follower := func(size int) string {
		return `insert into ask_followers (ask_id, session_id) values ('` + factsAsk + `', repeat('s', ` + strconv.Itoa(size) + `))`
	}
	misspelled := func(count int, ids ...string) string {
		return fmt.Sprintf("nodes in another spelling than their rows: %d, the first by kind and id: %s", count, strings.Join(ids, ", "))
	}
	const manyNodes = "82000000-0000-4000-8000-00000000000"
	capital := strings.ToUpper("8000000a-0000-4000-8000-000000000001")
	plain := strings.ReplaceAll(factsNewAsk, "-", "")
	var firstNodes []string
	for n := 1; n <= 20; n++ {
		firstNodes = append(firstNodes, fmt.Sprintf("comment {%s%02d}", manyNodes[:len(manyNodes)-1], n))
	}
	address := func(size int) string {
		return `update artifacts set slug = repeat('a', ` + strconv.Itoa(size-len("BAR-1/")) + `) where id = '` + factsDocument + `'`
	}
	withoutNode := func(count int, ids ...string) string {
		return fmt.Sprintf("comments without a node: %d, the first by id: %s. Run the release before this one until it has written them", count, strings.Join(ids, ", "))
	}
	const manyComments = "81000000-0000-4000-8000-"
	var firstTwenty []string
	for n := 1; n <= 20; n++ {
		firstTwenty = append(firstTwenty, fmt.Sprintf("%s%012d", manyComments, n))
	}
	const notCopied = `the copy of the messages has not ended. Run the release before this one until it has`
	requireStops(t, database, itemsFactsCorrected, []stoppedMigration{
		{"a database without the copy of the messages", `drop table if exists moved_posts_copy`, ``},
		{"a copy of the messages that has ended", copyOfMessages("true"), ``},
		{"a copy of the messages that has not ended", copyOfMessages("false"), notCopied},
		{"a copy of the messages that has not begun", copyOfMessages("true") + `; delete from moved_posts_copy`, notCopied},
		{"a node of each kind in another spelling", itemNodeSQL("message", capital) + itemNodeSQL("comment", capital) + itemNodeSQL("ask", plain),
			misspelled(3, "ask "+plain, "comment "+capital, "message "+capital)},
		{"more nodes in another spelling than the message names", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'comment', '{` + manyNodes[:len(manyNodes)-1] + `' || lpad(n::text, 2, '0') || '}', 'comment', 'project', 'live', now(), '{}', 0 from generate_series(21, 1, -1) n`,
			misspelled(21, firstNodes...)},
		{"a node of a comment under a word, and one of another kind in capital letters", itemNodeSQL("comment", "word") + itemNodeSQL("issue", capital), ``},
		{"follows of questions under words", linkSQL("ask", "word", "followed_by", "session", "s1") + linkSQL("ask", "word", "followed_by", "session", "s2") + linkSQL("ask", "another", "followed_by", "session", "s1"),
			`followed questions whose id is no uuid: 2, the first by id: another, word`},
		{"a mention under a word", linkSQL("ask", "word", "mentions", "session", "s1"), ``},
		{"two comments without a node", `update comments set node_kind = null, node_address = null where id in ('` + factsComment + `', '` + factsDirectPost + `'); delete from graph_nodes where kind = 'comment' and id in ('` + factsComment + `', '` + factsDirectPost + `')`,
			withoutNode(2, factsComment, factsDirectPost)},
		{"more comments without a node than the message names", `insert into comments (id, artifact_id, body, author, created_at)
			select ('` + manyComments + `' || lpad(n::text, 12, '0'))::uuid, '` + factsDocument + `', 'b', ` + authorAndTimeGiven + ` from generate_series(21, 1, -1) n`,
			withoutNode(21, firstTwenty...)},
		{"the longest address of a document", address(512), ``},
		{"a document with a longer address", address(513), `document ` + factsDocument + ` has an address of 513 bytes`},
		{"the longest session ids", author("comments", factsComment, "session", 1024) + `;` + author("asks", factsAsk, "session", 1024) + `;` + follower(1024), ``},
		{"a comment of a session with a longer id", author("comments", factsComment, "session", 1025), `comment ` + factsComment + ` has an author whose session id has 1025 bytes`},
		{"a question of a session with a longer id", author("asks", factsAsk, "session", 1025), `question ` + factsAsk + ` has an author whose session id has 1025 bytes`},
		{"a follower with a longer id", follower(1025), `question ` + factsAsk + ` has a follower whose session id has 1025 bytes`},
		{"a person with a longer id", author("comments", factsComment, "user", 1025) + `;` + author("asks", factsAsk, "user", 1025), ``},
		{"two addresses that are too long", address(513) + `;` + follower(1025),
			`document ` + factsDocument + ` has an address of 513 bytes; question ` + factsAsk + ` has a follower whose session id has 1025 bytes`},
	})
}

// An operator goes on with the upgrade once the guide's query answers 0.
func TestOneSourceFactsAreReadyWhereTheGuidesQueryAnswersZero(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "running-dispatch.md"))
	if err != nil {
		t.Fatal(err)
	}
	queries := regexp.MustCompile("```sql\n([^`]*\\bmoved_posts_copy\\b[^`]*)```").FindAllSubmatch(guide, -1)
	if len(queries) != 1 {
		t.Fatalf("the guide holds %d queries of moved_posts_copy, want 1", len(queries))
	}
	database := openMigratedTestStore(t, migrationBefore(t, itemsFactsCorrected))
	seedCommandBar(t, database)
	seedItems(t, database)
	migrating, migration := connectForTest(t, t.Context(), database), migrationText(t, itemsFactsCorrected)
	const copied = `update moved_posts_copy set done = true;`
	withoutNode := func(comment string) string {
		return `update comments set node_kind = null, node_address = null where id = '` + comment + `'; delete from graph_nodes where kind = 'comment' and id = '` + comment + `';`
	}
	for _, test := range []struct {
		name, write string
		unfinished  int
	}{
		{"all is done", copied, 0},
		{"the copy of the messages has not ended", `update moved_posts_copy set done = false`, 1},
		{"the copy of the messages has not begun", `delete from moved_posts_copy`, 1},
		{"two comments have no node", copied + withoutNode(factsComment) + withoutNode(factsDirectPost), 2},
		{"a deleted comment has no node", copied + withoutNode(factsComment) + `update comments set deleted_at = now() where id = '` + factsComment + `'`, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := migrating.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := tx.Exec(t.Context(), test.write); err != nil {
				t.Fatalf("write the rows: %v", err)
			}
			var unfinished int
			if err := tx.QueryRow(t.Context(), string(queries[0][1])).Scan(&unfinished); err != nil {
				t.Fatalf("run the guide's query: %v", err)
			}
			if unfinished != test.unfinished {
				t.Errorf("the guide's query answers %d, want %d", unfinished, test.unfinished)
			}
			if _, err := tx.Exec(t.Context(), migration); (err == nil) != (test.unfinished == 0) {
				t.Errorf("the guide's query answers %d, and the migration %v", unfinished, err)
			}
		})
	}
}

func TestOneSourceFactsCorrectWhoActedForTheAnswerer(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, itemsFactsCorrected))
	seedCommandBar(t, database)
	seedItems(t, database)
	first := func(ask string) string { return answerFactSQL(ask, "answered_at", "one", 1, true) }
	second := func(ask string) string { return answerFactSQL(ask, "answered_at", "two", 3, true) }
	acted := func(ask string) string { return first(ask) + answerFactSQL(ask, "answer_act", factsFirstAct, 1, true) }
	reopened := func(ask string) string { return acted(ask) + answerFactSQL(ask, "answered_at", "one", 2, false) }
	const firstStated, secondStated = `states ` + factsFirstAct + ` of event 1, minute 1, by answerer 1`, `states ` + factsSecondAct + ` of event 3, minute 3, by answerer 3`
	const firstEnded = `ends ` + factsFirstAct + ` of event 3, minute 3, by answerer 3`
	tests := []struct {
		name, answer string
		facts        func(ask string) string
		want         string
	}{
		{"an act that the graph lacks", `{"act":` + factsFirstAct + `}`, first, firstStated},
		{"another act after a reopening", `{"act":` + factsSecondAct + `}`, func(ask string) string { return reopened(ask) + second(ask) }, firstStated + `; ` + secondStated},
		{"no act after a reopening", `{}`, func(ask string) string { return reopened(ask) + second(ask) }, firstStated + `; ` + firstEnded},
		{"another act of a changed answer", `{"act":` + factsSecondAct + `}`, func(ask string) string { return acted(ask) + second(ask) }, firstStated + `; ` + secondStated},
		{"no act of a changed answer", `{}`, func(ask string) string { return acted(ask) + second(ask) }, firstStated + `; ` + firstEnded},
		{"an open question with the act of its earlier answer", ``, reopened, firstStated + `; ends ` + factsFirstAct + ` of event 2, minute 2, by answerer 2`},
		{"an act that the graph has in another spelling", `{"act":{"session_proven":true,"session":"s1"}}`, func(ask string) string {
			return first(ask) + answerFactSQL(ask, "answer_act", `{"session":"s1","session_proven":true}`, 1, true)
		}, `states {"session": "s1", "session_proven": true} of event 1, minute 1, by answerer 1`},
		{"an act that is null", `{"act":null}`, first, ``},
		{"an act that has ended", `{}`, func(ask string) string {
			return acted(ask) + second(ask) + answerFactSQL(ask, "answer_act", factsFirstAct, 3, false)
		}, firstStated + `; ` + firstEnded},
	}
	ask := func(number int) string { return "90000000-0000-4000-9000-00000000000" + strconv.Itoa(number) }
	for number, test := range tests {
		id := ask(number)
		answered := askRowSQL(id, authorAndTimeGiven)
		if test.answer != "" {
			answered += answeredRowSQL(id, test.answer)
		}
		execFixture(t, t.Context(), database, test.name, itemNodeSQL("ask", id)+statedDocumentSQL("ask", id, "owned_by")+answered+test.facts(id))
	}
	if err := database.migrate(t.Context(), migrationsThrough(t, itemsFollowGraph)); err != nil {
		t.Fatal(err)
	}
	for number, test := range tests {
		if acts := actsOf(t, database, ask(number)); acts != test.want {
			t.Errorf("%s: the graph has\n%s\nwant\n%s", test.name, acts, test.want)
		}
	}
}

func seedUnstatedAct(t *testing.T, database *Store) {
	t.Helper()
	seedCommandBar(t, database)
	seedItems(t, database)
	execFixture(t, t.Context(), database, "answer a question whose act the graph lacks",
		answeredRowSQL(factsAsk, `{"act":`+factsFirstAct+`}`)+answerFactSQL(factsAsk, "answered_at", "one", 1, true))
}

const secondAnswerActs = `states ` + factsSecondAct + ` of event 3, minute 3, by answerer 3`

func secondAnswerSQL() string {
	return answeredRowSQL(factsAsk, `{"act":`+factsSecondAct+`}`) +
		answerFactSQL(factsAsk, "answered_at", "two", 3, true) + answerFactSQL(factsAsk, "answer_act", factsSecondAct, 3, true)
}

// TestOneSourceFactsLetAnAnswerBesideTheCorrectionStand has an answer without an act too: a server that read the
// facts before the correction ends no act that the correction states.
func TestOneSourceFactsLetAnAnswerBesideTheCorrectionStand(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, last, refusal, want string }{
		{"written before the correction", ``, "could not obtain lock on row", secondAnswerActs},
		{"only read before the correction", answeredRowSQL(factsAsk, `{}`) + answerFactSQL(factsAsk, "answered_at", "two", 3, true), "items_follow_graph: a save holds ", ``},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, migrationBefore(t, itemsAnswerActCorrected))
			seedUnstatedAct(t, database)
			answering, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = answering.Rollback(context.WithoutCancel(t.Context())) }()
			if test.last != "" {
				err = LockOwners(t.Context(), answering, IssueOwner("BAR-1"))
			} else {
				_, err = answering.Exec(t.Context(), secondAnswerSQL())
			}
			if err != nil {
				t.Fatal(err)
			}
			database.locking.RetryBudget = time.Millisecond
			err = database.migrate(t.Context(), migrationsThrough(t, itemsAnswerActCorrected))
			if state := ReadSQLState(err); !state.Is(pgerrcode.LockNotAvailable) || !strings.HasPrefix(state.PgError().Message, test.refusal) {
				t.Fatalf("beside an open answer the correction ends with %v, want it refused at once with %s: %s", err, pgerrcode.LockNotAvailable, test.refusal)
			}
			var applied bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from schema_migrations where version = $1)`, itemsAnswerActCorrected).Scan(&applied); err != nil {
				t.Fatal(err)
			}
			if acts := actsOf(t, database, factsAsk); applied || acts != "" {
				t.Errorf("the refused correction left its version behind: %t, and these facts: %q", applied, acts)
			}

			pausing := &actsWhileTheRunnerPauses{Clock: clock.Real(), act: func() {
				if _, err := answering.Exec(t.Context(), test.last); err != nil {
					t.Error(err)
				}
				if err := answering.Commit(t.Context()); err != nil {
					t.Error(err)
				}
			}}
			database.locking.RetryBudget, database.locking.Clock = 0, pausing
			if err := database.migrate(t.Context(), migrationsThrough(t, itemsAnswerActCorrected)); err != nil {
				t.Fatal(err)
			}
			if pausing.pauses != 1 {
				t.Errorf("the runner paused %d times, want once, until the answer was stored", pausing.pauses)
			}
			if acts := actsOf(t, database, factsAsk); acts != test.want {
				t.Errorf("the graph has\n%s\nwant\n%s", acts, test.want)
			}
		})
	}
}

// TestOneSourceFactsLetAnAnswerBeforeTheLockStand stops the correction at the first act that it writes, where a
// cold disk keeps it for seconds. A save takes its locks beside it there.
func TestOneSourceFactsLetAnAnswerBeforeTheLockStand(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, before, beside string
		pauses               int
		want                 string
	}{
		{"with an act, written beside the correction", ``, secondAnswerSQL(), 0, `states ` + factsFirstAct + ` of event 1, minute 1, by answerer 1; ` + secondAnswerActs},
		{"with an act, whose facts are older than the correction's", secondAnswerSQL(), ``, 1, secondAnswerActs},
		{"without an act, by a server that read none to end", ``, answeredRowSQL(factsAsk, `{}`) + answerFactSQL(factsAsk, "answered_at", "two", 3, true), 1, ``},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, migrationBefore(t, itemsAnswerActCorrected))
			seedUnstatedAct(t, database)
			execScript(t, t.Context(), database, "stop the correction at its first act", `
				create function wait_beside_the_act() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(1); return null; end $$;
				create trigger wait_beside_the_act after insert on graph_tuples for each row
					when (new.kind = 'answer_act' and new.source_event = 1) execute function wait_beside_the_act()`)
			begin := func() pgx.Tx {
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
				return tx
			}
			holding, answering := begin(), begin()
			var backend int32
			if err := holding.QueryRow(t.Context(), `select pg_backend_pid() from pg_advisory_xact_lock(1)`).Scan(&backend); err != nil {
				t.Fatal(err)
			}
			if _, err := answering.Exec(t.Context(), test.before); err != nil {
				t.Fatal(err)
			}
			pausing := &actsWhileTheRunnerPauses{Clock: clock.Real(), act: func() {}}
			database.locking.Clock = pausing
			corrected := make(chan error, 1)
			go func() {
				corrected <- database.migrate(context.WithoutCancel(t.Context()), migrationsThrough(t, itemsAnswerActCorrected))
			}()
			testwait.Until(t, "the correction to write its first act", func() (struct{}, bool) {
				select {
				case err := <-corrected:
					t.Fatalf("the correction ended before its first act: %v", err)
				default:
				}
				var waiting bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, backend).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return struct{}{}, waiting
			})

			if held, err := TryLockOwners(t.Context(), answering, IssueOwner("BAR-1")); err != nil || len(held) != 1 {
				t.Errorf("beside the correction a save gets the locks %v and %v, want that of the question's issue", held, err)
			}
			if _, err := answering.Exec(t.Context(), `set local lock_timeout = '1ms'; `+test.beside+` select from asks where id = '`+factsAsk+`' for no key update`); err != nil {
				t.Errorf("beside the correction a save of the question ends with %v", err)
			}
			if err := answering.Commit(t.Context()); err != nil {
				t.Error(err)
			}
			if err := holding.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-corrected; err != nil {
				t.Fatal(err)
			}
			if pausing.pauses != test.pauses {
				t.Errorf("the runner paused %d times, want %d", pausing.pauses, test.pauses)
			}
			if acts := actsOf(t, database, factsAsk); acts != test.want {
				t.Errorf("the graph has\n%s\nwant\n%s", acts, test.want)
			}
		})
	}
}

func linkSQL(fromKind, fromID, kind, toKind, toID string) string {
	return `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('` + fromKind + `', '` + fromID + `', '` + kind + `', '` + toKind + `', '` + toID + `', '` + factsAskedAt + `', '{}', 0);`
}

func TestOneSourceFactsNameAPostAsItsRowDoes(t *testing.T) {
	t.Parallel()
	const capital, plain, message = "80000000-0000-4000-8000-00000000000C", "a000000000004000800000000000000d", "b0000000-0000-4000-8000-00000000000a"
	stored := func(id string) string {
		if id == plain {
			return "a0000000-0000-4000-8000-00000000000d"
		}
		return strings.ToLower(id)
	}
	database := openMigratedTestStore(t, migrationBefore(t, itemsFactsCorrected))
	seedCommandBar(t, database)
	seedItems(t, database)
	links := []string{
		linkSQL("ask", plain, "followed_by", "session", "s2"),
		linkSQL("ask", plain, "part_of", "artifact", "BAR-1/a"),
		linkSQL("comment", capital, "part_of", "ask", plain),
		linkSQL("requirement", "R-1", "part_of", "message", strings.ToUpper(message)),
	}
	mentions := []string{
		linkSQL("message", message, "mentions", "comment", capital),
		linkSQL("message", message, "mentions", "ask", strings.ToUpper(stored(plain))),
		linkSQL("message", message, "mentions", "message", strings.ToUpper(message)),
	}
	execFixture(t, t.Context(), database, "write the posts as an older server spells them",
		itemNodeSQL("comment", stored(capital))+statedDocumentSQL("comment", stored(capital), "owned_by")+commentRowSQL(stored(capital), authorAndTimeGiven)+
			itemNodeSQL("ask", stored(plain))+statedDocumentSQL("ask", stored(plain), "anchored_to")+
			`insert into asks (id, node_kind, node_address, issue_key, question, block_id, block_artifact_id, author, created_at) values ('`+stored(plain)+`', 'ask', '`+stored(plain)+`', 'BAR-1', 'q', 'q9', '`+factsDocument+`', `+authorAndTimeGiven+`);`+
			strings.Join(links, "")+strings.Join(mentions, ""))
	linksOf := func(where string) string {
		t.Helper()
		var found string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(concat_ws(' ', from_kind, from_id, kind, to_kind, to_id), E'\n' order by seq), '') from graph_tuples where `+where).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	const named, mentioned = `kind in ('followed_by', 'part_of') and from_id not like '90000000-%'`, `kind = 'mentions' and to_kind <> 'artifact'`
	before := linksOf(mentioned)
	if count := strings.Count(before, "\n") + 1; count != len(mentions) {
		t.Fatalf("the texts mention %d posts, want %d:\n%s", count, len(mentions), before)
	}
	if err := database.migrate(t.Context(), migrationsThrough(t, itemsFollowGraph)); err != nil {
		t.Fatal(err)
	}
	if after := linksOf(mentioned); after != before {
		t.Errorf("the mentions of the texts are\n%s\nwant\n%s", after, before)
	}
	want := strings.Join([]string{
		"ask " + stored(plain) + " followed_by session s2",
		"ask " + stored(plain) + " part_of artifact BAR-1/a",
		"comment " + stored(capital) + " part_of ask " + stored(plain),
		"requirement R-1 part_of message " + message,
	}, "\n")
	if got := linksOf(named); got != want {
		t.Errorf("the links of the posts are\n%s\nwant\n%s", got, want)
	}
}

const factsResolvedAsk = "90000000-0000-4000-8000-000000000006"

func seedAnswers(t *testing.T, database *Store) {
	t.Helper()
	ask := func(id, state string) string {
		return itemNodeSQL("ask", id) + statedDocumentSQL("ask", id, "owned_by") + askRowSQL(id, authorAndTimeGiven) + answerFactSQL(id, "answer_state", state, 1, true)
	}
	execFixture(t, t.Context(), database, "seed the answers", ask(factsAnsweredAsk, "answered")+
		answerFactSQL(factsAnsweredAsk, "answer", "yes", 1, true)+answerFactSQL(factsAnsweredAsk, "selected", `["a"]`, 1, true)+
		answerFactSQL(factsAnsweredAsk, "answered_at", "2026-12-01T10:01:00.123456789Z", 1, true)+answerFactSQL(factsAnsweredAsk, "answer_act", factsFirstAct, 1, true)+
		linkSQL("ask", factsAnsweredAsk, "answered_by", "person", "alice@example.com")+
		answeredRowSQL(factsAnsweredAsk, `{"user":"\u2003Alice@Example.com ","selected":["a"],"text":"yes","at":"2026-12-01T10:01:00.123456789Z","act":`+factsFirstAct+`}`)+
		linkSQL("ask", factsAnsweredAsk, "followed_by", "session", "reader")+`
		insert into ask_followers (ask_id, session_id, since, node_kind, node_address) values
			('`+factsAnsweredAsk+`', 'reader', '`+factsAskedAt+`', 'ask', '`+factsAnsweredAsk+`');`+
		ask(factsResolvedAsk, "resolved")+answerFactSQL(factsResolvedAsk, "resolution", `{"kind":"withdrawn","at":"2026-12-01T10:01:00.123456789Z"}`, 1, true)+`
		update asks set state = 'resolved', resolution = '{"at":"2026-12-01T10:01:00.123456789Z","kind":"withdrawn"}' where id = '`+factsResolvedAsk+`'`)
}

func TestOneSourceFactsStopTheMigrationAtAnItemThatDiffers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedCommandBar(t, database)
	seedItems(t, database)
	seedAnswers(t, database)
	const comment, ask, answered, resolved = ` where id = '` + factsComment + `'`, ` where id = '` + factsAsk + `'`, ` where id = '` + factsAnsweredAsk + `'`, ` where id = '` + factsResolvedAsk + `'`
	const commentDiffers, askDiffers = `comment ` + factsComment + ` differs from the graph: `, `question ` + factsAsk + ` differs from the graph: `
	const otherwise, follower = `question ` + factsAnsweredAsk + ` is answered otherwise in the graph: `, `follower reader of question ` + factsAnsweredAsk
	otherDocument := func(id string) string {
		return ` set anchor = jsonb_set(anchor, '{artifact_id}', '"` + id + `"')`
	}
	answer := func(change string) string { return `update asks set answer = answer ` + change + answered }
	requireStops(t, database, itemsCompared, []stoppedMigration{
		{"every row equal to the graph", `select 1`, ``},
		{"a comment without a node", `update comments set node_kind = null, node_address = null` + comment + `; delete from graph_nodes` + comment,
			`comment ` + factsComment + ` has no node`},
		{"another author of a comment", `update comments set author = '{}'` + comment, commentDiffers + `author`},
		{"another time of a comment", `update comments set created_at = now()` + comment, commentDiffers + `created_at`},
		{"another document of a comment", `update comments set artifact_id = '` + factsOtherDocument + `' where id = '` + factsDocumentComment + `'`,
			`comment ` + factsDocumentComment + ` differs from the graph: artifact_id`},
		{"another quoted document of a comment", `update comments` + otherDocument(factsOtherDocument) + comment, commentDiffers + `anchor`},
		{"everything of a comment", `update comments set author = '{}', created_at = now(), artifact_id = '` + factsDocument + `', issue_key = null, anchor = null` + comment,
			commentDiffers + `author, created_at, artifact_id, anchor`},
		{"a comment that names no node", `update comments set node_kind = null, node_address = null` + comment, commentDiffers + `node_kind, node_address`},
		{"a comment that names the node of another one", `update comments set node_address = '` + factsDirectPost + `'` + comment, commentDiffers + `node_address`},
		{"a question without a node", `update asks set node_kind = null, node_address = null` + ask + `; delete from graph_nodes` + ask,
			`question ` + factsAsk + ` has no node`},
		{"another author of a question", `update asks set author = '{}'` + ask, askDiffers + `author`},
		{"another time of a question", `update asks set created_at = now()` + ask, askDiffers + `created_at`},
		{"another state of a question", `update asks set state = 'resolved', resolution = '{}'` + ask, askDiffers + `state; question ` + factsAsk + ` is answered otherwise in the graph: resolution`},
		{"another document of a question", `update asks set artifact_id = '` + factsOtherDocument + `' where id = '` + factsBlockAsk + `'`, `question ` + factsBlockAsk + ` differs from the graph: artifact_id`},
		{"another document of the block of a question", `update asks set block_artifact_id = '` + factsDocument + `' where id = '` + factsQuotingBlockAsk + `'`,
			`question ` + factsQuotingBlockAsk + ` differs from the graph: block_artifact_id`},
		{"another quoted document of a question", `update asks` + otherDocument(factsOtherDocument) + ask, askDiffers + `anchor`},
		{"a quoted document that is no id", `update asks` + otherDocument("elsewhere") + ` where id = '` + factsQuotingBlockAsk + `'`,
			`question ` + factsQuotingBlockAsk + ` differs from the graph: anchor`},
		{"a quoted document that is no id, where the graph states none", `update asks` + otherDocument("elsewhere") + ` where id = '` + factsQuotingBlockAsk + `'; ` +
			documentFactSQL("ask", factsQuotingBlockAsk, "anchored_to", "BAR-1/a", false), `question ` + factsQuotingBlockAsk + ` differs from the graph: anchor`},
		{"no quoted document of a question in a block", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false), ``},
		{"another quoted document of a question in a block that quotes nothing", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false) +
			documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true), `question ` + factsBlockAsk + ` differs from the graph: anchor`},
		{"two quoted documents of a question in a block that quotes nothing", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/b", true),
			`question ` + factsBlockAsk + ` differs from the graph: anchor`},
		{"a missing quoted document of a question in a block that quotes nothing", documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/a", false) +
			documentFactSQL("ask", factsBlockAsk, "anchored_to", "BAR-1/gone", true), `question ` + factsBlockAsk + ` differs from the graph: anchor`},
		{"a follow of no question", linkSQL("ask", "word", "followed_by", "session", "reader"), ``},
		{"a question that names no node", `update asks set node_kind = null, node_address = null` + ask, askDiffers + `node_kind, node_address`},
		{"a question that names the node of another one", `update asks set node_address = '` + factsBlockAsk + `'` + ask, askDiffers + `node_address`},
		{"another person who answered", answer(`|| '{"user":"bob@example.com"}'`), otherwise + `user`},
		{"a login with a letter that the database lowers and the server does not", answer(`|| '{"user":"\u00c9LODIE@Example.com"}'`) +
			`; update graph_tuples set to_id = 'Élodie@example.com' where kind = 'answered_by'`, ``},
		{"another selected option", answer(`|| '{"selected":["b"]}'`), otherwise + `selected`},
		{"another text of an answer", answer(`|| '{"text":"no"}'`), otherwise + `text`},
		{"an answer without a text", answer(`- 'text'`), otherwise + `text`},
		{"a time of an answer that differs below a microsecond", answer(`|| '{"at":"2026-12-01T10:01:00.123456780Z"}'`), otherwise + `at`},
		{"another act", answer(`|| '{"act":` + factsSecondAct + `}'`), otherwise + `act`},
		{"an act that the row lacks", answer(`|| '{"act":null}'`), otherwise + `act`},
		{"everything of an answer", `update asks set answer = '{}'` + answered, otherwise + `user, selected, text, at, act`},
		{"no selected option in the graph and an empty list in the row", answer(`|| '{"selected":[]}'`) + `;` + answerFactSQL(factsAnsweredAsk, "selected", `null`, 2, true), ``},
		{"no selected option in the row and an empty list in the graph", answer(`- 'selected'`) + `;` + answerFactSQL(factsAnsweredAsk, "selected", `[]`, 2, true), ``},
		{"no act on both sides", answer(`|| '{"act":null}'`) + `;` + answerFactSQL(factsAnsweredAsk, "answer_act", factsFirstAct, 2, false), ``},
		{"another time of the state", answerFactSQL(factsAnsweredAsk, "answer_state", "answered", 9, true), ``},
		{"a time of a resolution that differs below a microsecond", `update asks set resolution = resolution || '{"at":"2026-12-01T10:01:00.123456780Z"}'` + resolved,
			`question ` + factsResolvedAsk + ` is answered otherwise in the graph: resolution`},
		{"a follower whom the graph lacks", `update graph_tuples set asserted = false where kind = 'followed_by'`, follower + ` is not in the graph`},
		{"a follower whom the table lacks", `delete from ask_followers`, follower + ` is in the graph alone`},
		{"another time of a follower", `update ask_followers set since = now()`, follower + ` differs from the graph: since`},
		{"a follower who is not marked", `update ask_followers set node_kind = null, node_address = null`, follower + ` has no node_kind`},
		{"two rows", `update comments set author = '{}'` + comment + `; delete from ask_followers`, commentDiffers + `author; ` + follower + ` is in the graph alone`},
	})
}

func TestOneSourceFactsMigrateStoredItems(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, itemsFactsCorrected)
	for _, test := range []struct{ name, write, want string }{
		{"every row equal to the graph", `select 1`, ``},
		{"an act that the graph lacks", `delete from graph_tuples where kind = 'answer_act'`, ``},
		{"a follower whom the table lacks", `delete from ask_followers`, `follower reader of question ` + factsAnsweredAsk + ` is in the graph alone`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			seedCommandBar(t, database)
			seedItems(t, database)
			seedAnswers(t, database)
			execFixture(t, t.Context(), database, "change one side", test.write)
			if err := database.migrate(t.Context(), migrationsThrough(t, itemsFollowGraph)); err != nil {
				t.Fatalf("the correction and the guards: %v", err)
			}
			stored := itemsOf(t, database)
			err := database.migrate(t.Context(), migrationsThrough(t, itemsCompared))
			if after := itemsOf(t, database); after != stored {
				t.Errorf("the comparison left\n%s\nwant\n%s", after, stored)
			}
			requireCompared(t, err, "items_follow_graph", test.want)
		})
	}
}

func TestEachDownFileOfTheItemsForgetsItsMigration(t *testing.T) {
	t.Parallel()
	downFiles, err := fs.Glob(migrationFiles, "migrations/"+strconv.Itoa(itemsFactsCorrected/1000)+"*.down.sql")
	if err != nil || len(downFiles) != 7 {
		t.Fatalf("the down files of the seven migrations: %q, %v", downFiles, err)
	}
	slices.Reverse(downFiles)
	versionOf := func(file string) int {
		number, _, _ := strings.Cut(path.Base(file), "_")
		version, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	newest := versionOf(downFiles[0])
	database := openMigratedTestStore(t, newest)
	recorded := func(version int) (found bool) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from schema_migrations where version = $1)`, version).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, file := range downFiles {
		if !recorded(versionOf(file)) {
			t.Fatalf("the version of %s is not recorded before the file runs", file)
		}
		if err := runDownFile(t.Context(), connectForTest(t, t.Context(), database), path.Base(file), readMigrationText(t, path.Base(file))); err != nil {
			t.Fatalf("run %s: %v", file, err)
		}
		if recorded(versionOf(file)) {
			t.Errorf("%s leaves its version recorded, so the next upgrade skips the migration", file)
		}
	}
	if err := database.migrate(t.Context(), migrationsThrough(t, newest)); err != nil {
		t.Errorf("migrate again after the down files: %v", err)
	}
}

func TestOneSourceFactsOfItemsAreComparedBesideWrites(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, itemsFactsCorrected))
	seedCommandBar(t, database)
	seedItems(t, database)
	seedAnswers(t, database)
	if err := database.migrate(t.Context(), migrationsThrough(t, itemsFollowGraph)); err != nil {
		t.Fatal(err)
	}
	requireComparedBesideWrites(t, database, itemsCompared, "ask_followers",
		itemNodeSQL("comment", factsNewComment)+statedDocumentSQL("comment", factsNewComment, "owned_by")+commentRowSQL(factsNewComment, authorAndTimeGiven))
}
