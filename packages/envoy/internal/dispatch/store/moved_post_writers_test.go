//go:build testhooks

package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// messageBridgeOffForTest lets a test make the comment of a message itself. openDirectPostStore begins with it.
const messageBridgeOffForTest = `
alter table messages disable trigger write_comment_of_message;
alter table message_deliveries disable trigger write_comment_attempt_of_message;
alter table comment_deliveries disable trigger write_message_attempt_of_comment`

// messageBridgeForTest makes the comment of a message, and its attempts, in the message's own transaction and after its row,
// as the schema does beside servers that write messages.
const messageBridgeForTest = `
alter table messages enable trigger write_comment_of_message;
alter table message_deliveries enable trigger write_comment_attempt_of_message;
alter table comment_deliveries enable trigger write_message_attempt_of_comment`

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
		'decides', writer_decides, 'known', writer_project_known, 'origin', writer_origin, 'recipient', recipient_project, 'recipient person', recipient_person, 'decided', recipient_decided)::text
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

	changeRow(t, database, `alter table messages disable trigger write_comment_of_message`)
	editStoredFunction(t, database, "control: the stamp reads no message", functionEdit{"public.comments_direct_row_security_stamp()", "from public.messages held where held.id = new.id", "from public.messages held where false"})
	blind := messageToUnplaced(t, request)
	changeRow(t, database, copyMessagesForTest, blind)
	if comment, message := keysHeldIn(t, database, "comments", "id = $1::uuid", blind), keysHeldIn(t, database, "messages", "id = $1::uuid", blind); comment == message {
		t.Errorf("without that read the copy has its message's keys all the same, %s: the messages of this test tell nothing", comment)
	}
}

func copyMovedPostWriters(t *testing.T, database *Store, wantCopied int64) {
	t.Helper()
	if done, err := CopyMovedPostWriters(t.Context(), database.Pool); err != nil || done != (MovedPostWriters{Copied: wantCopied, Whole: true}) {
		t.Fatalf("the pass did %+v (%v), want %d rows and nothing left", done, err, wantCopied)
	}
	var whole, begun bool
	if err := database.Pool.QueryRow(t.Context(), `select done_at is not null, started_at is not null from key_fills where table_name = 'moved_post_writers'`).Scan(&whole, &begun); err != nil || !whole || begun {
		t.Fatalf("after the pass its row in key_fills has ended %t and begun %t (%v), want true and false, or the key fill looks begun", whole, begun, err)
	}
}

// TestThePassBringsWhatMessagesKnowToTheCommentsFromBefore: comments that were made before their stamp read the message lack
// the facts, whatever the order of the pass and of the key fill's steps. The last step begins again when a later release finds
// one more.
func TestThePassBringsWhatMessagesKnowToTheCommentsFromBefore(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `delete from key_fills`)
	copyMovedPostWriters(t, database, 0)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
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
	copyMovedPostWriters(t, database, 1)
	requireMessagesKeys(t, database, "after the pass", early)
	requireDirectPostsStep(t, database, "after the pass changed a comment", false)
	copyMovedPostWriters(t, database, 0)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	requireDirectPostsStep(t, database, "after the pass and the fill", true)

	late := messageToUnplaced(t, request)
	storeWithoutKeys(t, database, copyMessagesForTest, late)
	changeRow(t, database, `update comments set project_key = project_key where id = $1::uuid`, late)
	copyMovedPostWriters(t, database, 0)
	requireMessagesKeys(t, database, "a comment that any write reaches before the pass", late)
	requireRowSecurityExpectedKeys(t, database, []string{"comments"})
}

// waitingPosts stores nine messages, one for each way in which a message knows something of its writer or its agent that a
// comment cannot know, and takes the keys of all of them away again, so that they wait for the key fill. The first is from
// before the facts, and the last quotes it.
func waitingPosts(t *testing.T, database *Store, request *Pool) (posts map[string]string) {
	t.Helper()
	const fromBefore, attempted = "a message from before the facts", "a person to an agent of a private project"
	everything := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	store := func(author, session string, viewer *Viewer, answers any) string {
		t.Helper()
		return agentPost{author: author, session: session, body: "Words.", answers: answers, quotes: answers != nil}.storeAs(t, request, viewer, "messages")
	}
	old := store(carolWrites, "direct-steady", everything, nil)
	posts = map[string]string{
		fromBefore:                                                           old,
		attempted:                                                            store(carolWrites, agentOfPrivate, everything, nil),
		"a person on a token of another project":                             store(carolWrites, agentOfPrivate, onAProjectsToken, nil),
		"a person who does not see the agent":                                store(carolWrites, agentOfPrivate, &Viewer{Person: "carol", Open: true, Sees: publicProjectAlone}, nil),
		"an agent to one of a private project":                               store(`{"kind":"session","id":"direct-public"}`, agentOfPrivate, &Viewer{Session: agentOfPublic, Sees: publicProjectAlone}, nil),
		"a person on a token, to an agent without project":                   messageToUnplaced(t, request),
		"a person to an agent without project":                               store(carolWrites, agentUnplaced, everything, nil),
		"a person to an agent that nobody knows":                             store(carolWrites, agentUnknown, everything, nil),
		"a person on a token, who quotes a post to an agent without project": store(carolWrites, agentUnplaced, onAProjectsToken, old),
	}
	failAttempt(t, database, posts[attempted], `{"kind":"session","id":"`+agentOfPrivate+`"}`)
	ids := slices.Collect(maps.Values(posts))
	storeWithoutKeys(t, database, `update messages set project_key = null, owner = null, parties = null, target_project_keys = null where id = any($1::uuid[])`, ids)
	storeWithoutKeys(t, database, `update message_deliveries set project_key = null, owner = null, parties = null, target_project_keys = null where message_id = any($1::uuid[])`, ids)
	storeWithoutKeys(t, database, `update messages set `+strings.Join(writerFactColumns(), " = null, ")+` = null where id = $1::uuid`, old)
	return posts
}

func writerFactColumns() (facts []string) {
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, "messages") {
		if writerFact(column.Name) {
			facts = append(facts, column.Name)
		}
	}
	return facts
}

// TestAPostThatWaitsForItsKeysKeepsWhatItsMessageKnows: a later release drops the message tables, also where the key fill has
// not reached them. A post without keys then has nothing but its own row to work them out from. Each post is stored twice: the
// message of the first stays and says which keys are right, and the message of the other is gone before the fill. In between
// the agents change their projects. A waiting post is for every full member, whatever it says of a person. The control empties
// the facts, and then posts get other keys.
//
// The drop of the message tables rests on this test: it copies nothing itself, and only asks whether the pass has its receipt.
func TestAPostThatWaitsForItsKeysKeepsWhatItsMessageKnows(t *testing.T) {
	t.Parallel()
	const byStamp, byPass, control = "the stamp", "the pass", "control: nothing"
	readers := map[string]Viewer{
		"a full member who sees the public project alone": {Person: "erin", Open: true, Sees: publicProjectAlone}, "a full member who sees every project": {Person: "dave", Open: true, Sees: everyDirectProject},
		"the agent's person": {Person: "bob", Sees: publicProjectAlone}, "the writer": {Person: "carol", Sees: publicProjectAlone},
		"a limited member of the private project": {Person: "fred", Sees: []string{directPrivate}}, "the agent": {Session: agentOfPrivate, HeldTo: directPrivate, Sees: []string{directPrivate}},
	}
	for _, kept := range []string{byStamp, byPass, control} {
		t.Run("kept by "+kept, func(t *testing.T) {
			t.Parallel()
			database, request := openDirectPostStore(t)
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ('direct-steady', null, null, 'bob')`)
			stays, goes := waitingPosts(t, database, request), waitingPosts(t, database, request)
			copies := []string{copyAllMessagesForTest[0], strings.Replace(copyAllMessagesForTest[1], "d.error, d.error_author from", "d.error, null from", 1)}
			for _, statement := range copies {
				if kept == byPass {
					storeWithoutKeys(t, database, statement)
				} else {
					changeRow(t, database, statement)
				}
			}
			if kept == byPass {
				const posts, attempts = 2 * 8, 2
				copyMovedPostWriters(t, database, posts+attempts)
				copyMovedPostWriters(t, database, 0)
			}
			for name, id := range goes {
				if comment, message := writerFactsIn(t, database, "comments", id), writerFactsIn(t, database, "messages", id); comment != message {
					t.Errorf("%s: while it waits, the post knows\n%s\nwant what its message does\n%s", name, comment, message)
				}
			}
			contentWant(t, database, `select count(*)::text from comment_deliveries where error_author ->> 'id' = 'direct-private'`, "2")
			if kept == control {
				storeWithoutKeys(t, database, `update comments set `+strings.Join(writerFactColumns(), " = null, ")+` = null`)
			}
			if waiting := countRowSecurityRows(t, database, "comments", RowSecurityClasses.unfilledRow("comments", "t")); waiting != len(stays)+len(goes) {
				t.Fatalf("%d posts wait for their keys, want all %d, or this test asks nothing of a waiting one", waiting, len(stays)+len(goes))
			}
			for name, id := range goes {
				for reader, viewer := range readers {
					if reads := readsRow(t, request, viewer, "comments", "id = $1::uuid", id); reads != viewer.Open {
						t.Errorf("%s: while it waits, %s reads the post %t, want %t", name, reader, reads, viewer.Open)
					}
				}
			}

			gone := slices.Collect(maps.Values(goes))
			changeRow(t, database, `delete from message_deliveries where message_id = any($1::uuid[])`, gone)
			changeRow(t, database, `delete from messages where id = any($1::uuid[])`, gone)
			changeRow(t, database, `update agent_sessions set project_key = 'DIRPUB' where id = $1`, agentOfPrivate)
			changeRow(t, database, `update agent_sessions set project_key = 'DIRPRIV', placed_by_broker = true where id = $1`, agentUnplaced)
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'DIRPRIV', true, 'bob')`, agentUnknown)
			changeRow(t, database, `delete from key_fills`)
			var emptied int64
			if kept == control {
				emptied = 8
			}
			copyMovedPostWriters(t, database, emptied)
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			var other []string
			for name, id := range goes {
				for _, row := range []struct{ comment, message, where string }{{"comments", "messages", "id"}, {"comment_deliveries", "message_deliveries", "%s_id"}} {
					at := func(post string) string { return strings.Replace(row.where, "%s", post, 1) + " = $1::uuid" }
					if countRowSecurityRows(t, database, row.message, at("message")[:strings.Index(at("message"), "$")]+"'"+stays[name]+"'") == 0 {
						continue
					}
					if got, want := keysHeldIn(t, database, row.comment, at("comment"), id), keysHeldIn(t, database, row.message, at("message"), stays[name]); got != want {
						other = append(other, fmt.Sprintf("%s: %s hold\n%s\nwant what the message's row has\n%s", name, row.comment, got, want))
					}
				}
			}
			if kept == control {
				if len(other) == 0 {
					t.Error("without the facts every post gets its message's keys all the same: the posts of this test tell nothing")
				}
				return
			}
			for _, wrong := range other {
				t.Errorf("after the fill %s", wrong)
			}
			if !readsRow(t, request, readers["the agent's person"], "comments", "id = $1::uuid", goes["a person on a token of another project"]) {
				t.Error("after the fill the agent's person, a member of the public project, does not read the post of that project: the readers of this test tell nothing")
			}
		})
	}
}

// TestThePassTakesAwayWhatAMessageDoesNotSay: an empty column of a message can be the answer. The agent had no project when the
// message was written, and the comment was stamped without the message after the agent got one. Such a comment differs from its
// message in that column alone, and is the private project's until the pass has brought the message's answer, also where the
// message waits for its keys. A comment that says nothing of its credential gets the answer too.
func TestThePassTakesAwayWhatAMessageDoesNotSay(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} {
		for _, recorded := range []string{"writer_recorded", "null"} {
			t.Run(fmt.Sprintf("the message waits %t, the comment keeps its %s", waits, recorded), func(t *testing.T) {
				t.Parallel()
				database, request := openDirectPostStore(t)
				id := agentPost{author: carolWrites, session: agentUnplaced, body: "Words."}.storeAs(t, request, &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}, "messages")
				if waits {
					storeWithoutKeys(t, database, `update messages set project_key = null, owner = null, parties = null, target_project_keys = null where id = $1::uuid`, id)
				}
				contentWant(t, database, `select concat_ws(' ', recipient_decided, coalesce(recipient_project, 'no project')) from messages`, RecipientSeen+" no project")
				storeWithoutKeys(t, database, copyMessagesForTest, id)
				facts := strings.Join(writerFactColumns(), ", ")
				storeWithoutKeys(t, database, `update comments c set (`+facts+`) = (select `+facts+` from messages m where m.id = c.id) where id = $1::uuid`, id)
				storeWithoutKeys(t, database, `update comments set project_key = 'DIRPRIV', owner = null, parties = null, target_project_keys = '{}', recipient_project = 'DIRPRIV', writer_recorded = `+recorded+` where id = $1::uuid`, id)
				copyMovedPostWriters(t, database, 1)
				if waits {
					if comment, message := writerFactsIn(t, database, "comments", id), writerFactsIn(t, database, "messages", id); comment != message {
						t.Errorf("after the pass the comment says\n%s\nwant what its message does\n%s", comment, message)
					}
					if countRowSecurityRows(t, database, "comments", RowSecurityClasses.unfilledRow("comments", "t")) != 1 {
						t.Error("the comment has keys before its message has any")
					}
				} else {
					requireMessagesKeys(t, database, "after the pass", id)
				}
				copyMovedPostWriters(t, database, 0)
			})
		}
	}
}

// attemptBackForTest writes an attempt of a comment back to the message's attempt, in the same transaction and with what the
// comment's stamp made of it, as the release does that stores posts as comments and keeps the message tables up to date.
const attemptBackForTest = `
create function test_attempt_back() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if current_setting('dispatch.key_fill', true) <> '' or not exists (select from public.messages m where m.id = new.comment_id and m.target = new.target) then
    return null;
  end if;
  if tg_op = 'INSERT' then
    insert into public.message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author)
    values (new.comment_id, new.attempt, new.delivery, substring(new.target from 9), new.state, new.error, new.error_author);
  else
    update public.message_deliveries m set state = new.state, error = new.error, error_author = new.error_author where m.message_id = new.comment_id and m.attempt = new.attempt;
  end if;
  return null;
end $$;
create trigger test_attempt_back after insert or update of state, error, error_author on comment_deliveries for each row execute function test_attempt_back();`

// TestAnErrorWrittenBackLeavesNothingToBring: after the pass has its receipt, an attempt of an old post can still fail. That error
// is written to the comment, and from there to the message. Nothing may stand with the message then that the comment lacks, since
// the drop of the message tables asks for the receipt alone. The key fill names the author of an error that Dispatch wrote itself
// from the comment's event. It finds none for the message, so it marks the message's attempt as of an unknown author, and that
// mark must not hide the comment's from its parties.
func TestAnErrorWrittenBackLeavesNothingToBring(t *testing.T) {
	t.Parallel()
	const known = `{"kind":"session","id":"` + agentOfPrivate + `"}`
	authors := map[string]struct {
		author string
		viewer *Viewer
	}{
		"an agent of a private project": {author: known},
		"an agent that nobody knows":    {author: `{"kind":"session","id":"` + agentUnknown + `"}`},
		"a person on a token":           {author: carolWrites, viewer: &Viewer{Person: "carol", Open: true, HeldTo: directPublic, Sees: publicProjectAlone}},
		"Dispatch itself":               {},
	}
	for _, fill := range []struct{ name, change string }{
		{"before the key fill", `delete from key_fills`},
		{"beside the key fill", ``},
		{"after the key fill", `insert into key_fills (table_name, started_at, done_at) select step, now(), now() from unnest('{` + strings.Join(keyFillSteps(), ",") + `}'::text[]) step
			on conflict (table_name) do update set started_at = now(), done_at = now()`},
	} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database, request := openDirectPostStore(t)
			if fill.change != "" {
				changeRow(t, database, fill.change)
			}
			posts := map[string]string{}
			for name := range authors {
				posts[name] = agentPost{author: carolWrites, session: agentOfPublic, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
				changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'btw', 'direct-public', 'sent')`, posts[name])
			}
			for _, statement := range copyAllMessagesForTest {
				changeRow(t, database, statement)
			}
			copyMovedPostWriters(t, database, 0)
			changeRow(t, database, attemptBackForTest)
			equal := func(when string) {
				t.Helper()
				var owed, unlike int
				if err := database.Pool.QueryRow(t.Context(), `select (select count(*) `+movedAttemptsOwed()+`), (select count(*) from comment_deliveries c join message_deliveries m on m.message_id = c.comment_id and m.attempt = c.attempt
					where (c.state, c.error, c.error_author, c.copied_project_keys) is distinct from (m.state, m.error, m.error_author, m.copied_project_keys))`).Scan(&owed, &unlike); err != nil {
					t.Fatal(err)
				}
				if owed != 0 || unlike != 0 {
					t.Errorf("%s %d attempts of a comment lack what the message's says, and %d say something else, want none", when, owed, unlike)
				}
			}
			for name, by := range authors {
				write := func(pool *Pool, viewer *Viewer, statement, words, author string) {
					t.Helper()
					ctx := t.Context()
					if viewer != nil {
						pool, ctx = request, WithViewer(ctx, *viewer)
					}
					if written, err := pool.Exec(ctx, statement, posts[name], words, author); err != nil || written.RowsAffected() != 1 {
						t.Fatalf("%s: write %q: %d rows (%v), want one", name, words, written.RowsAffected(), err)
					}
					changeRow(t, database, `insert into events (type, actor, payload, notify, seq) select 'comment.delivery', coalesce(nullif($3, '')::jsonb, '{"kind":"system","id":"dispatch-outbox"}'),
						jsonb_build_object('comment_id', comment_id, 'attempt', attempt, 'target', target, 'state', state, 'error', error), false, 1 from comment_deliveries where comment_id = $1::uuid and error = $2`, posts[name], words, author)
				}
				write(database.Pool, by.viewer, `update comment_deliveries set state = 'failed', error = $2, error_author = nullif($3, '')::jsonb where comment_id = $1::uuid and attempt = 1`, "The first error.", by.author)
				equal(name + " wrote an error:")
				write(database.Pool, by.viewer, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author)
					values ($1::uuid, 'session:direct-public', 2, 'btw', 'direct-public', 'failed', $2, nullif($3, '')::jsonb)`, "The error of a retry.", by.author)
				equal(name + " wrote the error of a retry:")
				write(database.Pool, nil, `update comment_deliveries set error = $2, error_author = nullif($3, '')::jsonb where comment_id = $1::uuid and attempt = 2`, "Another's error.", known)
				equal("an agent wrote another error after " + name + ":")
			}

			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			copyMovedPostWriters(t, database, 0)
			member := Viewer{Person: "fred", Sees: publicProjectAlone}
			for name, reads := range map[string]bool{"Dispatch itself": true, "a person on a token": true, "an agent of a private project": false} {
				if got := readsRow(t, request, member, "comment_deliveries", "comment_id = $1::uuid and attempt = 1", posts[name]); got != reads {
					t.Errorf("after the key fill a member of the post's project reads the error of %s %t, want %t", name, got, reads)
				}
			}
			requireRowSecurityExpectedKeys(t, database, []string{"comment_deliveries"})
		})
	}
}

// TestThePassEndsWhereTheMessageTablesAreGone: a later release drops both tables. A server that goes back to this build then
// runs the pass again at its start, and a pass that fails would keep it from starting.
func TestThePassEndsWhereTheMessageTablesAreGone(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	copied := messageToUnplaced(t, request)
	changeRow(t, database, copyMessagesForTest, copied)
	changeRow(t, database, `drop table message_deliveries, messages cascade`)
	copyMovedPostWriters(t, database, 0)
	copyMovedPostWriters(t, database, 0)
}

// TestThePassEndsWhereTheMessageTablesGoWhileItRuns: the server of a later release drops both tables in the background, beside
// a server of this build that starts. The drop stands behind the first batch here, so the second one finds no table. A pass
// that lacks any other table fails.
func TestThePassEndsWhereTheMessageTablesGoWhileItRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	changeRow(t, database, messageBridgeOffForTest)
	changeRow(t, database, `insert into messages (author, body, target, created_at) select '{"kind":"user","id":"carol"}', 'Words.', 'session:an-agent', now() - interval '1 hour' + n * interval '1 second'
		from generate_series(1, $1::integer) n`, MovedPostWritersBatch+10)
	changeRow(t, database, `begin; set local session_replication_role = replica;
		insert into comments (id, author, body, created_at, direct_session_id) select id, author, body, created_at, 'an-agent' from messages; commit`)
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := hold.Exec(ctx, `select from key_fills where table_name = 'direct_posts' for update`); err != nil {
		t.Fatal(err)
	}
	waits := func(locktype, statement string) {
		testwait.Eventually(t, statement+" to wait for a lock", func() bool {
			var waiting bool
			err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn(locktype)+` and query like '%' || $1::text || '%')`, statement).Scan(&waiting)
			return err == nil && waiting
		})
	}
	type ending struct {
		done MovedPostWriters
		err  error
	}
	passed, dropped := make(chan ending, 1), make(chan error, 1)
	go func() {
		done, err := CopyMovedPostWriters(ctx, database.Pool)
		passed <- ending{done, err}
	}()
	waits("transactionid", "update public.key_fills set next_block = 0")
	const drop = `drop table message_deliveries, messages cascade`
	go func() {
		_, err := database.Pool.Exec(ctx, drop)
		dropped <- err
	}()
	waits("relation", drop)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-dropped; err != nil {
		t.Fatal(err)
	}
	if got := <-passed; got.err != nil || !got.done.Whole || got.done.Copied == 0 || got.done.Copied > MovedPostWritersBatch {
		t.Fatalf("the pass whose tables went after its first batch did %+v (%v), want that batch and nothing left", got.done, got.err)
	}
	copyMovedPostWriters(t, database, 0)

	other := openTestStore(t)
	changeRow(t, other, `drop table comment_deliveries cascade`)
	if done, err := CopyMovedPostWriters(ctx, other.Pool); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Errorf("without comment_deliveries the pass did %+v (%v), want the missing table as its error", done, err)
	}
}

// TestAnOpenReleasePassIsNamedAmongWhatTheKeyFillLacks: no step of the key fill closes that row, so the answer names the
// pass that does.
func TestAnOpenReleasePassIsNamedAmongWhatTheKeyFillLacks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, state := range []struct {
		name, change string
		named        int
	}{
		{"before the pass", ``, 0},
		{"left open by the pass", `insert into key_fills (table_name) values ('moved_post_writers')`, 1},
		{"closed by the pass", `update key_fills set done_at = now() where table_name = 'moved_post_writers'`, 0},
	} {
		changeRow(t, database, state.change)
		left, err := keyFillsLeft(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		named := slices.DeleteFunc(left, func(reason string) bool { return !strings.Contains(reason, "moved_post_writers") })
		if len(named) != state.named || len(named) == 1 && !strings.Contains(named[0], "the release pass moved-post-writers-copy") {
			t.Errorf("%s the key fill lacks %q, want %d reason that names the release pass", state.name, named, state.named)
		}
	}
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
// the stamps of the schema before the direct posts. Where the key fill of that release has ended, it ends the steps of the
// tables that left the key fill since, too.
func writeOlderDirectPosts(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into key_fills (table_name, started_at, done_at) select step, now(), now() from unnest($1::text[]) step
		where exists (select from key_fills where done_at is not null) on conflict (table_name) do nothing`, stepsThatLeft()); err != nil {
		t.Fatalf("end the steps of the tables that left the key fill: %v", err)
	}
	facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at) values ($1::uuid, $2, 'DIRPUB', 'words', now() + interval '1 hour')`, olderRequest, carolWrites)
	for _, row := range []struct {
		insert string
		args   []any
	}{
		{`insert into broadcasts (id, author, body, delivery) values ($1::uuid, $2, 'For all.', 'btw')`, []any{olderBroadcast, carolWrites}},
		{`insert into comments (id, author, body, direct_session_id, broadcast_id, broadcast_position) values ($1::uuid, $2, 'For all.', $3, $4::uuid, 0)`, []any{olderPost, carolWrites, agentOfPrivate, olderBroadcast}},
		{`insert into events (type, actor, payload, notify, seq) values
			('comment.created', $1, jsonb_build_object('id', $2::text), false, 1), ('comment.edited', $1, jsonb_build_object('id', $2::text), false, 2),
			('comment.accepted', $1, jsonb_build_object('comment_id', $2::text, 'attempt', 1, 'target', 'session:direct-private'), false, 3)`, []any{carolWrites, olderPost}},
		{`insert into request_keys (login, idempotency_key, request_digest, method, path, recovery) values
			('carol', 'broadcast', 'digest', 'POST', '/api/v2/broadcasts', jsonb_build_object('broadcast_id', $1::text)),
			('carol', 'post', 'digest', 'POST', '/api/v2/comments', jsonb_build_object('comment_id', $2::text))`, []any{olderBroadcast, olderPost}},
		{`insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:direct-private', 1, 'btw', 'sent')`, []any{olderPost}},
		{`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, dedupe_id, reason, delivery)
			values ('comment', $1::uuid, 'session:direct-private', 1, 'direct-private', 'older', 'direct', 'btw')`, []any{olderPost}},
		{`insert into post_body_history (comment_id, body, edited_by) values ($1::uuid, 'older words', $2)`, []any{olderPost, carolWrites}},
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
	{"the event of its taking", "events", "type = 'comment.accepted' and payload ->> 'comment_id' = '" + olderPost + "'"},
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
	before := versionBeforeDirectPosts(t)
	for _, state := range []struct {
		name  string
		ended bool
		lacks map[string][]string
	}{
		{"after the fill had ended", true, map[string][]string{
			directPostBroadcastsStep:  {"its event", "the event of its edit", "the event of its taking"},
			directPostRequestKeysStep: {"the answer kept for the broadcast", "its event", "the event of its edit", "the event of its taking"},
			directPostsStep:           {"its event", "the event of its edit", "the event of its taking"},
		}},
		{"before the fill had begun", false, map[string][]string{
			directPostBroadcastsStep:  {"its broadcast", "the answer kept for the broadcast"},
			directPostRequestKeysStep: {"the answer kept for the broadcast"},
		}},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			seeded := openMigratedTestStore(t, before)
			changeRow(t, seeded, `insert into projects (key, name, default_assignee) values ('DIRPUB', 'direct public', 'alice'), ('DIRPRIV', 'direct private', 'alice')`)
			changeRow(t, seeded, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'DIRPRIV', true)`, agentOfPrivate)
			if state.ended {
				changeRow(t, seeded, `insert into key_fills (table_name, started_at, done_at) select case step when 'agreements' then 'answer_agreements' else step end, now(), now() from unnest($1::text[]) step where step not like 'direct\_posts%' on conflict (table_name) do nothing`, keyFillSteps())
			}
			changeRow(t, seeded, unpauseKeyFill)
			writeOlderDirectPosts(t, seeded)
			migrateAbove(t, seeded, before, latestVersion)
			var paused bool
			if err := seeded.Pool.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || paused != state.ended {
				t.Errorf("the migration leaves the fill paused %t (%v), want %t", paused, err, state.ended)
			}
			changeRow(t, seeded, unpauseKeyFill)
			copyMovedPostWriters(t, seeded, 0)
			seeded.Pool.Close()
			for _, without := range []string{"no step", directPostBroadcastsStep, directPostRequestKeysStep, directPostsStep} {
				t.Run("without "+without, func(t *testing.T) {
					t.Parallel()
					database := openTemplateCopy(t, adminDatabaseURL(t), seeded.Pool.Config().ConnConfig.Database)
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
		})
	}
}

func TestTheFillRepairsTheDirectPostsFromBeforeAsOnMain(t *testing.T) {
	t.Parallel()
	before := versionBeforeDirectPosts(t)
	for _, state := range []struct {
		name  string
		ended bool
		lacks map[string][]string
	}{
		{"after the fill had ended", true, map[string][]string{
			directPostBroadcastsStep:  {"its event", "the event of its edit", "the event of its taking"},
			directPostRequestKeysStep: {"the answer kept for the broadcast", "its event", "the event of its edit", "the event of its taking"},
			directPostsStep:           {"its event", "the event of its edit", "the event of its taking"},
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
					changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select case step when 'agreements' then 'answer_agreements' else step end, now(), now() from unnest($1::text[]) step where step not like 'direct\_posts%' on conflict (table_name) do nothing`, keyFillSteps())
				}
				changeRow(t, database, unpauseKeyFill)
				writeOlderDirectPosts(t, database)
				migrateAbove(t, database, before, latestVersion)
				var paused bool
				if err := database.Pool.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || paused != state.ended {
					t.Errorf("the migration leaves the fill paused %t (%v), want %t", paused, err, state.ended)
				}
				changeRow(t, database, unpauseKeyFill)
				copyMovedPostWriters(t, database, 0)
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
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
	}
	fill()
	requireDirectPostsStep(t, database, "on an empty database", true)

	changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
	changeRow(t, database, `update key_fills set done_at = null where table_name = 'direct_posts'`)
	fill()
	requireDirectPostsStep(t, database, "beside a direct post and an open pass", false)

	copyMovedPostWriters(t, database, 0)
	fill()
	requireDirectPostsStep(t, database, "after a pass that found nothing to bring", true)
}

// TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished: a step passes by a direct post that is stored already, or
// that is made later from a message without keys. Where neither can be, the steps that have ended stay so. The fill is
// paused wherever a step begins again.
func TestTheReleaseBeginsTheStepsOfCommentsAgainWhereOneIsUnfinished(t *testing.T) {
	t.Parallel()
	before := versionBeforeDirectPosts(t)
	whole, again := stepsOfTheReleaseBefore(), RowSecurityClasses.stepsThatBeginAgain()
	for _, state := range []struct {
		name         string
		begun, ended []string
		post         bool
		again        []string
	}{
		{name: "the fill had ended beside a direct post", ended: whole, post: true, again: again},
		{name: "the fill had ended without a direct post", ended: whole},
		{name: "the fill had ended the comments and not begun the messages", ended: []string{"artifact_versions", "artifacts", "asks", "comments"}, again: []string{"comments"}},
		{name: "the fill was under way in the comments", begun: []string{"comments"}, ended: []string{"artifact_versions", "artifacts", "asks"}, post: true, again: []string{"comments"}},
		{name: "the fill had not begun", post: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			setKeyFillSteps(t, database, state.begun, 1, state.ended)
			changeRow(t, database, unpauseKeyFill)
			if state.post {
				changeRow(t, database, `insert into comments (author, body, direct_session_id) values ($1, 'Words.', 'direct-unknown')`, carolWrites)
			}
			migrateAbove(t, database, before, migrationBefore(t, 20270101160000))
			if begun := readNames(t, database.Pool, `select table_name from key_fills where done_at is null and started_at is not null and next_block = 0 order by table_name`); !slices.Equal(begun, state.again) {
				t.Errorf("the steps %v begin again, want %v", begun, state.again)
			}
			contentWant(t, database, `select paused::text from key_fill_control`, strconv.FormatBool(len(state.again) != 0))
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
	copyMovedPostWriters(t, database, 2)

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

// copyAllMessagesForTest makes the comments of all messages that have none, with their attempts and mentions, as the copy of the
// release does that stores every message as a comment.
var copyAllMessagesForTest = []string{
	`insert into comments (id, author, body, created_at, answers, reply_to, direct_session_id, broadcast_id, broadcast_position, replies_to_quote)
		select m.id, m.author, m.body, m.created_at, m.in_reply_to, m.in_reply_to, substring(m.target from 9), m.broadcast_id, m.broadcast_position, m.replies_to_quote
		from messages m where not exists (select from comments c where c.id = m.id) order by m.in_reply_to is not null, m.created_at, m.id`,
	`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author)
		select d.message_id, m.target, d.attempt, d.delivery, d.session_id, d.state, d.error, d.error_author from message_deliveries d join messages m on m.id = d.message_id
		where not exists (select from comment_deliveries c where c.comment_id = d.message_id)`,
	`insert into comment_mentions (comment_id, target, delivery) select m.id, m.target, 'btw' from messages m
		where not exists (select from comment_mentions c where c.comment_id = m.id)`,
}

func failAttempt(t *testing.T, database *Store, message, author string) {
	t.Helper()
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) select id, 1, 'btw', substring(target from 9), 'sent' from messages where id = $1::uuid`, message)
	changeRow(t, database, `update message_deliveries set state = 'failed', error = 'Words of an error.', error_author = nullif($2, '')::jsonb where message_id = $1::uuid`, message, author)
}

func readerOfEveryProject(t *testing.T, database *Store) Viewer {
	t.Helper()
	viewer := Viewer{Person: "alice", Open: true}
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(key) from projects`).Scan(&viewer.Sees); err != nil {
		t.Fatal(err)
	}
	return viewer
}

func readsRow(t *testing.T, request *Pool, viewer Viewer, table, where, id string) (reads bool) {
	t.Helper()
	var role string
	if err := request.QueryRow(WithViewer(t.Context(), viewer), "select current_user::text, exists (select from "+table+" where "+where+")", id).Scan(&role, &reads); err != nil || role != RequestRole {
		t.Fatalf("%+v reads %s as %q: %v", viewer, table, role, err)
	}
	return reads
}

// TestAnErrorOfAnUnknownAuthorStaysForReadersOfEveryProject: the text of such an error can quote any project. The message's
// attempt says so by a mark, and whoever may not read that attempt may not read the comment's, or the event with its text.
func TestAnErrorOfAnUnknownAuthorStaysForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIROTHER', 'direct other', 'alice', 'private', 'alice')`)
	failed := func(author string) string {
		t.Helper()
		id := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
		failAttempt(t, database, id, author)
		changeRow(t, database, `update message_deliveries set copied_project_keys = copied_project_keys || '{*}' where message_id = $1::uuid`, id)
		return id
	}
	byPass := failed("")
	changeRow(t, database, copyMessagesForTest, byPass)
	storeWithoutKeys(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, project_key, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties)
		select message_id, 'session:direct-private', attempt, delivery, session_id, state, error, 'DIRPRIV', '{}', false, '{}', '{}', false, '{}' from message_deliveries where message_id = $1::uuid`, byPass)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('comment.delivery', '{"kind":"system","id":"dispatch-outbox"}',
		jsonb_build_object('comment_id', $1::text, 'attempt', 1, 'target', 'session:direct-private', 'state', 'failed', 'error', 'Words of an error.'), false, 1)`, byPass)
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at) select unnest($1::text[]), now(), now()
		on conflict (table_name) do update set started_at = now(), done_at = now()`, keyFillSteps())
	copyMovedPostWriters(t, database, 1)
	copyMovedPostWriters(t, database, 0)

	byCopy, named := failed(""), failed(`{"kind":"session","id":"`+agentOfPrivate+`"}`)
	for _, statement := range copyAllMessagesForTest {
		changeRow(t, database, statement)
	}
	changeRow(t, database, messageBridgeForTest)
	byBridge := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, copied_project_keys)
		values ($1::uuid, 1, 'btw', 'direct-private', 'failed', 'Words of an error.', '{*}')`, byBridge)

	readers := []struct {
		name   string
		viewer Viewer
		reads  bool
	}{
		{"an outsider", Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, false},
		{"a member of the private project", Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, false},
		{"a reader of every project", readerOfEveryProject(t, database), true},
	}
	for way, id := range map[string]string{"the pass": byPass, "the copy": byCopy, "the copy of an attempt whose author was named later": named, "the bridge": byBridge} {
		for _, reader := range readers {
			message := readsRow(t, request, reader.viewer, "message_deliveries", "message_id = $1::uuid", id)
			comment := readsRow(t, request, reader.viewer, "comment_deliveries", "comment_id = $1::uuid", id)
			if message != reader.reads || comment != reader.reads {
				t.Errorf("by %s: %s reads the message's attempt %t and the comment's %t, want %t for both", way, reader.name, message, comment, reader.reads)
			}
		}
	}

	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	for _, reader := range readers {
		if reads := readsRow(t, request, reader.viewer, "events", "type = 'comment.delivery' and payload ->> 'comment_id' = $1::text", byPass); reads != reader.reads {
			t.Errorf("after the pass and the fill %s reads the event with the error's text %t, want %t", reader.name, reads, reader.reads)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comment_deliveries"})
}

// TestAnAttemptWaitsForTheKeysOfItsComment: an attempt that is stored while its comment still has a key to get must not look
// whole, since no walk comes back to a row that does. The copy names no author, so the stamp takes the message's. The control
// drops the null that says that a key is missing.
func TestAnAttemptWaitsForTheKeysOfItsComment(t *testing.T) {
	t.Parallel()
	const stamp, keepsNull = "public.comment_deliveries_row_security_stamp()", "array_remove(twin.copied_project_keys, null) end) project order by project"
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("null dropped %t", dropped), func(t *testing.T) {
			t.Parallel()
			database, request := openDirectPostStore(t)
			if dropped {
				editStoredFunction(t, database, "control: the null is dropped", functionEdit{stamp, keepsNull, "array_remove(twin.copied_project_keys, null) end) project where project is not null order by project"})
			}
			hidden := agentPost{author: carolWrites, session: agentOfPrivate, body: "Hidden words."}.storeAs(t, database.Pool, nil, "messages")
			quoting := agentPost{author: carolWrites, session: agentOfPublic, body: "Words.", answers: hidden, quotes: true}.storeAs(t, database.Pool, nil, "messages")
			failAttempt(t, database, quoting, `{"kind":"session","id":"`+agentOfPublic+`"}`)
			storeWithoutKeys(t, database, `update message_deliveries set copied_project_keys = '{DIRPUB}' where message_id = $1::uuid`, quoting)
			changeRow(t, database, copyAllMessagesForTest[0])
			storeWithoutKeys(t, database, `update comments set target_project_keys = null where id = $1::uuid`, quoting)
			changeRow(t, database, strings.Replace(copyAllMessagesForTest[1], "d.error, d.error_author from", "d.error, null from", 1))
			if waits := countRowSecurityRows(t, database, "comment_deliveries", RowSecurityClasses.unfilledRow("comment_deliveries", "t")) == 1; waits == dropped {
				t.Errorf("the attempt waits for its comment's keys: %t, want %t", waits, !dropped)
			}
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{table: "comments"}, {table: "comment_deliveries"}}); err != nil {
				t.Fatal(err)
			}
			outsider := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}
			if post := readsRow(t, request, outsider, "comments", "id = $1::uuid", quoting); post {
				t.Error("an outsider reads the post that quotes a private project, so the attempt has nothing to wait for")
			}
			if attempt := readsRow(t, request, outsider, "comment_deliveries", "comment_id = $1::uuid", quoting); attempt != dropped {
				t.Errorf("after the walk an outsider reads the attempt of that post: %t, want %t", attempt, dropped)
			}
		})
	}
}

// TestACopiedPostIsForItsPartiesAtOnce: once the rules are on, no key fill comes by any more. So the statement that makes a
// comment from a message has to give the comment, its attempt and its broadcast their readers, and so has each event about it.
// A broadcast's own row is its sender's: the agent reads its copy. The control takes the stamp away, and then an outsider reads
// the post.
func TestACopiedPostIsForItsPartiesAtOnce(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	writer := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIROTHER', 'direct other', 'alice', 'private', 'alice')`)
	broadcastWith, before := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate, "messages")
	failAttempt(t, database, before, "")
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range copyAllMessagesForTest {
		changeRow(t, database, statement)
	}
	changeRow(t, database, messageBridgeForTest)
	broadcastNew, written := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate, "messages")
	failAttempt(t, database, written, `{"kind":"session","id":"`+agentOfPrivate+`"}`)
	broadcastOwn, own := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate, "comments")

	about := func(id string) {
		t.Helper()
		changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('comment.edited', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text, 'body', 'Words.'), false, 1)`, id)
		changeRow(t, database, `insert into events (type, actor, payload, notify, seq) select 'comment.delivery', '{"kind":"system","id":"dispatch-outbox"}',
			jsonb_build_object('comment_id', comment_id, 'attempt', attempt, 'target', target, 'state', state, 'error', error), false, 1 from comment_deliveries where comment_id = $1::uuid`, id)
	}
	about(before)
	about(written)
	changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('comment.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text, 'body', 'Words.'), false, 1)`, own)

	const post, attempt, edited, delivery, created = "id = $1::uuid", "comment_id = $1::uuid", "type = 'comment.edited' and payload ->> 'id' = $1::text",
		"type = 'comment.delivery' and payload ->> 'comment_id' = $1::text", "type = 'comment.created' and payload ->> 'id' = $1::text"
	parties := map[string]Viewer{"the writer": *writer, "the agent": {Session: agentOfPrivate, HeldTo: directPrivate, Sees: []string{directPrivate}}}
	outsider, everything := Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}, readerOfEveryProject(t, database)
	for _, row := range []struct {
		what, table, where, id string
		unknown                bool
	}{
		{"the post copied from before", "comments", post, before, false},
		{"its edit", "events", edited, before, false},
		{"its broadcast", "broadcasts", post, broadcastWith, false},
		{"its attempt, with an error of an unknown author", "comment_deliveries", attempt, before, true},
		{"the event of that attempt", "events", delivery, before, true},
		{"the post written new", "comments", post, written, false},
		{"its edit", "events", edited, written, false},
		{"its broadcast", "broadcasts", post, broadcastNew, false},
		{"its attempt, with the agent's own error", "comment_deliveries", attempt, written, false},
		{"the event of that attempt", "events", delivery, written, false},
		{"the post that never was a message", "comments", post, own, false},
		{"its first event", "events", created, own, false},
		{"its broadcast", "broadcasts", post, broadcastOwn, false},
	} {
		for name, party := range parties {
			want := !row.unknown && (row.table != "broadcasts" || name == "the writer")
			if reads := readsRow(t, request, party, row.table, row.where, row.id); reads != want {
				t.Errorf("%s reads %s of %s: %t, want %t", name, row.what, row.id, reads, want)
			}
		}
		if readsRow(t, request, outsider, row.table, row.where, row.id) {
			t.Errorf("a full member who is no party reads %s of %s", row.what, row.id)
		}
		if !readsRow(t, request, everything, row.table, row.where, row.id) {
			t.Errorf("a reader of every project does not read %s of %s", row.what, row.id)
		}
	}

	changeRow(t, database, `alter table messages disable trigger write_comment_of_message`)
	changeRow(t, database, `drop trigger zz_row_security_stamp_direct on comments`)
	_, bare := storeBroadcast(t, request, writer, carolWrites, agentOfPrivate, "messages")
	changeRow(t, database, copyMessagesForTest, bare)
	if !readsRow(t, request, outsider, "comments", post, bare) {
		t.Error("control: without the stamp the outsider does not read the copied post either, so this test asks nothing of it")
	}
}

// TestTheCopyOfMessagesLeavesNoPostWithoutItsKeys: the copy runs once beside a key fill that has yet to reach the messages, in a
// transaction that stays open, and once after the fill has ended. The walk over comments does not end beside the open copy, whose
// rows it cannot see. Each comment then has all that its message has, and the last step of the direct posts ends although not
// every message has its comment. The control gives a comment keys although its message has none yet.
func TestTheCopyOfMessagesLeavesNoPostWithoutItsKeys(t *testing.T) {
	t.Parallel()
	const stamp = "public.comments_direct_row_security_stamp()"
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprintf("the comment waits for its message %t", waits), func(t *testing.T) {
			t.Parallel()
			database, request := openDirectPostStore(t)
			if !waits {
				editStoredFunction(t, database, "control: no comment waits", functionEdit{stamp, "if found and not exists (select from public.key_fills fill", "if false and not exists (select from public.key_fills fill"})
			}
			changeRow(t, database, `delete from key_fills`)
			changeRow(t, database, `insert into key_fills (table_name) values ('direct_posts')`)
			posts := func() []string {
				t.Helper()
				everything := &Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
				hidden := agentPost{author: carolWrites, session: agentOfPrivate, body: "Hidden words."}.storeAs(t, request, everything, "messages")
				quoting := agentPost{author: carolWrites, session: agentOfPublic, body: "Words.", answers: hidden, quotes: true}.storeAs(t, request, everything, "messages")
				_, copied := storeBroadcast(t, request, everything, carolWrites, agentOfPrivate, "messages")
				onToken := messageToUnplaced(t, request)
				fromOutside := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, request, onAProjectsToken, "messages")
				failAttempt(t, database, hidden, `{"kind":"session","id":"`+agentOfPrivate+`"}`)
				failAttempt(t, database, copied, "")
				return []string{hidden, quoting, copied, onToken, fromOutside}
			}
			copyAll := func(exec func(context.Context, string, ...any) (pgconn.CommandTag, error)) {
				t.Helper()
				for _, statement := range copyAllMessagesForTest {
					if _, err := exec(t.Context(), statement); err != nil {
						t.Fatalf("copy the messages: %v", err)
					}
				}
			}
			wantKeys := func(when string) {
				t.Helper()
				for _, table := range []string{"comments", "comment_deliveries", "comment_mentions", "broadcasts"} {
					if left := countRowSecurityRows(t, database, table, RowSecurityClasses.unfilledRow(table, "t")); left != 0 {
						t.Errorf("%s %d rows of %s have no keys", when, left, table)
					}
				}
			}
			ended := func(step string) (done bool) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from key_fills where table_name = $1 and done_at is not null)`, step).Scan(&done); err != nil {
					t.Fatal(err)
				}
				return done
			}

			early := posts()
			storeWithoutKeys(t, database, `update messages set project_key = null, owner = null, parties = null, target_project_keys = null`)
			storeWithoutKeys(t, database, `update message_deliveries set project_key = null, owner = null, parties = null, target_project_keys = null`)
			copyMovedPostWriters(t, database, 0)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context()))
			copyAll(tx.Exec)
			beside, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			if err := database.fillKeys(beside, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err == nil || ended("comments") {
				t.Errorf("beside the open copy the key fill gives %v and has ended the walk over comments: %t, want it to wait", err, ended("comments"))
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatal(err)
			}
			wantKeys("after the fill")
			if !waits {
				if comment, message := keysHeldIn(t, database, "comments", "id = $1::uuid", early[4]), keysHeldIn(t, database, "messages", "id = $1::uuid", early[4]); comment == message {
					t.Errorf("the comment has its message's keys all the same, %s: the messages of this test tell nothing", comment)
				}
				return
			}
			for _, id := range early {
				requireMessagesKeys(t, database, "copied beside the fill", id)
			}
			requireDirectPostsStep(t, database, "after a fill beside the copy", true)

			late := posts()
			copyAll(database.Pool.Exec)
			wantKeys("after a copy behind the fill")
			for _, id := range late {
				requireMessagesKeys(t, database, "copied after the fill", id)
			}
			requireDirectPostsStep(t, database, "after a copy behind the fill", true)

			changeRow(t, database, messageBridgeForTest)
			olderServer := agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.storeAs(t, database.Pool, nil, "messages")
			failAttempt(t, database, olderServer, "")
			wantKeys("after a message of a server from before, whose request says nothing of its reader,")
			requireMessagesKeys(t, database, "made from the message of a server from before", olderServer)
			copyMovedPostWriters(t, database, 0)
			requireDirectPostsStep(t, database, "after that message", true)
			requireRowSecurityExpectedKeys(t, database, []string{"comments", "comment_deliveries", "comment_mentions", "broadcasts"})
		})
	}
}

var stepsNamedByFile = regexp.MustCompile(`(?:array\[|table_name in \()([^])]*)`)

// TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt: the file is written once, and the steps follow the registry.
func TestTheMigrationOfDirectPostsBeginsEachStepThatNeedsIt(t *testing.T) {
	t.Parallel()
	file := directPostMigration(t, "direct_posts_fill")
	var named []string
	for _, found := range stepsNamedByFile.FindAllStringSubmatch(file, -1) {
		named = append(named, found[1])
	}
	var sources []string
	for _, table := range RowSecurityClasses {
		for _, twin := range []string{table.WriterFactsFrom, table.ErrorAuthorFrom} {
			if twin != "" {
				sources = append(sources, withErrorSteps(twin)...)
			}
		}
	}
	slices.Sort(sources)
	if want := []string{QuoteLiterals(slices.Compact(sources)), QuoteLiterals(RowSecurityClasses.stepsThatBeginAgain())}; !slices.Equal(named, want) {
		t.Errorf("the file names the steps %q, want those of the messages and then those that begin again, %q", named, want)
	}
}
