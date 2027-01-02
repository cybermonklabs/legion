package store

import "testing"

func TestOnlyKnownFunctionsNameAnOldLinkTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const names = `'(?n)\m(block_refs|comment_block_refs|ask_block_refs|graph_edges)\M|\m(from|join|into|update|only|table|on)\s+(public\.)?refs\M'`
	const body = `regexp_replace(prosrc, '--[^\n]*', '', 'g')`
	contentWant(t, database, `select string_agg(distinct proname, ' ' order by proname) from pg_proc where pronamespace = 'public'::regnamespace and `+body+` ~* `+names,
		"artifact_versions_owe_excerpts comment_message_delete message_comment_delete message_comments_make text_links_back text_links_back_decided text_links_follow text_links_follow_row text_links_large text_links_walk")
	contentWant(t, database, `select string_agg(viewname, ' ' order by viewname) from pg_views where schemaname = 'public' and definition ~* `+names, "graph_edges")
	contentWant(t, database, `select count(*)::text from pg_policies
		where tablename not in ('refs', 'block_refs', 'comment_block_refs', 'ask_block_refs') and concat(qual, with_check) ~* `+names, "0")
}
