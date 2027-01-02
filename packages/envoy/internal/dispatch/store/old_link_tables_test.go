package store

import "testing"

// TestOnlyTheBridgeOfTheMessagesNamesAnOldTableOfLinks reads the functions, views and policies of the database for a name
// of an old table of links, which the next release drops. The three functions of the bridge go with the messages.
func TestOnlyTheBridgeOfTheMessagesNamesAnOldTableOfLinks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const names = `'(?n)\m(block_refs|comment_block_refs|ask_block_refs|graph_edges)\M|\m(from|join|into|update|only|table|on)\s+(public\.)?refs\M'`
	const body = `regexp_replace(prosrc, '--[^\n]*', '', 'g')`
	contentWant(t, database, `select string_agg(distinct proname, ' ' order by proname) from pg_proc where pronamespace = 'public'::regnamespace and `+body+` ~* `+names,
		"comment_message_delete message_comment_delete message_comments_make")
	contentWant(t, database, `select count(*)::text from pg_views where schemaname = 'public' and definition ~* `+names, "0")
	contentWant(t, database, `select count(*)::text from pg_policies
		where tablename not in ('refs', 'block_refs', 'comment_block_refs', 'ask_block_refs') and concat(qual, with_check) ~* `+names, "0")
}
