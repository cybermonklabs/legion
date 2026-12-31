package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// endStepsBeforeDirectPosts lets the last step of the direct posts run by itself.
func endStepsBeforeDirectPosts(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `update moved_post_writers_copy set done = true`)
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()
		on conflict (table_name) do update set started_at = coalesce(key_fills.started_at, now()), done_at = now()`, RowSecurityClasses.stepsBeforeDirectPosts())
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

const (
	olderBroadcast = "d3000000-0000-4000-8000-000000000001"
	olderPost      = "d3000000-0000-4000-8000-000000000002"
	olderRequest   = "d3000000-0000-4000-8000-000000000003"
)

// writeOlderDirectPosts writes a broadcast, its copy to an agent of a private project, and rows that name the two, through
// the stamps of the schema before the direct posts.
func writeOlderDirectPosts(t *testing.T, database *Store) {
	t.Helper()
	for _, row := range []struct {
		insert string
		args   []any
	}{
		{`insert into broadcasts (id, author, body, delivery) values ($1::uuid, $2, 'For all.', 'btw')`, []any{olderBroadcast, carolWrites}},
		{`insert into comments (id, author, body, direct_session_id, broadcast_id, broadcast_position) values ($1::uuid, $2, 'For all.', $3, $4::uuid, 0)`, []any{olderPost, carolWrites, agentOfPrivate, olderBroadcast}},
		{`insert into events (type, actor, payload, notify, seq) values
			('comment.created', $1, jsonb_build_object('id', $2::text), false, 1), ('comment.edited', $1, jsonb_build_object('id', $2::text), false, 2)`, []any{carolWrites, olderPost}},
		{`insert into request_keys (login, idempotency_key, request_digest, method, path, recovery) values
			('carol', 'broadcast', 'digest', 'POST', '/api/v2/broadcasts', jsonb_build_object('broadcast_id', $1::text)),
			('carol', 'post', 'digest', 'POST', '/api/v2/comments', jsonb_build_object('comment_id', $2::text))`, []any{olderBroadcast, olderPost}},
		{`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:direct-private', 1, 'btw', 'sent')`, []any{olderPost}},
		{`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('comment', $1::uuid, 'session:direct-private', 1, 'direct-private', 'older', 'direct', 'btw')`, []any{olderPost}},
		{`insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, 'older words', $2)`, []any{olderPost, carolWrites}},
		{`insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, $2, 'DIRPUB', 'words', now() + interval '1 hour')`, []any{olderRequest, carolWrites}},
		{`insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, []any{olderRequest, olderPost}},
		{`insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', '{"text":"made from the post"}')`, []any{olderRequest}},
	} {
		changeRow(t, database, row.insert, row.args...)
	}
}

var namesDirectPost = []struct{ name, table, where string }{
	{"the post", "comments", "id = '" + olderPost + "'"},
	{"its broadcast", "broadcasts", "id = '" + olderBroadcast + "'"},
	{"its event", "events", "type = 'comment.created' and payload ->> 'id' = '" + olderPost + "'"},
	{"the event of its edit", "events", "type = 'comment.edited' and payload ->> 'id' = '" + olderPost + "'"},
	{"its attempt", "comment_deliveries", "comment_id = '" + olderPost + "'"},
	{"its intent", "delivery_intents", "post_id = '" + olderPost + "'"},
	{"its older words", "post_body_history", "comment_id = '" + olderPost + "'"},
	{"the answer kept for the broadcast", "request_keys", "idempotency_key = 'broadcast'"},
	{"the answer kept for the post", "request_keys", "idempotency_key = 'post'"},
	{"the request's post", "going_request_posts", "request_id = '" + olderRequest + "'"},
	{"the request", "going_requests", "id = '" + olderRequest + "'"},
	{"the request's event", "going_events", "request_id = '" + olderRequest + "'"},
}

// TestTheFillRepairsTheDirectPostsFromBefore: the stamps of the release before give a direct post no keys, and its
// broadcast looks finished without the project of the agent. The fill had ended by then, or it had not begun. The controls
// leave out one step of the direct posts and name the rows that keep their gap: the last step waits for the other two.
func TestTheFillRepairsTheDirectPostsFromBefore(t *testing.T) {
	t.Parallel()
	const before = 20261231090000
	for _, state := range []struct {
		name  string
		ended bool
		lacks map[string][]string
	}{
		{"after the fill had ended", true, map[string][]string{
			directPostBroadcastsStep:  {"its event", "the event of its edit"},
			directPostRequestKeysStep: {"the answer kept for the broadcast", "its event", "the event of its edit"},
			directPostsStep:           {"its event", "the event of its edit"},
		}},
		{"before the fill had begun", false, map[string][]string{
			directPostBroadcastsStep:  {"its broadcast", "the answer kept for the broadcast"},
			directPostRequestKeysStep: {"the answer kept for the broadcast"},
		}},
	} {
		for _, without := range []string{"no step", directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep} {
			t.Run(state.name+"/without "+without, func(t *testing.T) {
				t.Parallel()
				database := openMigratedTestStore(t, before)
				changeRow(t, database, `insert into projects (key, name, default_assignee) values ('DIRPUB', 'direct public', 'alice'), ('DIRPRIV', 'direct private', 'alice')`)
				changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'DIRPRIV', true)`, agentOfPrivate)
				if state.ended {
					changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select step, now(), now() from unnest($1::text[]) step where step not like 'direct\_posts%'`, keyFillSteps())
				}
				writeOlderDirectPosts(t, database)
				migrateAbove(t, database, before, latestVersion)
				changeRow(t, database, unpauseKeyFill)
				recordMessagesCopied(t, database, true)
				copyMovedPostWriters(t, database, 0, true)
				fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.progress == without })
				if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
					t.Fatal(err)
				}
				for _, row := range namesDirectPost {
					var held bool
					if err := database.Pool.QueryRow(t.Context(), `select coalesce(to_jsonb(t) ->> 'subject_project', to_jsonb(t) ->> 'project_key', '') = 'DIRPRIV' or coalesce(to_jsonb(t) -> 'target_project_keys', '[]') ? 'DIRPRIV'
						from public.`+row.table+` t where `+row.where).Scan(&held); err != nil {
						t.Fatalf("read %s: %v", row.name, err)
					}
					if lacks := slices.Contains(state.lacks[without], row.name); held == lacks {
						t.Errorf("%s has the private project %t, want %t", row.name, held, !lacks)
					}
				}
				if without != directPostsStep {
					requireDirectPostsStep(t, database, "without "+without, without == "no step")
				}
				if without == "no step" {
					requireRowSecurityExpectedKeys(t, database, []string{"broadcasts", "comment_deliveries", "comments", "delivery_intents", "events", "going_events", "going_request_posts", "going_requests", "post_body_history", "request_keys"})
					if written := passAgain(t, database, rowSecurityKeyFills()); written != 0 {
						t.Errorf("a second pass over every step writes %d rows, want none", written)
					}
				}
			})
		}
	}
}

// passAgain runs the steps from their beginning and answers how many rows they write. The step that places sessions counts
// those that it looks at. A step that writes a row whose keys are right finds it again in each walk and never ends, so the
// steps have a minute.
func passAgain(t *testing.T, database *Store, fills []keyFill) (written int64) {
	t.Helper()
	changeRow(t, database, `update key_fills set done_at = null, next_block = 0, stale = 0, filled = 0`)
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatalf("the pass does not end by itself: %v", err)
	}
	for _, fill := range fills {
		if fill.places == "" {
			written += readKeyFill(t, database, cmp.Or(fill.progress, fill.table)).filled
		}
	}
	return written
}

// TestAPassLeavesACommentThatWaitsAsItStands: a comment on a file of a conversation has no keys while the file has none,
// and the keys that the pass works out for it have the same form. In another form, a pass would write it without end. The
// control stores such a form.
func TestAPassLeavesACommentThatWaitsAsItStands(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('waiting', 'bob')`)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ('d6000000-0000-4000-8000-000000000001', 'waiting', 'notes', 'Notes', 'file', $1)`, carolWrites)
	changeRow(t, database, `insert into comments (artifact_id, author, body) values ('d6000000-0000-4000-8000-000000000001', $1, 'Words.')`, carolWrites)
	if waiting := countRowSecurityRows(t, database, "comments", RowSecurityClasses.unfilledRow("comments", "t")); waiting != 1 {
		t.Fatalf("%d comments wait for their keys, want the one on the file, or the pass has nothing to leave", waiting)
	}
	comments := []keyFill{{table: "comments"}}
	for _, pass := range []string{"first", "second"} {
		if written := passAgain(t, database, comments); written != 0 {
			t.Errorf("the %s pass writes %d rows, want none", pass, written)
		}
	}
	storeWithoutKeys(t, database, `update comments set parties = '{}'`)
	if written := passAgain(t, database, comments); written != 1 {
		t.Errorf("control: a pass over a comment without parties, stored in another form, writes %d rows, want 1", written)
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
				want = RowSecurityClasses.stepsThatBeginAgain()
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
	_, named, found := strings.Cut(directPostMigration(t, "direct_posts_fill"), "table_name in (")
	named, _, closed := strings.Cut(named, ")")
	if want := QuoteLiterals(RowSecurityClasses.stepsThatBeginAgain()); !found || !closed || named != want {
		t.Errorf("the file begins the steps %s again, want %s", named, want)
	}
}
