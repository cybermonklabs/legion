package store_test

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mirrorTriggerSort is how a trigger on a table the copy or a mirror function writes behaves under
// the mirroring guard (dispatch.mirroring = 'on').
type mirrorTriggerSort int

const (
	// sortedMirror is a pair function: it returns at once under the guard, and outside it applies
	// the write to the other side and sets the guard back to the value it held.
	sortedMirror mirrorTriggerSort = iota + 1
	// sortedOwed writes or relays an owed record: its function returns under the guard, and the
	// tables it owes on are pairs, whose own mirrors carry the writer's record. A comment of no
	// issue and no document is the exception, for the comment side's reference-queue triggers:
	// main queues a message's references only on an issue, so such a post's message owes none and
	// its queues have no twin (mirror_owed). They are owed on the comment side alone, so the
	// mirror's and the copy's writes of such a comment, made under the guard, owe as its own write
	// does (20261227170021).
	sortedOwed
	// sortedReturns returns under the guard and owes nothing.
	sortedReturns
	// sortedKept runs under the guard as outside it, for its reason.
	sortedKept
)

// mirrorSortedTrigger is the sort of one trigger, named "<table>.<trigger>". fire is a write that
// fires it, on the world mirrorTriggerWorld seeds; owes is the table an owed-record trigger writes;
// effect, for a trigger that returns under the guard, is a read whose answer its write changes
// outside the guard. reason says why a kept trigger runs under the guard.
type mirrorSortedTrigger struct {
	sort   mirrorTriggerSort
	fire   string
	owes   []string
	effect string
	reason string
}

const (
	mirrorFireCommentEdit = `update comments set body = body || ' #b-1' where id = '{post}'`
	mirrorFireComment     = `insert into comments (issue_key, author, body) values ('MOVED-1', '{"kind":"user","id":"alice"}', 'Fresh #b-1.')`
	mirrorFireMessage     = `insert into messages (issue_key, author, body) values ('MOVED-1', '{"kind":"user","id":"alice"}', 'Fresh #b-1.')`
	mirrorFireMessageEdit = `update messages set body = body || ' #b-1' where id = '{post}'`
	mirrorKeepsAMark      = "it marks a moved post's comment or window at its insert, which the mirror's insert needs as the writer's does"
	mirrorKeepsACopy      = "it keeps moved_comment_vectors equal to the marked windows, whichever write, the mirror's among them, changes a window"
	mirrorKeepsSearch     = "a moved post's twin is searched as the post itself is, so its search rows and words follow the mirror's write"
	mirrorKeepsVectors    = "meaning_vectors follows each window and owner, the mirror's writes among them"
	mirrorKeepsWatermark  = "the comment lists' watermarks move on every write of a comment, the mirror's among them"
	mirrorKeepsScopeMarks = "a list's row names the document its comment resolves against, read from the comments above it and the item it quotes, so a write of any of those, the mirror's among them, marks the comments below it"
	mirrorKeepsCoverage   = "the search coverage counts every window, the mirror's among them"
	mirrorKeepsBacklinks  = "the kept backlink count of an ask reads these rows (the base's on both sides, release 1's on the comment side), so the mirror's write of a twin changes what a count reads and marks the ask as the writer's write does; a mark asks the worker to count again, so a second mark costs a recount, never a wrong count"
	mirrorKeepsAddress    = "every attempt's address is checked against its reservation or its twin, the mirror's and the copy's writes among them, since they write addresses too"
	mirrorKeepsTruncate   = "a truncate of a table the kept backlink count reads marks every ask, whoever truncates; no mirror truncates"
)

// mirrorSortedTriggers sorts every trigger on a table the copy or a mirror function writes.
var mirrorSortedTriggers = map[string]mirrorSortedTrigger{
	"messages.messages_mirror":                                                       {sort: sortedMirror},
	"comments.comments_mirror":                                                       {sort: sortedMirror},
	"comment_mentions.comment_mentions_mirror":                                       {sort: sortedMirror},
	"message_deliveries.message_deliveries_mirror":                                   {sort: sortedMirror},
	"comment_deliveries.comment_deliveries_mirror":                                   {sort: sortedMirror},
	"message_blocks.message_blocks_mirror":                                           {sort: sortedMirror},
	"comment_blocks.comment_blocks_mirror":                                           {sort: sortedMirror},
	"message_block_state.message_block_state_mirror":                                 {sort: sortedMirror},
	"comment_block_state.comment_block_state_mirror":                                 {sort: sortedMirror},
	"message_block_refs.message_block_refs_mirror":                                   {sort: sortedMirror},
	"comment_block_refs.comment_block_refs_mirror":                                   {sort: sortedMirror},
	"post_body_history.post_body_history_mirror":                                     {sort: sortedMirror},
	"going_request_posts.going_request_posts_mirror":                                 {sort: sortedMirror},
	"user_agent_thread_dismissed.user_agent_thread_dismissed_mirror":                 {sort: sortedMirror},
	"user_agent_comment_thread_dismissed.user_agent_comment_thread_dismissed_mirror": {sort: sortedMirror},
	"message_send_request_keys.message_send_request_keys_mirror":                     {sort: sortedMirror},
	"comment_send_request_keys.comment_send_request_keys_mirror":                     {sort: sortedMirror},
	"ask_rewrites.ask_rewrites_mirror":                                               {sort: sortedMirror},
	"outbox_role_undelivered_notes.outbox_role_undelivered_notes_mirror":             {sort: sortedMirror},
	"kept_delivery_expiries.kept_delivery_expiries_mirror":                           {sort: sortedMirror},
	"request_keys.request_keys_mirror":                                               {sort: sortedMirror},
	"refs.refs_mirror":                                                               {sort: sortedMirror},
	"user_issue_state.user_issue_state_mirror":                                       {sort: sortedMirror},
	"word_questions.word_questions_mirror":                                           {sort: sortedMirror},
	"block_grammar_owed.block_grammar_owed_mirror":                                   {sort: sortedMirror},
	"refs_decisions_forms_owed.refs_decisions_forms_owed_mirror":                     {sort: sortedMirror},
	"refs_decisions_forms_seed_owed.refs_decisions_forms_seed_owed_mirror":           {sort: sortedMirror},
	"refs_forms_owed.refs_forms_owed_mirror":                                         {sort: sortedMirror},
	"refs_grammar_owed.refs_grammar_owed_mirror":                                     {sort: sortedMirror},
	"refs_result_forms_owed.refs_result_forms_owed_mirror":                           {sort: sortedMirror},
	"refs_store_forms_owed.refs_store_forms_owed_mirror":                             {sort: sortedMirror},
	"refs_one_source_owed.refs_one_source_owed_mirror":                               {sort: sortedMirror},
	"refs_one_source_seed_owed.refs_one_source_seed_owed_mirror":                     {sort: sortedMirror},
	"item_person_mentions.item_person_mentions_mirror":                               {sort: sortedMirror},
	"embeddings.embeddings_mirror":                                                   {sort: sortedMirror},
	"embedding_window_states.embedding_window_states_mirror":                         {sort: sortedMirror},

	"comments.comments_item_blocks_owed":         {sort: sortedOwed, fire: mirrorFireCommentEdit, owes: []string{"comment_block_state"}},
	"comments.comments_block_grammar_owed":       {sort: sortedOwed, fire: mirrorFireCommentEdit, owes: []string{"block_grammar_owed"}},
	"comments.comments_refs_grammar_owed_insert": {sort: sortedOwed, fire: mirrorFireComment, owes: []string{"refs_grammar_owed"}},
	"comments.comments_refs_grammar_owed_update": {sort: sortedOwed, fire: mirrorFireCommentEdit, owes: []string{"refs_grammar_owed"}},
	"comments.comments_refs_forms_owed_insert":   {sort: sortedOwed, fire: mirrorFireComment, owes: []string{"refs_forms_owed"}},
	"comments.comments_refs_forms_owed_update":   {sort: sortedOwed, fire: mirrorFireCommentEdit, owes: []string{"refs_forms_owed"}},
	"messages.messages_item_blocks_owed":         {sort: sortedOwed, fire: mirrorFireMessageEdit, owes: []string{"message_block_state"}},
	"messages.messages_block_grammar_owed":       {sort: sortedOwed, fire: mirrorFireMessage, owes: []string{"block_grammar_owed"}},
	"messages.messages_refs_grammar_owed":        {sort: sortedOwed, fire: mirrorFireMessage, owes: []string{"refs_grammar_owed"}},
	"messages.messages_refs_forms_owed":          {sort: sortedOwed, fire: mirrorFireMessage, owes: []string{"refs_forms_owed"}},
	"comment_block_refs.comment_block_refs_decisions_forms_owed_insert": {sort: sortedOwed, owes: []string{"refs_decisions_forms_owed"},
		fire: `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('{post}', 'b9', 'comment/{post}#b9', 'artifact', 'MOVED/decisions-md')`},
	"comment_block_refs.comment_block_refs_refs_forms_owed_delete": {sort: sortedOwed, owes: []string{"refs_forms_owed"},
		fire: `delete from comment_block_refs where comment_id = '{cited}'`},
	"message_block_refs.message_block_refs_decisions_forms_owed_insert": {sort: sortedOwed, owes: []string{"refs_decisions_forms_owed"},
		fire: `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ('{post}', 'b9', 'message/{post}#b9', 'artifact', 'MOVED/decisions-md')`},
	"message_block_refs.message_block_refs_refs_forms_owed_delete": {sort: sortedOwed, owes: []string{"refs_forms_owed"},
		fire: `delete from message_block_refs where message_id = '{cited}'`},
	"refs.refs_forms_owed_delete": {sort: sortedOwed, owes: []string{"refs_forms_owed"},
		fire: `delete from refs where from_kind = 'message' and from_id = '{citing}'`},
	"refs_forms_owed.refs_forms_owed_decisions_relay": {sort: sortedOwed, owes: []string{"refs_decisions_forms_owed"},
		fire: `delete from refs_forms_owed where kind = 'comment' and id = '{owed}'`},
	"refs_forms_owed.refs_forms_owed_result_relay": {sort: sortedOwed, owes: []string{"refs_result_forms_owed"},
		fire: `delete from refs_forms_owed where kind = 'comment' and id = '{owed}'`},
	"refs_forms_owed.refs_forms_owed_store_relay": {sort: sortedOwed, owes: []string{"refs_store_forms_owed"},
		fire: `delete from refs_forms_owed where kind = 'comment' and id = '{owed}'`},
	"refs_forms_owed.refs_forms_owed_one_source_relay": {sort: sortedOwed, owes: []string{"refs_one_source_owed"},
		fire: `delete from refs_forms_owed where kind = 'comment' and id = '{owed}'`},

	"messages.user_agent_thread_dismissed_clear": {sort: sortedReturns,
		fire:   `insert into messages (author, body, target, in_reply_to) values ('{"kind":"session","id":"s-moved-two"}', 'Back.', 'session:s-moved-two', '{dismissed}')`,
		effect: `select count(*)::text from user_agent_thread_dismissed where message_id = '{dismissed}'`},
	"comments.user_agent_comment_thread_dismissed_clear": {sort: sortedReturns,
		fire:   `insert into comments (author, body, reply_to, answers, direct_session_id, send_key_form) values ('{"kind":"session","id":"s-moved-two"}', 'Back.', '{dismissed}', '{dismissed}', 's-moved-two', 'message')`,
		effect: `select count(*)::text from user_agent_comment_thread_dismissed where comment_id = '{dismissed}'`},
	"embeddings.embeddings_owner_key": {sort: sortedReturns,
		fire:   `update embeddings set text_snapshot = text_snapshot where kind = 'message_block' and id like 'message/{cited}#%'`,
		effect: `select count(*)::text from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`},
	"embeddings.embeddings_owner_key_delete": {sort: sortedReturns,
		fire:   `delete from embeddings where kind = 'message_block' and id like 'message/{cited}#%'`,
		effect: `select count(*)::text from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`},
	"embedding_window_states.embedding_window_states_owner_key": {sort: sortedReturns,
		fire:   `update embedding_window_states set block_state = block_state where kind = 'message_block' and owner_key = 'message/{cited}'`,
		effect: `select count(*)::text from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`},
	"embedding_window_states.embedding_window_states_owner_key_delete": {sort: sortedReturns,
		fire:   `delete from embedding_window_states where kind = 'message_block' and owner_key = 'message/{cited}'`,
		effect: `select count(*)::text from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`},

	"message_deliveries.message_deliveries_attempt_pair":           {sort: sortedKept, reason: mirrorKeepsAddress},
	"comment_deliveries.comment_deliveries_attempt_pair":           {sort: sortedKept, reason: mirrorKeepsAddress},
	"comments.comments_moved_mark":                                 {sort: sortedKept, reason: mirrorKeepsAMark},
	"comments.comments_attempt_import_metadata":                    {sort: sortedKept, reason: "frozen original ranges must remain immutable under the mirror's echo guard"},
	"embeddings.embeddings_moved_mark":                             {sort: sortedKept, reason: mirrorKeepsAMark},
	"embeddings.embeddings_moved_copy_insert":                      {sort: sortedKept, reason: mirrorKeepsACopy},
	"embeddings.embeddings_moved_copy_update":                      {sort: sortedKept, reason: mirrorKeepsACopy},
	"embeddings.embeddings_moved_copy_delete":                      {sort: sortedKept, reason: mirrorKeepsACopy},
	"embeddings.embeddings_moved_copy_truncate":                    {sort: sortedKept, reason: mirrorKeepsACopy},
	"comments.comments_moved_delete_key":                           {sort: sortedKept, reason: "its key-taking returns under the guard, and its hard-delete branch removes a mirrored delete's copies from moved_comment_vectors"},
	"embeddings.embeddings_park_message":                           {sort: sortedKept, reason: "a pending message_block window is parked whichever write leaves it pending, the mirror's among them, so only its comment twin is claimed"},
	"comments.user_threads_comment":                                {sort: sortedKept, reason: "the Inbox needs a moved thread's record, which it keeps under the guard with p_reply false (20261227170022)"},
	"messages.user_threads_message":                                {sort: sortedKept, reason: "the Inbox needs a moved thread's record, which it keeps under the guard with p_reply false (20261227170022)"},
	"comments.comments_search_items_queue":                         {sort: sortedKept, reason: mirrorKeepsSearch},
	"messages.messages_search_items_queue":                         {sort: sortedKept, reason: mirrorKeepsSearch},
	"comments.comments_search_term_queue":                          {sort: sortedKept, reason: mirrorKeepsSearch},
	"messages.messages_search_term_queue":                          {sort: sortedKept, reason: mirrorKeepsSearch},
	"comments.comments_search":                                     {sort: sortedKept, reason: mirrorKeepsSearch},
	"messages.messages_search":                                     {sort: sortedKept, reason: mirrorKeepsSearch},
	"comments.meaning_vectors_comment_insert":                      {sort: sortedKept, reason: mirrorKeepsVectors},
	"comments.meaning_vectors_comment_changed":                     {sort: sortedKept, reason: mirrorKeepsVectors},
	"comments.meaning_vectors_comment_deleted":                     {sort: sortedKept, reason: mirrorKeepsVectors},
	"messages.meaning_vectors_message_insert":                      {sort: sortedKept, reason: mirrorKeepsVectors},
	"messages.meaning_vectors_message_changed":                     {sort: sortedKept, reason: mirrorKeepsVectors},
	"messages.meaning_vectors_message_deleted":                     {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_insert":                            {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_update":                            {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_relabel":                           {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_delete":                            {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_clear":                             {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.meaning_vectors_truncate":                          {sort: sortedKept, reason: mirrorKeepsVectors},
	"embeddings.embeddings_project_key_label":                      {sort: sortedKept, reason: "a window's project_key is its owner's, which the mirror's window write needs as the writer's does"},
	"embeddings.search_coverage_embeddings_insert":                 {sort: sortedKept, reason: mirrorKeepsCoverage},
	"embeddings.search_coverage_embeddings_update":                 {sort: sortedKept, reason: mirrorKeepsCoverage},
	"embeddings.search_coverage_embeddings_delete":                 {sort: sortedKept, reason: mirrorKeepsCoverage},
	"embeddings.search_coverage_embeddings_truncate":               {sort: sortedKept, reason: mirrorKeepsCoverage},
	"comments.comments_question_revisions_changed":                 {sort: sortedKept, reason: "a question's owner revision follows a moved comment's owner as it follows every comment's"},
	"comments.comments_question_revisions_deleted":                 {sort: sortedKept, reason: "a question's owner revision follows a moved comment's owner as it follows every comment's"},
	"comments.comments_written_version":                            {sort: sortedKept, reason: "it stamps a document comment's version, which no moved post is"},
	"refs.refs_excerpts_owed_notify":                               {sort: sortedKept, reason: "it notifies for a document's references alone, which no moved post holds"},
	"comments.comments_watermark":                                  {sort: sortedKept, reason: mirrorKeepsWatermark},
	"comments.comments_scope_marks":                                {sort: sortedKept, reason: mirrorKeepsScopeMarks},
	"messages.messages_scope_marks":                                {sort: sortedKept, reason: mirrorKeepsScopeMarks},
	"comment_mentions.comment_mentions_watermark":                  {sort: sortedKept, reason: mirrorKeepsWatermark},
	"comment_deliveries.comment_deliveries_watermark":              {sort: sortedKept, reason: mirrorKeepsWatermark},
	"request_keys.request_keys_wire_answer":                        {sort: sortedKept, reason: "it encodes a kept answer, which no mirror write sets"},
	"comment_block_refs.backlink_mark_comment_block_refs_insert":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_block_refs.backlink_mark_comment_block_refs_update":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_block_refs.backlink_mark_comment_block_refs_delete":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_block_refs.backlink_mark_comment_block_refs_truncate": {sort: sortedKept, reason: mirrorKeepsTruncate},
	"message_block_refs.backlink_mark_message_block_refs_insert":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_block_refs.backlink_mark_message_block_refs_update":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_block_refs.backlink_mark_message_block_refs_delete":   {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_block_refs.backlink_mark_message_block_refs_truncate": {sort: sortedKept, reason: mirrorKeepsTruncate},
	"comment_blocks.backlink_mark_comment_blocks_insert":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_blocks.backlink_mark_comment_blocks_update":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_blocks.backlink_mark_comment_blocks_delete":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comment_blocks.backlink_mark_comment_blocks_truncate":         {sort: sortedKept, reason: mirrorKeepsTruncate},
	"comments.backlink_mark_comments_insert":                       {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comments.backlink_mark_comments_update":                       {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comments.backlink_mark_comments_delete":                       {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"comments.backlink_mark_comments_truncate":                     {sort: sortedKept, reason: mirrorKeepsTruncate},
	"message_blocks.backlink_mark_message_blocks_insert":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_blocks.backlink_mark_message_blocks_update":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_blocks.backlink_mark_message_blocks_delete":           {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"message_blocks.backlink_mark_message_blocks_truncate":         {sort: sortedKept, reason: mirrorKeepsTruncate},
	"refs.backlink_mark_refs_insert":                               {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"refs.backlink_mark_refs_update":                               {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"refs.backlink_mark_refs_delete":                               {sort: sortedKept, reason: mirrorKeepsBacklinks},
	"refs.backlink_mark_refs_truncate":                             {sort: sortedKept, reason: mirrorKeepsTruncate},
}

// mirrorWrittenTables is every table the copy or a mirror function writes: both sides of each pair
// of storetest.MovedPairs, the owed-record tables among them, and the tables the mirror writes
// beside its pairs.
func mirrorWrittenTables() []string {
	tables := map[string]bool{"comment_acceptances": true, "comment_block_texts": true, "comment_block_texts_owed": true, "comment_owner_moves": true}
	for _, pair := range storetest.MovedPairs {
		tables[pair.MessageTable], tables[pair.CommentTable] = true, true
	}
	return slices.Sorted(maps.Keys(tables))
}

// mirrorTriggerWorld is a database holding a moved post of each shape, carried by the mirror on the
// base's write and migrated through every migration, and the names of the posts the sorts fire on.
func mirrorTriggerWorld(t *testing.T) (*store.Store, *strings.Replacer) {
	t.Helper()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	if err := database.MigrateThrough(ctx, mirrorTriggersMigration); err != nil {
		t.Fatalf("apply the mirror triggers: %v", err)
	}
	for _, id := range shapes.IDs() {
		if _, err := database.Pool.Exec(ctx, `update messages set edited_at = coalesce(edited_at, now()) where id = $1`, id); err != nil {
			t.Fatalf("the base's update of %s: %v", id, err)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the rest of the migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
	return database, strings.NewReplacer(
		"{post}", shapes[storetest.ShapeIssueMessage][0],
		"{cited}", shapes[storetest.ShapeCitedBlock][0],
		"{citing}", shapes[storetest.ShapeCitesMessage][0],
		"{owed}", shapes[storetest.ShapeOwedMark][0],
		"{dismissed}", shapes[storetest.ShapeDismissedDirect][0],
	)
}

// mirrorTriggersOn is every trigger on tables, as "<table>.<trigger>", with its function.
func mirrorTriggersOn(t *testing.T, ctx context.Context, database *store.Store, tables []string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname || '.' || g.tgname, g.tgfoid::regproc::text
		from pg_trigger g join pg_class c on c.oid = g.tgrelid
		where not g.tgisinternal and c.relname = any($1) and c.relnamespace = 'public'::regnamespace`, tables)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	triggers := map[string]string{}
	for rows.Next() {
		var name, function string
		if err := rows.Scan(&name, &function); err != nil {
			t.Fatalf("read the triggers: %v", err)
		}
		triggers[name] = function
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	return triggers
}

// mirrorInTransaction runs statements in a transaction it rolls back, with the guard set to guard
// first, and answers what read answers after them, with the guard as it then stands.
func mirrorInTransaction(t *testing.T, ctx context.Context, database *store.Store, guard, read string, statements ...string) (value, after string, rows int64) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', $1, true)`, guard); err != nil {
		t.Fatalf("set the guard: %v", err)
	}
	for _, statement := range statements {
		tag, err := tx.Exec(ctx, statement)
		if err != nil {
			t.Fatalf("write %q with the guard at %q: %v", statement, guard, err)
		}
		rows += tag.RowsAffected()
	}
	if read != "" {
		if err := tx.QueryRow(ctx, read).Scan(&value); err != nil {
			t.Fatalf("read %q: %v", read, err)
		}
	}
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('dispatch.mirroring', true), '')`).Scan(&after); err != nil {
		t.Fatalf("read the guard: %v", err)
	}
	return value, after, rows
}

// mirrorFire runs, in a transaction it rolls back, clear under the mirroring guard, so it fires no
// mirror and owes nothing, then reads read, then fire with the guard at guard, and reads read again.
func mirrorFire(t *testing.T, ctx context.Context, database *store.Store, clear []string, read, guard, fire string) (before, after string) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %q: %v", statement, err)
		}
	}
	exec(`select set_config('dispatch.mirroring', 'on', true)`)
	for _, statement := range clear {
		exec(statement)
	}
	if err := tx.QueryRow(ctx, read).Scan(&before); err != nil {
		t.Fatalf("read %q: %v", read, err)
	}
	exec(`select set_config('dispatch.mirroring', $1, true)`, guard)
	exec(fire)
	if err := tx.QueryRow(ctx, read).Scan(&after); err != nil {
		t.Fatalf("read %q: %v", read, err)
	}
	return before, after
}

// mirrorOwedFingerprint reads every owed record of tables as text, so two reads differ where a
// write owed or settled anything.
func mirrorOwedFingerprint(tables []string) string {
	parts := make([]string, 0, len(tables))
	for _, table := range tables {
		switch table {
		case "comment_block_state", "message_block_state":
			column := strings.TrimSuffix(table, "_block_state") + "_id"
			parts = append(parts, fmt.Sprintf(`(select coalesce(string_agg(%[1]s::text || coalesce(owed_at::text, '') || coalesce(windows_owed_at::text, ''), ',' order by %[1]s), '') from %[2]s)`, column, table))
		default:
			parts = append(parts, fmt.Sprintf(`(select coalesce(string_agg(kind || id::text || enqueued_at::text, ',' order by kind, id), '') from %s)`, table))
		}
	}
	return `select concat_ws('|', ` + strings.Join(parts, ", ") + `)`
}

// mirrorUpdatedColumn is a column of the pair's side table that a no-op update sets, firing each
// row trigger on the side's rows: its first key that is a column, else kind.
func mirrorUpdatedColumn(keys []string) string {
	plain := regexp.MustCompile(`^[a-z_]+$`)
	for _, key := range keys {
		if plain.MatchString(key) {
			return key
		}
	}
	return "kind"
}

// TestEveryTriggerOnAMirroredTableIsSorted reads from pg_trigger every trigger on every table the
// copy or a mirror function writes, and sorts each: a mirror, which returns at once under the guard
// and sets the guard back to the value it held (a write of each mirrored table, with the guard at a
// test value, leaves the guard at that value); an owed-record trigger, whose write owes outside the
// guard and owes nothing under it, on tables that are pairs (each fire writes a post on an issue:
// a comment of no issue and no document is sortedOwed's exception, which
// TestEachMessageShapeIsCarriedIntoItsComment holds); a trigger that returns under the guard and
// owes nothing, whose effect its write makes outside the guard and not under it; or one kept under
// the guard with its reason. An unsorted trigger fails it. Production change that fails it: a
// trigger added to such a table with no sort, an owed-record function with no guard check, or a
// pair function that clears the guard on its way out rather than setting it back.
func TestEveryTriggerOnAMirroredTableIsSorted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, names := mirrorTriggerWorld(t)
	triggers := mirrorTriggersOn(t, ctx, database, mirrorWrittenTables())
	paired := map[string]bool{}
	for _, pair := range storetest.MovedPairs {
		paired[pair.MessageTable], paired[pair.CommentTable] = true, true
	}

	for _, name := range slices.Sorted(maps.Keys(triggers)) {
		sorted, ok := mirrorSortedTriggers[name]
		if !ok {
			t.Errorf("trigger %s (function %s) on a table the mirror writes is not sorted: say whether it is a mirror, owes a record, returns under the guard, or is kept under it and why", name, triggers[name])
			continue
		}
		switch sorted.sort {
		case sortedOwed:
			for _, table := range sorted.owes {
				if !paired[table] {
					t.Errorf("owed-record trigger %s owes on %s, which is no pair of storetest.MovedPairs", name, table)
				}
			}
			fire := names.Replace(sorted.fire)
			var clear []string
			for _, table := range sorted.owes {
				clear = append(clear, `delete from `+table)
			}
			if before, outside := mirrorFire(t, ctx, database, clear, mirrorOwedFingerprint(sorted.owes), "", fire); outside == before {
				t.Errorf("owed-record trigger %s: %q owes nothing on %v outside the guard, so its sort proves nothing", name, fire, sorted.owes)
			}
			if before, under := mirrorFire(t, ctx, database, clear, mirrorOwedFingerprint(sorted.owes), "on", fire); under != before {
				t.Errorf("owed-record trigger %s: %q owes a record under the mirroring guard", name, fire)
			}
		case sortedReturns:
			fire, effect := names.Replace(sorted.fire), names.Replace(sorted.effect)
			if before, outside := mirrorFire(t, ctx, database, nil, effect, "", fire); outside == before {
				t.Errorf("trigger %s: %q changes nothing outside the guard, so its sort proves nothing", name, fire)
			}
			if before, under := mirrorFire(t, ctx, database, nil, effect, "on", fire); under != before {
				t.Errorf("trigger %s does not return under the mirroring guard: %q changed %q from %s to %s", name, fire, effect, before, under)
			}
		case sortedKept:
			if sorted.reason == "" {
				t.Errorf("trigger %s is kept under the guard with no reason", name)
			}
		}
	}

	mirrored := map[string]bool{}
	for name := range triggers {
		if mirrorSortedTriggers[name].sort == sortedMirror {
			mirrored[strings.Split(name, ".")[0]] = true
		}
	}
	for _, pair := range storetest.MovedPairs {
		sides := [][3]string{{pair.MessageTable, pair.Rows.Message, mirrorUpdatedColumn(pair.MessageKey)}}
		sides = append(sides, [3]string{pair.CommentTable, pair.Rows.Comment, mirrorUpdatedColumn(pair.CommentKey)})
		for _, side := range sides {
			table, rows, column := side[0], side[1], side[2]
			if !mirrored[table] {
				continue
			}
			write := fmt.Sprintf(`update %[1]s set %[2]s = %[2]s where %[3]s`, table, column, rows)
			_, after, written := mirrorInTransaction(t, ctx, database, "mirror-test", "", write)
			if written == 0 {
				t.Errorf("%s: %q wrote no row of a moved post, so it fires no mirror", pair.Name(), write)
			}
			if after != "mirror-test" {
				t.Errorf("%s: a write of %s left the mirroring guard at %q, want the %q it held", pair.Name(), table, after, "mirror-test")
			}
		}
	}
}

// mirrorOwedExclusions are the debt tables whose rows cannot name a message, so they have no pair.
var mirrorOwedExclusions = map[string]string{
	"ask_block_state":              "an ask's block index debt (20261101143211): an ask is no post a message ever was",
	"document_block_versions":      "a document version's window debt (20261108070000): a document is no post",
	"pull_request_reads_owed":      "a pull request's read debt (20261130131123): it names a pull request, never a post",
	"comment_block_texts_owed":     "the block texts a carried index owes a comment, which only the comment side records",
	"task_progress_owed":           "an issue's task count debt (20261222175304): it names an issue, never a post",
	"file_text":                    "a stored file's text debt (20261224024523): it names an artifact, never a post",
	"merge_window_repairs":         "a pull request's merge-window repair debt (20261223120055): it names a repository and a pull request, never a post",
	"merge_window_base_moves_owed": "a base branch's merge-window move debt (20261223120055): it names a repository and a base ref, never a post",
}

// TestEveryOwedRecordTableIsAPair finds every debt table, a table with an owed_at or an
// enqueued_at column or one an owed-record trigger writes, beside embedding_window_states and
// embeddings, and holds each whose rows can name a message (a message_* table, or one whose kind
// admits message or message_block) to a mirror trigger and a pair of storetest.MovedPairs; a debt
// table on the comment side of a pair needs its mirror too, and every other is excluded with its
// reason. Production change that fails it: a debt table that can name a message added with no pair
// and no mirror, so a moved post owes on one side alone and both builds index it.
func TestEveryOwedRecordTableIsAPair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenLatestMigratedTestStore(t)
	debts := map[string]bool{"embedding_window_states": true, "embeddings": true}
	rows, err := database.Pool.Query(ctx, `
		select distinct c.table_name from information_schema.columns c
		join information_schema.tables b on b.table_schema = c.table_schema and b.table_name = c.table_name
		where c.table_schema = 'public' and b.table_type = 'BASE TABLE' and c.column_name in ('owed_at', 'enqueued_at')`)
	if err != nil {
		t.Fatalf("read the debt tables: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the debt tables: %v", err)
	}
	for _, table := range found {
		debts[table] = true
	}
	for _, sorted := range mirrorSortedTriggers {
		if sorted.sort == sortedOwed {
			for _, table := range sorted.owes {
				debts[table] = true
			}
		}
	}
	paired := map[string]bool{}
	for _, pair := range storetest.MovedPairs {
		paired[pair.MessageTable], paired[pair.CommentTable] = true, true
	}
	tables := slices.Sorted(maps.Keys(debts))
	triggers := mirrorTriggersOn(t, ctx, database, tables)
	for _, table := range tables {
		var namesAMessage bool
		if err := database.Pool.QueryRow(ctx, `
			select $1 like 'message\_%'
			    or exists (select from information_schema.columns where table_schema = 'public' and table_name = $1 and column_name = 'kind'
			               and not exists (select from pg_constraint k where k.conrelid = ('public.' || $1)::regclass and k.contype = 'c'
			                               and pg_get_constraintdef(k.oid) like '%kind%'))
			    or exists (select from pg_constraint k where k.conrelid = ('public.' || $1)::regclass and k.contype = 'c'
			               and pg_get_constraintdef(k.oid) ~ '''message(_block)?''::text')`, table).Scan(&namesAMessage); err != nil {
			t.Fatalf("read whether %s can name a message: %v", table, err)
		}
		mirrored := false
		for name := range triggers {
			if strings.HasPrefix(name, table+".") && mirrorSortedTriggers[name].sort == sortedMirror {
				mirrored = true
			}
		}
		_, excluded := mirrorOwedExclusions[table]
		switch {
		case paired[table] && !mirrored:
			t.Errorf("debt table %s is a pair of storetest.MovedPairs with no mirror trigger, so its twin is never written", table)
		case paired[table]:
		case namesAMessage:
			t.Errorf("debt table %s can name a message and has no pair in storetest.MovedPairs and no mirror trigger, so a moved post owes on one side alone", table)
		case !excluded:
			t.Errorf("debt table %s is neither a pair nor excluded with its reason", table)
		}
		if excluded && namesAMessage {
			t.Errorf("debt table %s is excluded as naming no message, but its rows can name one", table)
		}
	}
}
