//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
)

const (
	leftQuestion  = "0b000000-0000-4000-8000-000000000001"
	rightQuestion = "0b000000-0000-4000-8000-000000000002"
	leftMessage   = "0b000000-0000-4000-8000-000000000003"
	leftRun       = "0b000000-0000-4000-8000-000000000004"
	bothRun       = "0b000000-0000-4000-8000-000000000005"
	ownRun        = "0b000000-0000-4000-8000-000000000006"

	projectsApart = `
		insert into projects (key, name, default_assignee, visibility) values
			('LEFT', 'Left', 'alice@example.com', 'private'), ('RIGHT', 'Right', 'alice@example.com', 'private');
		insert into agent_sessions (id, project_key, placed_by_broker) values ('left-agent', 'LEFT', true), ('right-agent', 'RIGHT', true);
		insert into issues (key, project_key, number, title, created_by, rank) values
			('LEFT-1', 'LEFT', 1, 'Left', '{"kind":"user","id":"alice"}', '00000001'), ('RIGHT-1', 'RIGHT', 1, 'Right', '{"kind":"user","id":"alice"}', '00000001');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
			('issue', 'LEFT-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('issue', 'RIGHT-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('priority', 'of-no-project', 'priority', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0);
		insert into asks (id, issue_key, author, question) values
			('` + leftQuestion + `', 'LEFT-1', '{"kind":"session","id":"left-agent"}', 'left?'),
			('` + rightQuestion + `', 'RIGHT-1', '{"kind":"session","id":"right-agent"}', 'right?');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
			('ask', '` + leftQuestion + `', 'ask', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
			('ask', '` + rightQuestion + `', 'ask', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0);
		update asks set node_kind = 'ask', node_address = id::text;
		insert into ask_followers (ask_id, session_id, node_kind, node_address) values
			('` + leftQuestion + `', 'left-agent', 'ask', '` + leftQuestion + `'), ('` + leftQuestion + `', 'right-agent', 'ask', '` + leftQuestion + `'),
			('` + rightQuestion + `', 'right-agent', 'ask', '` + rightQuestion + `');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('issue', 'LEFT-1', 'mentions', 'issue', 'RIGHT-1', now(), '{"kind":"user","id":"alice"}', 0, true),
			('ask', '` + leftQuestion + `', 'followed_by', 'session', 'left-agent', now(), '{"kind":"user","id":"alice"}', 0, true),
			('ask', '` + leftQuestion + `', 'followed_by', 'session', 'right-agent', now(), '{"kind":"user","id":"alice"}', 0, true),
			('ask', '` + rightQuestion + `', 'followed_by', 'session', 'right-agent', now(), '{"kind":"user","id":"alice"}', 0, true);
		insert into messages (id, issue_key, author, body) values ('` + leftMessage + `', 'LEFT-1', '{"kind":"user","id":"alice"}', 'left');
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at) values
			('` + leftMessage + `', 'b1', 'message/left#b1', 0, 'paragraph', 'z', 'z', now(), now()), ('` + leftMessage + `', 'b2', 'message/left#b2', 1, 'paragraph', 'z', 'z', now(), now());
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values
			('` + leftMessage + `', 'b1', 'message/left#b1', 'issue', 'LEFT-1'), ('` + leftMessage + `', 'b2', 'message/left#b2', 'issue', 'RIGHT-1');
		insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed, last_seq, last_event_at, last_event_at_seq, rank, created_at)
			select 'both', key, true, false, project_key, status, closed_at, claimed_by is not null, last_seq, last_event_at, last_event_at_seq, rank, created_at from issues`
)

// TestARelationshipIsReadByWhoSeesEachItemThatItNames reads the rows as the role of a request. The view graph_edges reads
// its tables with the reader's rights, so an edge is there for the same readers as the rows that it comes from. A priority belongs to no project, so its node is for full members.
func TestARelationshipIsReadByWhoSeesEachItemThatItNames(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, projectsApart)
	const left, right, both, fullMember = "LEFT", "RIGHT", "LEFT RIGHT", "a full member"
	places := []struct {
		name, read string
		needs      map[string]string
	}{
		{"graph_nodes", `select kind || ' ' || id from graph_nodes where kind in ('issue', 'ask', 'priority')`, map[string]string{
			"issue LEFT-1": left, "issue RIGHT-1": right, "ask " + leftQuestion: left, "ask " + rightQuestion: right, "priority of-no-project": fullMember,
		}},
		{"graph_tuples", `select from_id || ' ' || kind || ' ' || to_id from graph_tuples where kind in ('mentions', 'followed_by')`, map[string]string{
			"LEFT-1 mentions RIGHT-1": both, leftQuestion + " followed_by left-agent": left,
			leftQuestion + " followed_by right-agent": both, rightQuestion + " followed_by right-agent": right,
		}},
		{"message_block_refs", `select from_node || ' ' || to_id from message_block_refs`, map[string]string{
			"message/left#b1 LEFT-1": left, "message/left#b2 RIGHT-1": both,
		}},
		{"priority_members", `select issue_key from priority_members`, map[string]string{"LEFT-1": left, "RIGHT-1": right}},
		{"issue_resolved", `select issue_key from issue_resolved`, map[string]string{"LEFT-1": left, "RIGHT-1": right}},
		{"graph_edges", `select from_id || ' ' || kind || ' ' || to_id from graph_edges where kind in ('mentions', 'followed_by')`, map[string]string{
			"message/left#b1 mentions LEFT-1": left, "message/left#b2 mentions RIGHT-1": both, leftQuestion + " followed_by left-agent": left,
			leftQuestion + " followed_by right-agent": both, rightQuestion + " followed_by right-agent": right,
		}},
	}
	for _, sees := range [][]string{{"LEFT", "RIGHT"}, {"LEFT"}, {"RIGHT"}, {}} {
		for _, full := range []bool{true, false} {
			t.Run(fmt.Sprintf("sees %v, full member %t", sees, full), func(t *testing.T) {
				inRolledBack(t, database, func(tx pgx.Tx) {
					if err := SetViewer(t.Context(), tx, Viewer{Person: "reader", Sees: sees, Open: full}); err != nil {
						t.Fatal(err)
					}
					ownerExec(t, tx, "set local role "+RequestRole)
					for _, place := range places {
						var want []string
						for row, needs := range place.needs {
							if needs == both && len(sees) == 2 || needs == fullMember && full || slices.Contains(sees, needs) {
								want = append(want, row)
							}
						}
						slices.Sort(want)
						var got []string
						if err := tx.QueryRow(t.Context(), `select coalesce(array_agg(held order by held collate "C"), '{}') from (`+place.read+`) rows (held)`).Scan(&got); err != nil {
							t.Fatalf("read %s: %v", place.name, err)
						}
						if !slices.Equal(got, want) {
							t.Errorf("%s gives %q, want %q", place.name, got, want)
						}
					}
				})
			})
		}
	}
}

// reservedNodesApart holds nodes that are kept for alice: in LEFT, in RIGHT, in both, in no project and moved from LEFT to RIGHT. Each is linked
// from and to an issue of either project.
const reservedNodesApart = `
	insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		select kind, case kind when 'block' then 'lens/' || place || '#finding' else place end, kind, 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0,
			case place when 'nowhere' then null when 'moved' then 'LEFT' else place end
		from unnest(array['lens', 'block', 'risk', 'constraint']) kind, unnest(array['LEFT', 'RIGHT', 'nowhere', 'moved']) place;
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select 'interaction', id, 'interaction', 'author', 'live', jsonb_build_object('source', 'going_runs', 'conversation', id), now(), '{"kind":"user","id":"alice"}', 0, place
		from (values ('` + leftRun + `', 'LEFT'), ('` + bothRun + `', 'LEFT'), ('` + ownRun + `', null)) run (id, place);
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'interaction', id, 'conversation', 'value', id, now(), '{"kind":"user","id":"alice"}', 0, true from graph_nodes where kind = 'interaction';
	insert into going_runs (id, author_login, words, context, issues) values
		('` + leftRun + `', 'alice', 'left', '{"issue": "LEFT-1"}', '{}'), ('` + bothRun + `', 'alice', 'both', '{"issue": "LEFT-1"}', '{RIGHT-1}'),
		('` + ownRun + `', 'alice', 'own', null, '{}');
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue', issue.key, 'mentions', named.kind, node.id, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
		from graph_nodes node cross join issues issue
		cross join lateral unnest(case node.kind when 'block' then array['block', 'lens_block'] else array[node.kind] end) named (kind)
		where node.visibility = 'author'
		union all
		select node.kind, node.id, 'part_of', 'issue', issue.key, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true
		from graph_nodes node cross join issues issue where node.visibility = 'author';
	update graph_nodes set project_key = 'RIGHT' where id in ('moved', 'lens/moved#finding')`

// TestALinkIsReadByWhoReadsTheNodeAtEachEnd holds that no reader gets a link to a node that they can't read. A check of a node's own
// visibility takes a node without a row as open (refs.VisibleNode), so a link that outlived its node for a reader would pass it.
func TestALinkIsReadByWhoReadsTheNodeAtEachEnd(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, projectsApart)
	changeRow(t, database, reservedNodesApart)
	for _, sees := range [][]string{{"LEFT", "RIGHT"}, {"LEFT"}, {"RIGHT"}, {}} {
		for _, full := range []bool{true, false} {
			for _, person := range []string{"alice", "reader"} {
				t.Run(fmt.Sprintf("%s sees %v, full member %t", person, sees, full), func(t *testing.T) {
					inRolledBack(t, database, func(tx pgx.Tx) {
						if err := SetViewer(t.Context(), tx, Viewer{Person: person, Sees: sees, Open: full}); err != nil {
							t.Fatal(err)
						}
						read := func(statement string) []string {
							t.Helper()
							var rows []string
							if err := tx.QueryRow(t.Context(), `select coalesce(array_agg(held order by held collate "C"), '{}') from (`+statement+`) rows (held)`).Scan(&rows); err != nil {
								t.Fatal(err)
							}
							return rows
						}
						const link = `link.from_kind || ' ' || link.from_id || ' ' || link.kind || ' ' || link.to_kind || ' ' || link.to_id`
						const links = ` from graph_tuples link where link.kind in ('mentions', 'part_of')`
						ownerExec(t, tx, "set local role "+RequestRole)
						nodes := read(`select kind || ' ' || id from graph_nodes`)
						got := read(`select ` + link + links)
						ownerExec(t, tx, "reset role")
						if err := tx.QueryRow(t.Context(), `select set_config('dispatch.nodes_read', array_to_json($1::text[])::text, true)`, nodes).Scan(new(string)); err != nil {
							t.Fatal(err)
						}
						want := read(`select ` + link + links + `
							and current_setting('dispatch.nodes_read')::jsonb ? (link.from_kind || ' ' || link.from_id)
							and current_setting('dispatch.nodes_read')::jsonb ? (case link.to_kind when 'lens_block' then 'block' else link.to_kind end || ' ' || link.to_id)`)
						for _, row := range got {
							if !slices.Contains(want, row) {
								t.Errorf("%s reads the link %q and not the node at each end", person, row)
							}
						}
						if len(sees) == 2 && len(want) == 0 {
							t.Error("no link stands between two nodes that the reader sees, so nothing was compared")
						}
					})
				})
			}
		}
	}
}

// TestAPullRequestIsReadAsItsCaseSays reads the stored pull requests and the lendings of a stack as each kind of reader,
// with a private project and without one.
func TestAPullRequestIsReadAsItsCaseSays(t *testing.T) {
	t.Parallel()
	for _, share := range []storedrowstest.Share{storedrowstest.OpenRepositories, storedrowstest.ClosedRepositories} {
		t.Run(string(share), func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			world, err := storedrowstest.Seed(t.Context(), database.Pool, share)
			if err != nil {
				t.Fatal(err)
			}
			for place, query := range map[string]string{
				"pull_request_heads":         `select array(select number from pull_request_heads order by number)`,
				"merge_window_stack_lending": `select array(select stack_number from merge_window_stack_lending order by stack_number)`,
			} {
				for _, public := range []bool{false, true} {
					requireRowsOfTheirCases(t, database, world, place, query, public)
				}
			}
		})
	}
}

func requireRowsOfTheirCases(t *testing.T, database *Store, world *storedrowstest.World, place, query string, public bool) {
	t.Helper()
	read := func(tx pgx.Tx) (numbers []int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), query).Scan(&numbers); err != nil {
			t.Fatalf("read %s: %v", place, err)
		}
		return numbers
	}
	for _, reader := range storedrowstest.Readers {
		inRolledBack(t, database, func(tx pgx.Tx) {
			if public {
				ownerExec(t, tx, `update projects set visibility = 'public'`)
			}
			stored := read(tx)
			if len(stored) == 0 {
				t.Fatalf("the world holds no row of %s", place)
			}
			if sight, viewer := storedrowstest.SightOf(reader, public); viewer {
				if err := SetViewer(t.Context(), tx, Viewer{Sees: sight.Projects, Open: sight.Open}); err != nil {
					t.Fatal(err)
				}
			}
			ownerExec(t, tx, "set local role "+RequestRole)
			given := read(tx)
			for _, number := range stored {
				subject := world.Subject(number)
				if got, want := slices.Contains(given, number), world.Reads(reader, subject, public); got != want {
					t.Errorf("%s, every project public %t: %s reads the row of %s in %s: %t, want %t", place, public, reader, subject.Kind, subject.Repo, got, want)
				}
			}
		})
	}
}
