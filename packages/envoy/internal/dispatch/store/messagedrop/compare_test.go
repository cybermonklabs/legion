package messagedrop_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
)

var schemas = map[string]func(*testing.T, string) *store.Store{"before the migration": released, "after the migration": migrated}

func compare(t *testing.T, database *store.Store, changes ...string) messagedrop.Comparison {
	t.Helper()
	var comparison messagedrop.Comparison
	inReplica(t, database, func(tx pgx.Tx) {
		for _, change := range changes {
			if changed, err := tx.Exec(t.Context(), change); err != nil || changed.RowsAffected() == 0 {
				t.Fatalf("%s: %d rows, %v", change, changed.RowsAffected(), err)
			}
		}
		var err error
		if comparison, err = messagedrop.Compare(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
	})
	return comparison
}

func forPost(changes []string, id string) []string {
	written := make([]string, len(changes))
	for index, change := range changes {
		written[index] = strings.ReplaceAll(change, "$1", "'"+id+"'")
	}
	return written
}

func idOf(t *testing.T, database *store.Store, message string) string {
	t.Helper()
	return read[string](t, database, `select id::text from messages where `+message)
}

func TestEachDifferenceIsFoundByItsMessage(t *testing.T) {
	t.Parallel()
	for schema, open := range schemas {
		for _, file := range []string{"release_one_rows.sql", "fill_in_events.sql", "fill_ended.sql"} {
			t.Run(schema+", "+file, func(t *testing.T) {
				t.Parallel()
				database := open(t, file)
				whole := messagedrop.Comparison{Messages: 44, Attempts: 19, Dismissals: 1}
				if got := compare(t, database); !reflect.DeepEqual(got, whole) {
					t.Errorf("rows that nobody changed give %+v, want %+v", got, whole)
				}
				text, attempt, fact := idOf(t, database, `body = 'The first post.'`), idOf(t, database, `body = 'A message to a session on the issue.'`), idOf(t, database, `body = 'To an agent that changes its project.'`)
				want := whole
				want.Differences = []messagedrop.Difference{{Message: text, Reason: "text"}, {Message: fact, Reason: "facts"}, {Message: attempt, Reason: "attempt"}}
				if got := compare(t, database,
					`update comments set body = '' where id = '`+text+`'`,
					`delete from comment_deliveries where attempt = 3 and comment_id = '`+attempt+`'`,
					`update comments set recipient_project = null where id = '`+fact+`'`,
				); !reflect.DeepEqual(got, want) {
					t.Errorf("three faults give %+v, want %+v", got, want)
				}
			})
		}
	}
	for schema, open := range schemas {
		t.Run(schema+", what the comment side does by itself", func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			for _, act := range acts {
				id := idOf(t, database, act.post)
				var want []messagedrop.Difference
				if act.differs != "" {
					want = []messagedrop.Difference{{Message: id, Reason: act.differs}}
				}
				if got := compare(t, database, forPost(act.changes, id)...).Differences; !slices.Equal(got, want) {
					t.Errorf("%s: the comparison names %v, want %v", act.name, got, want)
				}
			}
		})
	}
}

const (
	keepText   = `insert into post_body_history (comment_id, body, edited_by, edited_at) select id, body, author, now() from comments where id = $1`
	editText   = `update comments set body = 'Later words.', edited_at = now() where id = $1`
	deleteText = `update comments set body = '', deleted_at = now(), deleted_by = author where id = $1`

	failedPost   = `body = 'To an agent that changes its project.'`
	answeredPost = `body = 'A direct message.'`
	waitingPost  = `body = 'Waits for its keys.'`
	quotingPost  = `body = 'That block says it.'`

	nameSecondBlock    = `update messages set replies_to_block = (select node_id from message_blocks where block_id = 'b2') where id = $1`
	nameSameBlock      = `update comments set replies_to_block = (select node_id from comment_blocks where block_id = 'b2') where id = $1`
	editBlocks         = `update comments set edited_at = now() where id = (select comment_id from comment_blocks where block_id = 'b2')`
	messageBlocksAfter = `update message_blocks held set text_sha256 = encode(sha256(own.words::bytea), 'hex'), position = own.position, removed_at = case when own.position is null then held.changed_at end from (values %s) own (block_id, words, position) where held.block_id = own.block_id`
	textsOfBlocks      = `insert into comment_block_texts (comment_id, block_id, revision, text) select message_id, own.* from (select distinct message_id from message_blocks) post cross join (values %s) own (block_id, revision, words)`
)

var acts = []struct {
	name, post string
	changes    []string
	differs    string
}{
	{"an edit keeps the older text", `body = 'The first post.'`, []string{keepText, editText}, ""},
	{"an edit loses the older text", `body = 'The first post.'`, []string{editText}, "text"},
	{"a text changed without an edit", `body = 'The first post.'`, []string{keepText, `update comments set body = 'Other words.' where id = $1`}, "text"},
	{"a delete keeps the text", `body = 'The first post.'`, []string{keepText, deleteText}, ""},
	{"a delete loses the text", `body = 'The first post.'`, []string{deleteText}, "text"},

	{"a failed attempt is sent after all", failedPost, []string{`update comment_deliveries set state = 'sent', error = null, error_author = null, session_id = 's-later', envelope_id = 'later', claimed_at = now(), copied_project_keys = '{}' where comment_id = $1`}, ""},
	{"an ended attempt waits again", failedPost, []string{`update comment_deliveries set state = 'pending' where comment_id = $1`}, "attempt"},
	{"a sent attempt is answered by a later session", `body = 'A message whose target names no session or role.'`, []string{`update comment_deliveries set session_id = 's-later', claimed_at = null, reply_id = comment_id where comment_id = $1`}, ""},
	{"a sent attempt is taken by a later session", `body = 'A message whose target names no session or role.'`, []string{`update comment_deliveries set session_id = 's-later', accepted_at = now(), accepted_as = 'user_turn' where comment_id = $1`}, ""},
	{"a sent attempt has another session and nobody took it", `body = 'A message whose target names no session or role.'`, []string{`update comment_deliveries set session_id = 's-later' where comment_id = $1`}, "attempt's values"},
	{"an attempt names no session beside the one of its target", failedPost, []string{`update comment_deliveries set session_id = null where comment_id = $1`}, ""},

	{"only the comment knows who wrote an error that the fill marked", failedPost, []string{`update message_deliveries set error_author = null, copied_project_keys = '{HIDDEN,*}' where message_id = $1`}, ""},
	{"nobody knows who wrote an error that the fill marked", failedPost, []string{
		`update message_deliveries set error_author = null, copied_project_keys = '{HIDDEN,*}' where message_id = $1`, `update comment_deliveries set error_author = null where comment_id = $1`}, "error's author"},
	{"somebody unknown wrote an earlier error", failedPost, []string{`update message_deliveries set copied_project_keys = '{HIDDEN,*}' where message_id = $1`}, "error's author"},

	{"a dismissal ends", `id = (select message_id from user_agent_thread_dismissed)`, []string{`delete from user_agent_comment_thread_dismissed where comment_id = $1`}, ""},
	{"a later dismissal", `id = (select message_id from user_agent_thread_dismissed)`, []string{`update user_agent_comment_thread_dismissed set dismissed_at = now() where comment_id = $1`}, ""},

	{"a rewrite begins again", `id = (select question_message from ask_rewrites)`, []string{`update ask_rewrites set question_comment = null, started_at = now() where question_message = $1`}, ""},
	{"a rewrite loses its question", `id = (select question_message from ask_rewrites)`, []string{`update ask_rewrites set question_comment = null where question_message = $1`}, "question of a rewrite"},

	{"another fact about a post on an issue", `body = 'A message whose target names no session or role.'`, []string{`update comments set recipient_project = 'HIDDEN', writer_origin = 'owner' where id = $1`}, ""},
	{"the comment of a message that says nothing yet", answeredPost, []string{`update comments set writer_project = 'MOVED', writer_recorded = true, writer_project_known = true, writer_origin = 'credential', recipient_project = 'MOVED', recipient_decided = 'seen' where id = $1`}, ""},
	{"the recipient of a message that waits", waitingPost, []string{`update comments set recipient_person = 'alice' where id = $1`}, "facts"},
	{"the recipient of a message that waits and says nothing of it", waitingPost, []string{`update messages set recipient_decided = null where id = $1`}, ""},
	{"the writer of a message that waits", waitingPost, []string{`update comments set writer_project = 'HIDDEN' where id = $1`}, "facts"},
	{"the origin of a message that waits", waitingPost, []string{`update comments set writer_origin = 'owner' where id = $1`}, ""},
	{"the unseen conversation of a message that waits", waitingPost, []string{`update messages set writer_origin = 'unseen-session' where id = $1`}, "facts"},
	{"the missing project of a message that waits", waitingPost, []string{`update messages set writer_origin = 'missing-project', writer_project = 'GONE' where id = $1`, `update comments set writer_project = 'GONE' where id = $1`}, "facts"},
	{"an agent had no project, and the comment names one", `body = 'To an agent that has no project yet.'`, []string{
		`update messages set owner = 'person:carol', target_project_keys = '{}' where id = $1`, `update comments set recipient_project = 'MOVED' where id = $1`}, "facts"},

	{"a reply names a paragraph by the same number", quotingPost, []string{nameSecondBlock, nameSameBlock}, ""},
	{"a reply names a paragraph by a corrected number", quotingPost, []string{nameSecondBlock, nameSameBlock,
		`update comment_blocks set text_sha256 = 'sha-b2' where block_id = 'b1'`, `update comments set replies_to_block = regexp_replace(replies_to_block, 'b2$', 'b1') where id = $1`}, ""},
	{"the number that a reply names has other words", quotingPost, []string{nameSecondBlock, nameSameBlock, `update comment_blocks set text_sha256 = 'sha-b3' where block_id = 'b2'`}, "paragraph"},
	{"an edit changes the paragraph that a reply names", quotingPost, []string{nameSecondBlock, nameSameBlock, editBlocks,
		fmt.Sprintf(messageBlocksAfter, `('b1', 'One.', 0), ('b2', 'Two.', 1)`), fmt.Sprintf(textsOfBlocks, `('b1', 1, 'One.'), ('b2', 1, 'Two.'), ('b2', 2, 'Two, later.')`)}, ""},
	{"an edit follows a number that another paragraph got", quotingPost, []string{nameSecondBlock, nameSameBlock, editBlocks,
		fmt.Sprintf(messageBlocksAfter, `('b1', 'One.', 0), ('b2', 'Two.', null), ('b3', 'Lanterns.', 1)`),
		fmt.Sprintf(textsOfBlocks, `('b1', 1, 'One.'), ('b2', 1, 'Two.'), ('b2', 2, 'Lanterns.'), ('b1', 3, 'One, later.')`)}, "paragraph"},
	{"a deleted post has the paragraph that a reply names", quotingPost, []string{nameSecondBlock, nameSameBlock, `update comment_blocks set text_sha256 = 'sha-b3' where block_id = 'b2'`,
		strings.ReplaceAll(keepText, "$1", "(select comment_id from comment_blocks where block_id = 'b2')"), strings.ReplaceAll(deleteText, "$1", "(select comment_id from comment_blocks where block_id = 'b2')")}, ""},

	{"an earlier text stands on the message alone", `body = 'The edited text.'`, []string{`delete from post_body_history where comment_id = $1`}, "earlier text"},
	{"a person is named by the message alone", `body = '@alice look at this.'`, []string{`delete from item_person_mentions where comment_id = $1`}, "person named"},
	{"a request posted the message alone", `body = 'A message the going request posted.'`, []string{`delete from going_request_posts where comment_id = $1`}, "going request"},
}
