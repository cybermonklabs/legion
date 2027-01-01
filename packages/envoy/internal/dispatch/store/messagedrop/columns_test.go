package messagedrop_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
)

const (
	keyedPost    = `body = 'A keyed message.'`
	commandPost  = `body = '/compact'`
	roleLessPost = `body = 'A message whose target names no session or role.'`
	sentAgain    = `body = 'A message to a session on the issue.'`
	deletedPost  = `deleted_at is not null`
	editedPost   = `body = 'The edited text.'`
	answerPost   = `body = 'Its answer.'`
	deepAnswer   = `body = 'A reply that answers the reply.'`
	oneBroadcast = `body = 'A broadcast.' and target = 'session:s-moved-one'`
	dismissed    = `id = (select message_id from user_agent_thread_dismissed)`
)

// counterparts has, for each column of a message table that the comment side holds too, changes of the comment side. The comparison
// names the post, with this reason, after each of them.
var counterparts = map[string][]struct {
	post    string
	changes []string
	differs string
}{
	"messages.id":         {{keyedPost, []string{`delete from comments where id = $1`}, "no comment"}},
	"messages.author":     {{keyedPost, []string{`update comments set author = '{"kind": "user", "id": "bob"}' where id = $1`}, "author"}},
	"messages.created_at": {{keyedPost, []string{`update comments set created_at = created_at + interval '1 microsecond' where id = $1`}, "time"}},
	"messages.edited_at":  {{editedPost, []string{`update comments set edited_at = null where id = $1`}, "time"}},
	"messages.body":       {{keyedPost, []string{`update comments set body = body || ' ' where id = $1`}, "text"}},
	"messages.deleted_at": {{deletedPost, []string{`update comments set deleted_at = null where id = $1`}, "deletion"}},
	"messages.deleted_by": {{deletedPost, []string{`update comments set deleted_by = null where id = $1`}, "deletion"}},
	"messages.issue_key":  {{keyedPost, []string{`update comments set issue_key = 'MOVED-2' where id = $1`}, "issue"}},
	"messages.in_reply_to": {
		{deepAnswer, []string{`update comments set answers = reply_to where id = $1`}, "thread"},
		{deepAnswer, []string{`update comments set reply_to = answers where id = $1`}, "thread"},
	},
	"messages.target": {
		{answeredPost, []string{`update comments set direct_session_id = 's-other' where id = $1`}, "conversation"},
		{answeredPost, []string{`delete from comment_mentions where comment_id = $1`}, "recipient"},
		{answerPost, []string{`update comments set answer_target = null where id = $1`}, "recipient"},
	},
	"messages.broadcast_id":          {{oneBroadcast, []string{`update comments set broadcast_id = id where id = $1`}, "broadcast"}},
	"messages.broadcast_position":    {{oneBroadcast, []string{`update comments set broadcast_position = broadcast_position + 1 where id = $1`}, "broadcast"}},
	"messages.replies_to_quote":      {{quotingPost, []string{`update comments set replies_to_quote = 'Other words.' where id = $1`}, "quote"}},
	"messages.replies_to_occurrence": {{quotingPost, []string{`update comments set replies_to_occurrence = 7 where id = $1`}, "quote"}},
	"messages.replies_to_block":      {{quotingPost, []string{nameSecondBlock}, "paragraph"}},
	"messages.writer_project":        {{failedPost, []string{`update comments set writer_project = 'OTHER' where id = $1`}, "facts"}},
	"messages.writer_person":         {{failedPost, []string{`update comments set writer_person = 'other' where id = $1`}, "facts"}},
	"messages.writer_recorded":       {{failedPost, []string{`update comments set writer_recorded = writer_recorded is not true where id = $1`}, "facts"}},
	"messages.writer_project_known":  {{failedPost, []string{`update comments set writer_project_known = writer_project_known is not true where id = $1`}, "facts"}},
	"messages.writer_origin":         {{failedPost, []string{`update comments set writer_origin = 'other' where id = $1`}, "facts"}},
	"messages.recipient_project":     {{failedPost, []string{`update comments set recipient_project = null where id = $1`}, "facts"}},
	"messages.recipient_person":      {{failedPost, []string{`update comments set recipient_person = 'other' where id = $1`}, "facts"}},
	"messages.recipient_decided":     {{failedPost, []string{`update comments set recipient_decided = 'other' where id = $1`}, "facts"}},

	"message_deliveries.message_id":   {{failedPost, []string{`delete from comment_deliveries where comment_id = $1`}, "attempt"}},
	"message_deliveries.attempt":      {{sentAgain, []string{`update comment_deliveries set attempt = 9 where attempt = 6 and comment_id = $1`}, "attempt"}},
	"message_deliveries.created_at":   {{failedPost, []string{`update comment_deliveries set created_at = now() where comment_id = $1`}, "attempt"}},
	"message_deliveries.requested_by": {{failedPost, []string{`update comment_deliveries set requested_by = null where comment_id = $1`}, "attempt"}},
	"message_deliveries.state":        {{failedPost, []string{`update comment_deliveries set state = 'pending' where comment_id = $1`}, "attempt"}},
	"message_deliveries.delivery":     {{failedPost, []string{`update comment_deliveries set delivery = 'steer' where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.duplicate":    {{failedPost, []string{`update comment_deliveries set duplicate = true where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.session_id":   {{roleLessPost, []string{`update comment_deliveries set session_id = 's-other' where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.envelope_id":  {{answeredPost, []string{`update comment_deliveries set envelope_id = 'other' where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.error":        {{failedPost, []string{`update comment_deliveries set error = 'Other words.' where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.reply_id":     {{answeredPost, []string{`update comment_deliveries set reply_id = comment_id where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.claimed_at":   {{failedPost, []string{`update message_deliveries set claimed_at = created_at where message_id = $1`}, "attempt's values"}},
	"message_deliveries.accepted_at":  {{commandPost, []string{`update comment_deliveries set accepted_at = now() where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.accepted_as": {{sentAgain, []string{
		`update comment_deliveries set accepted_at = null, accepted_as = null where attempt = 5 and comment_id = $1`}, "attempt's values"}},
	"message_deliveries.urgency": {{sentAgain, []string{`update comment_deliveries set urgency = 'low' where attempt = 3 and comment_id = $1`}, "attempt's values"}},
	"message_deliveries.connected_only": {{sentAgain, []string{
		`update comment_deliveries set connected_only = null where attempt = 1 and comment_id = $1`}, "attempt's values"}},
	"message_deliveries.withdrawn_at":       {{failedPost, []string{`update message_deliveries set withdrawn_at = created_at where message_id = $1`}, "attempt's values"}},
	"message_deliveries.command_outcome":    {{commandPost, []string{`update comment_deliveries set command_outcome = 'refused' where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.command_outcome_at": {{commandPost, []string{`update comment_deliveries set command_outcome_at = now() where comment_id = $1`}, "attempt's values"}},
	"message_deliveries.error_author": {{failedPost, []string{
		`update comment_deliveries set error_author = '{"kind": "session", "id": "s-other"}' where comment_id = $1`}, "error's author"}},
	"message_deliveries.copied_project_keys": {{failedPost, []string{`update comment_deliveries set copied_project_keys = '{}' where comment_id = $1`}, "error's author"}},

	"message_blocks.node_id": {{quotingPost, []string{nameSecondBlock, nameSameBlock,
		`update comments set replies_to_block = (select node_id from comment_blocks where block_id = 'b1') where id = $1`}, "paragraph"}},
	"message_blocks.text_sha256": {{quotingPost, []string{nameSecondBlock, nameSameBlock, `update comment_blocks set text_sha256 = 'other' where block_id = 'b2'`}, "paragraph"}},

	"user_agent_thread_dismissed.dismissed_at": {{dismissed, []string{
		`update user_agent_comment_thread_dismissed set dismissed_at = dismissed_at - interval '1 second' where comment_id = $1`}, "dismissal"}},

	"message_send_request_keys.message_id":       {{keyedPost, []string{`delete from comment_send_request_keys where comment_id = $1`}, "send request key"}},
	"message_send_request_keys.send_request_key": {{keyedPost, []string{`update comment_send_request_keys set send_request_key = 'other' where comment_id = $1`}, "send request key"}},
}

const keyColumns = ` project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties`

// withoutCounterpart has the other columns, by the reason that each has none.
var withoutCounterpart = []struct{ reason, table, columns string }{
	{"the rules work the keys of a comment out from the comment", "messages", keyColumns + " writer_decides"},
	{"the rules work the keys of a comment out from the comment", "message_deliveries", strings.Replace(keyColumns, " copied_project_keys", "", 1)},
	{"the rules work the keys of a comment out from the comment", "message_blocks", keyColumns},
	{"the rules work the keys of a comment out from the comment", "message_block_refs", keyColumns},
	{"the rules work the keys of a comment out from the comment", "message_block_state", keyColumns},
	{"the rules work the keys of a comment out from the comment", "user_agent_thread_dismissed", keyColumns},
	{"the rules work the keys of a comment out from the comment", "message_send_request_keys", keyColumns},
	{"Postgres makes it from the text", "messages", "search"},
	{"the index makes it from the text", "message_blocks", "position type excerpt created_at made_at changed_at removed_at"},
	{"the node's name holds it", "message_blocks", "message_id block_id"},
	{"the index makes it from the text", "message_block_refs", "message_id block_id from_node to_kind to_id kind created_at source_seq"},
	{"it says how far the index of the text is", "message_block_state", "message_id body_sha256 owed_at windows_owed_at"},
	{"a dismissal can end on the comment side", "user_agent_thread_dismissed", "login message_id"},
}

func TestNoColumnOfAMessageIsLeftOut(t *testing.T) {
	t.Parallel()
	for schema, open := range schemas {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := open(t, "release_one_rows.sql")
			var listed []string
			for column := range counterparts {
				listed = append(listed, column)
			}
			for _, columns := range withoutCounterpart {
				for column := range strings.FieldsSeq(columns.columns) {
					listed = append(listed, columns.table+"."+column)
				}
			}
			slices.Sort(listed)
			rows, err := database.Pool.Query(t.Context(), `select (table_name || '.' || column_name) collate "C" from information_schema.columns
				where table_schema = 'public' and table_name = any($1) order by 1`, []string{"messages", "message_deliveries", "message_blocks",
				"message_block_refs", "message_block_state", "user_agent_thread_dismissed", "message_send_request_keys"})
			if err != nil {
				t.Fatal(err)
			}
			columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(listed, columns) {
				t.Errorf("the message tables have the columns\n%v\nand the list has\n%v", columns, listed)
			}
			for column, changes := range counterparts {
				for _, change := range changes {
					id := idOf(t, database, change.post)
					want := []messagedrop.Difference{{Message: id, Reason: change.differs}}
					if got := compare(t, database, forPost(change.changes, id)...).Differences; !slices.Equal(got, want) {
						t.Errorf("%s: after %q the comparison names %v, want %v", column, change.changes[len(change.changes)-1], got, want)
					}
				}
			}
		})
	}
}
