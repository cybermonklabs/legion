package store

import (
	"slices"
	"strings"
	"testing"
)

// TestTheReadLoginFindsNoWriterAmongTheFollowers has agents of a public project follow questions of a public issue. Three
// of them wrote with the credential of a private project: one the question, one a comment on it, and one its own follow.
func TestTheReadLoginFindsNoWriterAmongTheFollowers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	setSessionHistory(t, database, "-infinity")
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'owner', 'public'), ('PRIV', 'Private', 'owner', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'An issue', '{"kind":"user","id":"carol"}', 'a'), ('PRIV-1', 'PRIV', 1, 'A hidden issue', '{"kind":"user","id":"carol"}', 'b')`)
	for _, agent := range []string{"hidden-asker", "hidden-commenter", "hidden-follower", "open-asker", "open-commenter", "added", "removed", "stranger"} {
		sessionTupleUse(t, database, agent, "PUB")
		sessionTupleNode(t, database, "session", agent)
	}
	const (
		asked  = "00000000-0000-4000-8000-000000000001"
		marked = "00000000-0000-4000-8000-000000000002"
		kept   = "00000000-0000-4000-8000-000000000003"
	)
	changeRow(t, database, `insert into asks (id, issue_key, author, question) values
		('`+asked+`', 'PUB-1', '{"kind":"session","id":"hidden-asker","project":"PRIV"}', 'Which one?'),
		('`+marked+`', 'PUB-1', '{"kind":"session","id":"open-asker","project":"PUB"}', 'And which one here?'),
		('`+kept+`', 'PRIV-1', '{"kind":"user","id":"carol"}', 'Which hidden one?')`)
	changeRow(t, database, `insert into comments (issue_key, ask_id, author, body) values
		('PUB-1', '`+marked+`', '{"kind":"session","id":"hidden-commenter","project":"PRIV"}', 'This one.'),
		('PUB-1', '`+marked+`', '{"kind":"session","id":"open-commenter","project":"PUB"}', 'That one.')`)
	sessionTupleNode(t, database, "ask", marked)
	changeRow(t, database, `insert into ask_followers (ask_id, session_id) values ('`+asked+`', 'hidden-asker'), ('`+asked+`', 'added'), ('`+kept+`', 'added')`)
	changeRow(t, database, `insert into ask_followers (ask_id, session_id, node_kind, node_address)
		select '`+marked+`', agent, 'ask', '`+marked+`' from unnest(array['open-asker', 'hidden-commenter', 'hidden-follower', 'open-commenter', 'added']) agent`)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'ask', '`+marked+`', 'followed_by', 'session', agent, now(), '{"kind":"user","id":"carol"}'::jsonb, 0
		from unnest(array['open-asker', 'hidden-commenter', 'open-commenter', 'added', 'removed']) agent
		union all select 'ask', '`+marked+`', 'followed_by', 'session', 'hidden-follower', now(), '{"kind":"session","id":"hidden-follower","project":"PRIV"}', 0`)

	// follows answers the follows that the login finds: each with the relation that shows it, or with "told" where the
	// function says yes to the login itself.
	follows := func(ruled bool) []string {
		t.Helper()
		tx := readerTx(t, database)
		login := readerLogin(t, tx)
		rules := readerRules(t)
		if !ruled {
			for _, name := range []string{"ask_followers", "graph_tuples"} {
				condition := readerFollowerPredicate(name, func(column string) string { return `"` + name + `"."` + column + `"` })
				if condition == "" || strings.Count(rules, condition) != 1 {
					t.Fatalf("the login's rule on %s does not ask for the follower", name)
				}
				rules = strings.Replace(rules, condition, "", 1)
			}
		}
		readerExec(t, tx, rules+readerNames(t))
		readerExec(t, tx, `set local role `+login)
		found := readerStrings(t, tx, `select 'row ' || right(ask_id::text, 1) || ' ' || session_id from public.ask_followers
			union all select 'link ' || right(from_id, 1) || ' ' || to_id from public.graph_tuples where kind = 'followed_by'
			union all select 'edge ' || right(from_id, 1) || ' ' || to_id from public.graph_edges where kind = 'followed_by'
			union all select 'told ' || right(ask, 1) || ' ' || agent from (values ('`+asked+`', 'hidden-asker'), ('`+asked+`', 'stranger'),
				('`+marked+`', 'hidden-commenter'), ('`+marked+`', 'hidden-follower'), ('`+marked+`', 'stranger'), ('`+marked+`', 'added'), ('`+kept+`', 'added')) called (ask, agent) where public.dispatch_follower_shown(ask, agent)`)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		slices.Sort(found)
		return found
	}
	shown := []string{
		"edge 1 added", "edge 2 added", "edge 2 open-asker", "edge 2 open-commenter",
		"link 2 added", "link 2 open-asker", "link 2 open-commenter", "link 2 removed",
		"row 1 added", "row 2 added", "row 2 open-asker", "row 2 open-commenter",
		"told 2 added",
	}
	if got := follows(true); !slices.Equal(got, shown) {
		t.Errorf("the login finds the follows %q, want %q", got, shown)
	}
	all := append([]string{"edge 1 hidden-asker", "edge 2 hidden-commenter", "edge 2 hidden-follower", "link 2 hidden-commenter", "link 2 hidden-follower",
		"row 1 hidden-asker", "row 2 hidden-commenter", "row 2 hidden-follower"}, shown...)
	slices.Sort(all)
	if got := follows(false); !slices.Equal(got, all) {
		t.Errorf("control: without the condition the login finds the follows %q, want %q", got, all)
	}
	changeRow(t, database, `update projects set visibility = 'public' where key = 'PRIV'`)
	all = append(all, "told 1 hidden-asker", "told 2 hidden-commenter", "told 2 hidden-follower", "edge 3 added", "row 3 added", "told 3 added")
	slices.Sort(all)
	if got := follows(true); !slices.Equal(got, all) {
		t.Errorf("with every project public the login finds the follows %q, want %q", got, all)
	}
}
