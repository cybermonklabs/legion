package api

import "log/slog"

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// unreadReplies is the base's read of a session's unread replies: a message table after a comma of
// a from list.
func unreadReplies(t tx) {
	t.Exec("select r.reply_id from user_agent_reply_read, messages, user_agent_read where true") // want `^messagetables: internal/dispatch/api/refused\.go: unreadReplies names a message table or a column that names a message, "from user_agent_reply_read, messages", in "select r\.reply_id from user_agent_reply_read, messages, user_agent_read where true"\. every stored message is a comment with the same id, which the migrations' triggers keep the message tables equal to: read and write the comment side, or, for a reader of the base release that its own change has not moved yet, name it in messagetables\.Allowed$`
}

// keywords names each message table after each keyword that names a table, in capitals across
// lines, qualified by its schema, quoted, and after only.
func keywords(t tx) {
	t.Exec("SELECT id\n\t\tFROM Messages\n\t\tWHERE id = $1")                                // want `^messagetables: internal/dispatch/api/refused\.go: keywords names a message table .*"from messages"`
	t.Exec("select 1 from comments c join message_deliveries d on d.attempt = 1")            // want `keywords names a message table .*"join message_deliveries"`
	t.Exec("insert into public.message_blocks (block_id) values ($1)")                       // want `keywords names a message table .*"into public\.message_blocks"`
	t.Exec("update only message_block_state set owed_at = now()")                            // want `keywords names a message table .*"update only message_block_state"`
	t.Exec("alter table message_block_refs add column x int")                                // want `keywords names a message table .*"table message_block_refs"`
	t.Exec("alter table x add foreign key (y) references \"messages\" (id)")                 // want `keywords names a message table .*"references \\"messages\\""`
	t.Exec("delete from x using message_send_request_keys k where k.send_request_key = x.k") // want `keywords names a message table .*"using message_send_request_keys"`
	t.Exec("delete from user_agent_thread_dismissed where login = $1")                       // want `keywords names a message table .*"from user_agent_thread_dismissed"`
}

// columns names a column that names a message qualified by an alias, and a column of messages
// qualified by the table's name.
func columns(t tx) {
	t.Exec("select 1 from going_request_posts p where p.message_id = $1")           // want `columns names a message table or a column .*"p\.message_id"`
	t.Exec("select 1 from ask_rewrites r join asks a on a.id = r.question_message") // want `columns names a message table or a column .*"r\.question_message"`
	t.Exec("select 1 where exists (select messages.target)")                        // want `columns names a message table or a column .*"messages\.target"`
}

// markAsked is the base's record of a rewrite's side question (api/ask_rewrite.go): a bare
// question_message in a statement on ask_rewrites.
func markAsked(t tx, ask, run, message string) {
	t.Exec(`update ask_rewrites set question_message = $3 where ask_id = $1 and run = $2`, ask, run, message) // want `markAsked names a message table or a column .*"question_message", in "update ask_rewrites set question_message = \$3`
}

// recordGoingPosts is the base's record of a going request's posts (api/going.go): a bare
// message_id in a statement on going_request_posts.
func recordGoingPosts(t tx) {
	t.Exec("\n\t\tinsert into going_request_posts (request_id, comment_id, message_id)\n\t\tselect $1, c, m from unnest($2::uuid[], $3::uuid[]) as p(c, m)") // want `recordGoingPosts names a message table or a column .*"message_id", in " insert into going_request_posts \(request_id, comment_id, message_id\)`
	t.Exec("update outbox_role_undelivered_notes set posted_at = now(), message_id = $3::uuid where role = $2")                                              // want `recordGoingPosts names a message table or a column .*"message_id"`
	t.Exec("insert into post_body_history (message_id, body, edited_by) values ($1, $2, $3)")                                                                // want `recordGoingPosts names a message table or a column .*"message_id"`
}

// recordNamedPeople is the base's record of the people a post names (inbox/mentions.go): a bare
// message_id in a statement on item_person_mentions.
func recordNamedPeople(t tx) {
	t.Exec("insert into item_person_mentions (comment_id, ask_id, message_id, login, writer) select $1, $2, $3, $4, $5") // want `recordNamedPeople names a message table or a column .*"message_id", in "insert into item_person_mentions`
}

// selectHead and selectTail split a read between two constants, which the fold joins.
const (
	selectHead = "select id fr"
	selectTail = "om messages where id = $1"
)

// splitRead runs the read the two constants make.
func splitRead(t tx) {
	t.Exec(selectHead + selectTail) // want `splitRead names a message table .*"from messages"`
}

// messagesRead is a read outside any function, judged where its value is written, once.
var messagesRead = "select body from messages where id = $1" // want `refused\.go: messagesRead names a message table .*"from messages"`

// pendingAttempts is the base's builder of a table's pending attempts (api/post_history.go): a
// string whose whole value is a message table's name, which the builder takes as its table.
type pendingAttempts struct {
	table, owner string
}

func messageAttemptsRead() pendingAttempts {
	return pendingAttempts{
		table: "message_deliveries", owner: "message_id", // want `messageAttemptsRead names the message table "message_deliveries" as a string, which a builder of SQL takes as a table's name\. every stored message`
	}
}

// intentClaimMirrorSQL is the relay's claim builder (api/relay_message_intent.go), which takes its
// attempt table's name.
func intentClaimMirrorSQL(table, alias string) string {
	return "update " + table + " set claimed_at = now()"
}

// messageIntentClaimSQL is the relay's claim of a message attempt, built outside any function.
var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries", "") // want `messageIntentClaimSQL names the message table "message_deliveries" as a string`

// standing and kept are the past-time search's builders (api/search_as_of.go), each of which takes
// a post's table among its arguments, in a + chain the table's name alone does not make a match of.
func standing(kind, table string) string             { return kind + table }
func kept(kind, columns, table, alias string) string { return kind + columns + table + alias }

func searchAsOf() string {
	return `select 1 ` + standing("message", "messages") + ` union all ` + // want `searchAsOf names the message table "messages" as a string`
		kept("message", "m.id, m.issue_key, null::uuid, m.created_at", "messages", "m") // want `searchAsOf names the message table "messages" as a string`
}

// itemTables is the item kinds' storage (refs/item_blocks.go), which names the message tables a
// builder of the block index reads.
type itemTables struct {
	items, blocks, item, state, refs string
}

func (kind itemKind) tables() itemTables {
	return itemTables{items: "messages", blocks: "message_blocks", item: "message_id", state: "message_block_state", refs: "message_block_refs"} // want `itemKind\.tables names the message table "messages"` `itemKind\.tables names the message table "message_blocks"` `itemKind\.tables names the message table "message_block_state"` `itemKind\.tables names the message table "message_block_refs"`
}

type itemKind string

// messagesTable is a table's name held as a constant, judged where it is written.
const messagesTable = "messages" // want `refused\.go: messagesTable names the message table "messages" as a string`

// claimAttempts hands a message table's name to a builder of SQL beside a log that names it as an
// attribute's value: only a log attribute's key names no table.
func claimAttempts(log *slog.Logger) string {
	log.Info("claiming attempts", "table", "messages") // want `claimAttempts names the message table "messages" as a string`
	return intentClaimMirrorSQL("messages", "m")       // want `claimAttempts names the message table "messages" as a string`
}
