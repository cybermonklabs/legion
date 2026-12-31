package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// messageBridgeForTest makes the comment of a message, and its attempts, in the message's own transaction and after its row,
// as the release does that stores every message as a comment beside servers of the release before.
const messageBridgeForTest = `
create function test_comment_of_message() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.comments (id, author, body, created_at, answers, reply_to, direct_session_id, broadcast_id, broadcast_position)
  select m.id, m.author, m.body, m.created_at, m.in_reply_to, m.in_reply_to, substring(m.target from 9), m.broadcast_id, m.broadcast_position
  from public.messages m where m.id = new.id;
  return null;
end $$;
create trigger test_comment_of_message after insert on messages for each row execute function test_comment_of_message();
create function test_attempt_of_message() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
    select m.id, m.target, new.attempt, new.delivery, new.session_id, new.state, new.error from public.messages m where m.id = new.message_id;
  else
    update public.comment_deliveries c set state = new.state, error = new.error where c.comment_id = new.message_id and c.attempt = new.attempt;
  end if;
  return null;
end $$;
create trigger test_attempt_of_message after insert or update on message_deliveries for each row execute function test_attempt_of_message();`

const copyMessagesForTest = `
insert into comments (id, author, body, created_at, answers, reply_to, direct_session_id, broadcast_id, broadcast_position)
select m.id, m.author, m.body, m.created_at, m.in_reply_to, m.in_reply_to, substring(m.target from 9), m.broadcast_id, m.broadcast_position
from messages m where m.id = $1::uuid`

// storeWithoutKeys writes as the release before the direct posts did, whose rows have no key but the defaults of the columns.
func storeWithoutKeys(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		written, err := tx.Exec(t.Context(), statement, args...)
		if err == nil && written.RowsAffected() == 0 {
			return fmt.Errorf("no row")
		}
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func writerFactsIn(t *testing.T, database *Store, table, id string) (facts string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object('project', writer_project, 'person', writer_person, 'recorded', writer_recorded,
		'decides', writer_decides, 'known', writer_project_known, 'origin', writer_origin, 'recipient', recipient_project, 'decided', recipient_decided)::text
		from `+table+` where id = $1::uuid`, id).Scan(&facts); err != nil {
		t.Fatalf("read what %s %s says about its writer: %v", table, id, err)
	}
	return facts
}

func requireMessagesKeys(t *testing.T, database *Store, when, id string) {
	t.Helper()
	for _, held := range []struct{ what, comment, message string }{
		{"keys", keysHeldIn(t, database, "comments", "id = $1::uuid", id), keysHeldIn(t, database, "messages", "id = $1::uuid", id)},
		{"facts", writerFactsIn(t, database, "comments", id), writerFactsIn(t, database, "messages", id)},
	} {
		if held.comment != held.message {
			t.Errorf("%s: the comment has the %s\n%s\nwant its message's\n%s", when, held.what, held.comment, held.message)
		}
	}
}

// onAProjectsToken writes as carol on a credential of one project. Her name alone does not say so, so a server that makes
// the comment later cannot know it.
var onAProjectsToken = &Viewer{Person: "carol", HeldTo: directPublic, Sees: publicProjectAlone}

func messageToUnplaced(t *testing.T, request *Pool) string {
	t.Helper()
	return agentPost{author: carolWrites, session: agentUnplaced, body: "Words."}.storeAs(t, request, onAProjectsToken, "messages")
}

// TestACommentMadeFromAMessageKeepsWhatTheMessageKnows: the stamp of a direct post reads the message with its own id, which
// stands there and is visible in each way in which Dispatch makes a comment from one. A post without a message has a writer of
// its own.
func TestACommentMadeFromAMessageKeepsWhatTheMessageKnows(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	stored := messageToUnplaced(t, request)
	changeRow(t, database, copyMessagesForTest, stored)
	requireMessagesKeys(t, database, "a copy of a message that was stored long before", stored)

	changeRow(t, database, messageBridgeForTest)
	requireMessagesKeys(t, database, "a comment made in the message's transaction", messageToUnplaced(t, request))

	own := agentPost{author: carolWrites, session: agentUnplaced, body: "Words."}.storeAs(t, request, onAProjectsToken, "comments")
	if got, want := keysHeldIn(t, database, "comments", "id = $1::uuid", own), keysHeldIn(t, database, "messages", "id = $1::uuid", stored); got != want {
		t.Errorf("a post that never was a message has the keys %s, want those of its own writer %s", got, want)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})

	changeRow(t, database, `drop trigger test_comment_of_message on messages`)
	editStoredFunction(t, database, "control: the stamp reads no message", functionEdit{"public.comments_direct_row_security_stamp()", "where held.id = new.id and", "where false and"})
	blind := messageToUnplaced(t, request)
	changeRow(t, database, copyMessagesForTest, blind)
	if comment, message := keysHeldIn(t, database, "comments", "id = $1::uuid", blind), keysHeldIn(t, database, "messages", "id = $1::uuid", blind); comment == message {
		t.Errorf("without that read the copy has its message's keys all the same, %s: the messages of this test tell nothing", comment)
	}
}

func copyMovedPostWriters(t *testing.T, database *Store, wantCopied int64, wantDone bool) {
	t.Helper()
	copied, done, err := CopyMovedPostWriters(t.Context(), database.Pool)
	if err != nil || copied != wantCopied || done != wantDone {
		t.Fatalf("the pass wrote %d rows and is done %t (%v), want %d and %t", copied, done, err, wantCopied, wantDone)
	}
	var marked bool
	if err := database.Pool.QueryRow(t.Context(), `select done from moved_post_writers_copy`).Scan(&marked); err != nil || marked != wantDone {
		t.Fatalf("moved_post_writers_copy says done %t (%v), want %t", marked, err, wantDone)
	}
}

func recordMessagesCopied(t *testing.T, database *Store, done bool) {
	t.Helper()
	changeRow(t, database, `create table if not exists moved_posts_copy (singleton boolean primary key default true, done boolean not null)`)
	changeRow(t, database, `insert into moved_posts_copy (done) values ($1) on conflict (singleton) do update set done = excluded.done`, done)
}

// TestThePassBringsWhatMessagesKnowToTheCommentsFromBefore: comments that were made before their stamp read the message lack
// the facts, whatever the order of the pass and of the key fill's steps. done speaks for all of them, so it waits for the copy
// that makes the comments, and it goes back when a later release finds one more.
func TestThePassBringsWhatMessagesKnowToTheCommentsFromBefore(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `delete from key_fills`)
	copyMovedPostWriters(t, database, 0, false)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	requireDirectPostsStep(t, database, "without a direct post", true)

	early := messageToUnplaced(t, request)
	storeWithoutKeys(t, database, copyMessagesForTest, early)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, early),
		`{"project_key":null,"owner":null,"target_project_keys":[],"target_owner_required":false}`)
	if unfilled := countRowSecurityRows(t, database, "comments", RowSecurityClasses.unfilledRow("comments", "t")); unfilled != 1 {
		t.Errorf("the key fill counts %d unfinished comments, want the direct post in spite of its defaults", unfilled)
	}
	copyMovedPostWriters(t, database, 1, false)
	requireMessagesKeys(t, database, "after the pass", early)
	requireDirectPostsStep(t, database, "after the pass changed a comment", false)
	copyMovedPostWriters(t, database, 0, false)

	recordMessagesCopied(t, database, false)
	copyMovedPostWriters(t, database, 0, false)
	recordMessagesCopied(t, database, true)
	copyMovedPostWriters(t, database, 0, true)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	requireDirectPostsStep(t, database, "after the pass and the fill", true)

	late := messageToUnplaced(t, request)
	storeWithoutKeys(t, database, copyMessagesForTest, late)
	changeRow(t, database, `update comments set project_key = project_key where id = $1::uuid`, late)
	copyMovedPostWriters(t, database, 0, true)
	requireMessagesKeys(t, database, "a comment that any write reaches before the pass", late)
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

func requireDirectPostsStep(t *testing.T, database *Store, when string, done bool) {
	t.Helper()
	var ended bool
	if err := database.Pool.QueryRow(t.Context(), `select done_at is not null from key_fills where table_name = 'direct_posts'`).Scan(&ended); err != nil || ended != done {
		t.Errorf("%s the step direct_posts has ended %t (%v), want %t", when, ended, err, done)
	}
	if all, err := keyFillsLeft(t.Context(), database.Pool); err != nil || slices.ContainsFunc(all, func(left string) bool { return strings.Contains(left, "direct_posts") }) == done {
		t.Errorf("%s the key fill lacks %v (%v), want direct_posts among it %t", when, all, err, !done)
	}
}

// olderDirectPosts stores a broadcast, its copy to an agent of a private project, and rows that name them, as they stand
// where the messages became comments before comments had these keys.
func olderDirectPosts(t *testing.T, database *Store) (broadcast, copied string) {
	t.Helper()
	broadcast, copied = "d3000000-0000-4000-8000-000000000001", "d3000000-0000-4000-8000-000000000002"
	changeRow(t, database, `insert into broadcasts (id, author, body, delivery) values ($1::uuid, $2, 'For all.', 'btw')`, broadcast, carolWrites)
	storeWithoutKeys(t, database, `insert into comments (id, author, body, direct_session_id, broadcast_id, broadcast_position) values ($1::uuid, $2, 'For all.', $3, $4::uuid, 0)`,
		copied, carolWrites, agentOfPrivate, broadcast)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('comment.created', $1, jsonb_build_object('id', $2::text), false, 1)`, carolWrites, copied)
	storeWithoutKeys(t, database, `update events set subject_project = null, owner = 'person:carol', parties = '{person:carol}', target_project_keys = '{*}', copied_project_keys = '{}',
		copied_owner_required = false, target_owner_required = false, writer_decides = true, writer_origin = 'owner' where payload ->> 'id' = $1`, copied)
	changeRow(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery)
		values ('carol', 'older', 'digest', 'POST', '/api/v2/broadcasts', jsonb_build_object('broadcast_id', $1::text))`, broadcast)
	changeRow(t, database, `insert into going_requests (id, author, project, words, ends_at) values ('d3000000-0000-4000-8000-000000000003', $1, 'DIRPUB', 'words', now() + interval '1 hour')`, carolWrites)
	changeRow(t, database, `insert into going_request_posts (request_id, comment_id) values ('d3000000-0000-4000-8000-000000000003', $1::uuid)`, copied)
	return broadcast, copied
}

var namesDirectPost = []struct{ table, where string }{
	{"broadcasts", "id = 'd3000000-0000-4000-8000-000000000001'"},
	{"request_keys", "idempotency_key = 'older'"},
	{"going_request_posts", "comment_id = 'd3000000-0000-4000-8000-000000000002'"},
	{"going_requests", "id = 'd3000000-0000-4000-8000-000000000003'"},
}

// TestTheStepOfDirectPostsRepairsWhatLooksFinished: a broadcast, a kept answer and an event that were written while their
// comment had no project look finished, and each walk of the key fill passes by them. The controls leave one step out.
func TestTheStepOfDirectPostsRepairsWhatLooksFinished(t *testing.T) {
	t.Parallel()
	for _, without := range []string{"", directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep} {
		t.Run("without "+without, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, `insert into projects (key, name, default_assignee) values ('DIRPUB', 'direct public', 'alice'), ('DIRPRIV', 'direct private', 'alice')`)
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'DIRPRIV', true)`, agentOfPrivate)
			_, copied := olderDirectPosts(t, database)
			recordMessagesCopied(t, database, true)
			copyMovedPostWriters(t, database, 0, true)
			fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return without != "" && fill.progress == without })
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, copied), `{"project_key":"DIRPRIV"}`)
			lacks := map[string]string{directPostBroadcastsStep: "broadcasts", directPostRequestKeysStep: "request_keys"}[without]
			for _, row := range namesDirectPost {
				var targets []string
				if err := database.Pool.QueryRow(t.Context(), "select target_project_keys from "+row.table+" where "+row.where).Scan(&targets); err != nil {
					t.Fatal(err)
				}
				if held := slices.Contains(targets, directPrivate); held == (row.table == lacks) {
					t.Errorf("%s has the targets %v, want the private project there %t", row.table, targets, row.table != lacks)
				}
			}
			want := `{"subject_project":"DIRPRIV","target_project_keys":[]}`
			if without == directPostsStep {
				want = `{"subject_project":null,"target_project_keys":["*"]}`
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from events t where payload ->> 'id' = $1`, copied), want)
			if without != directPostsStep {
				requireDirectPostsStep(t, database, "with every step but "+without, without == "")
			}
		})
	}
}

// TestTheStepOfDirectPostsWaitsForThePassOnlyWhereADirectPostStands: without one there is nothing to wait for, so the fill of
// a new database ends by itself, also before the release that stores messages as comments.
func TestTheStepOfDirectPostsWaitsForThePassOnlyWhereADirectPostStands(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	requireDirectPostsStep(t, database, "after the migrations", false)
	fill := func() {
		t.Helper()
		if err := database.FillKeys(t.Context(), discardLog); err != nil {
			t.Fatal(err)
		}
	}
	fill()
	requireDirectPostsStep(t, database, "on an empty database", true)

	changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
	changeRow(t, database, `update key_fills set done_at = null where table_name = 'direct_posts'`)
	fill()
	requireDirectPostsStep(t, database, "beside a direct post and an open pass", false)

	recordMessagesCopied(t, database, true)
	copyMovedPostWriters(t, database, 0, true)
	fill()
	requireDirectPostsStep(t, database, "after the pass", true)
}

// TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished: an ended step passes by a direct post that is stored
// already. Where none is stored, and no other comment waits, the steps that have ended stay so and the fill goes on.
func TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished(t *testing.T) {
	t.Parallel()
	const before = 20261231090000
	for _, posts := range []bool{true, false} {
		t.Run(fmt.Sprintf("a direct post stands %t", posts), func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()`, RowSecurityClasses.stepsBeforeDirectPosts())
			changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) values ('session_titles', now(), now())`)
			changeRow(t, database, unpauseKeyFill)
			if posts {
				changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
			}
			migrateAbove(t, database, before, latestVersion)
			again := readNames(t, database.Pool, `select table_name from key_fills where done_at is null and started_at is not null order by table_name`)
			var want []string
			if posts {
				want = slices.DeleteFunc(RowSecurityClasses.stepsBeforeDirectPosts(), func(step string) bool { return strings.HasPrefix(step, directPostsStep) })
				slices.Sort(want)
			}
			if !slices.Equal(again, want) {
				t.Errorf("the steps %v begin again, want %v", again, want)
			}
			contentWant(t, database, `select paused::text from key_fill_control`, fmt.Sprint(posts))
			requireDirectPostsStep(t, database, "after the migration", false)
		})
	}
}

// TestAnErrorKeepsItsAuthorWhenItsMessageBecomesAComment: the text of an error is for who sees the project of whoever wrote
// it. An error whose author nobody knows is for readers of every project alone, so a copied attempt must not lose its own.
func TestAnErrorKeepsItsAuthorWhenItsMessageBecomesAComment(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	author := func(session string) string { return `{"kind":"session","id":"` + session + `"}` }
	send := func(attempts ...string) string {
		t.Helper()
		id := agentPost{author: carolWrites, session: agentOfPublic, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
		for index, session := range attempts {
			changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, $2, 'btw', 'direct-public', 'sent')`, id, index+1)
			changeRow(t, database, `update message_deliveries set state = 'failed', error = 'The words of ' || $3, error_author = $4 where message_id = $1::uuid and attempt = $2`,
				id, index+1, session, author(session))
		}
		return id
	}
	byPass := send(agentOfPrivate, agentOfPublic)
	changeRow(t, database, copyMessagesForTest, byPass)
	storeWithoutKeys(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, project_key, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties)
		select message_id, 'session:direct-public', attempt, delivery, session_id, state, error, 'DIRPUB', '{}', false, '{}', '{}', false, '{}' from message_deliveries where message_id = $1::uuid`, byPass)
	copyMovedPostWriters(t, database, 2, false)

	changeRow(t, database, messageBridgeForTest)
	byBridge := send(agentOfPrivate, agentOfPublic)

	outsider, insider := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, Viewer{Person: "dave", Open: true, Sees: everyDirectProject}
	for way, id := range map[string]string{"the pass": byPass, "the bridge": byBridge} {
		for _, row := range []struct {
			attempt int
			author  string
			viewer  Viewer
			reads   bool
		}{{1, agentOfPrivate, outsider, false}, {1, agentOfPrivate, insider, true}, {2, agentOfPublic, outsider, true}, {2, agentOfPublic, insider, true}} {
			var reads bool
			if err := request.QueryRow(WithViewer(t.Context(), row.viewer), `select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = $2)`,
				id, row.attempt).Scan(&reads); err != nil || reads != row.reads {
				t.Errorf("by %s: %s reads the attempt with the error of %s %t (%v), want %t", way, row.viewer.Person, row.author, reads, err, row.reads)
			}
			contentWant(t, database, fmt.Sprintf(`select error_author ->> 'id' from comment_deliveries where comment_id = '%s' and attempt = %d`, id, row.attempt), row.author)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comment_deliveries"})
}

// TestTheFillFindsTheAuthorOfAnErrorInTheMessagesEvent: an attempt from before error_author has its author in the event that
// was written about the message. The control reads the events of comments alone, and then nobody but a reader of every project
// reads an error of a public one.
func TestTheFillFindsTheAuthorOfAnErrorInTheMessagesEvent(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("events of comments alone %t", own), func(t *testing.T) {
			t.Parallel()
			database, _ := openDirectPostStore(t)
			id := agentPost{author: carolWrites, session: agentOfPublic, body: "Words."}.storeAs(t, database.Pool, nil, "comments")
			changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.delivery', '{"kind":"session","id":"direct-public"}',
				jsonb_build_object('message_id', $1::text, 'attempt', 1, 'target', 'session:direct-public', 'state', 'failed', 'error', 'No reason.'), false, 1)`, id)
			storeWithoutKeys(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state, error) values ($1::uuid, 'session:direct-public', 1, 'btw', 'failed', 'No reason.')`, id)
			receipt := errorReceipts["comment_deliveries"]
			if own {
				receipt.events = []string{"comment.delivery"}
			}
			fills := []keyFill{receipt.authorsIn("comment_deliveries"), {table: "comment_deliveries"}}
			if err := database.fillKeys(context.WithoutCancel(t.Context()), discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			want := `{"error_author":{"kind":"session","id":"direct-public"},"target_project_keys":["DIRPUB"]}`
			if own {
				want = `{"error_author":null,"target_project_keys":["*"]}`
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comment_deliveries t where comment_id = $1::uuid`, id), want)
		})
	}
}

// TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt: the file is written once, and the steps follow the registry.
func TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt(t *testing.T) {
	t.Parallel()
	sql := directPostMigration(t, "direct_posts_fill")
	for _, step := range RowSecurityClasses.stepsBeforeDirectPosts() {
		if !strings.HasPrefix(step, directPostsStep) && !strings.Contains(sql, QuoteLiteral(step)) {
			t.Errorf("%s takes keys from a comment, and the migration does not begin its step again", step)
		}
	}
}
