package refs

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listedNodeCase is three nodes of one kind, whose own rows are all of the project LISTED: hidden's node is another
// project's, ordinary's is LISTED's own, and unrecorded has none.
type listedNodeCase struct {
	kind, itemRow                string
	hidden, ordinary, unrecorded string
}

func (c listedNodeCase) ids() []string { return []string{c.hidden, c.ordinary, c.unrecorded} }

func seedListedNodeCases(t *testing.T, database *store.Store) []listedNodeCase {
	t.Helper()
	ctx := t.Context()
	cases := []listedNodeCase{
		{kind: "issue", itemRow: `select count(*) from issues where key = $1`, hidden: "LISTED-1", ordinary: "LISTED-2", unrecorded: "LISTED-3"},
		{kind: "artifact", itemRow: `select count(*) from artifacts where ref_key = $1`},
		{kind: "ask", itemRow: `select count(*) from asks where id::text = $1`},
		{kind: "comment", itemRow: `select count(*) from comments where id::text = $1`},
		{kind: "message", itemRow: `select count(*) from messages where id::text = $1`},
		{kind: "block", itemRow: `select count(*) from document_blocks where node_id = $1`},
		{kind: "comment_block", itemRow: `select count(*) from comment_blocks where node_id = $1`},
		{kind: "message_block", itemRow: `select count(*) from message_blocks where node_id = $1`},
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility) values
			('LISTED', 'Listed', 'alice', 'alice', 'public'), ('ARMHIDDEN', 'Another project', 'alice', 'alice', 'public')`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
			select 'LISTED-' || n, 'LISTED', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 3) n`); err != nil {
			return err
		}
		ordinary := map[string]string{}
		for index := range cases {
			listed := &cases[index]
			for place, id := range []*string{&listed.hidden, &listed.ordinary, &listed.unrecorded} {
				switch listed.kind {
				case "artifact":
					_, *id = createReferenceArtifact(t, tx, "", "LISTED", "document-"+string(rune('a'+place)))
				case "ask", "comment", "message":
					if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(id); err != nil {
						return err
					}
					insertItemWithID(t, tx, ItemKind(listed.kind), *id, "LISTED-2")
				case "block":
					block := "b" + string(rune('1'+place))
					*id = ordinary["artifact"] + "#" + block
					var document string
					if err := tx.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, ordinary["artifact"]).Scan(&document); err != nil {
						return err
					}
					insertDocumentBlock(t, tx, document, block, *id)
				case "comment_block":
					block := "b" + string(rune('1'+place))
					*id = "comment/" + ordinary["comment"] + "#" + block
					insertHiddenFixtureCommentBlock(t, tx, ordinary["comment"], block, place)
				case "message_block":
					block := "b" + string(rune('1'+place))
					*id = "message/" + ordinary["message"] + "#" + block
					if _, err := tx.Exec(ctx, `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
						values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'excerpt', now(), now())`, ordinary["message"], block, *id, place); err != nil {
						return err
					}
				}
			}
			ordinary[listed.kind] = listed.ordinary
			for id, state := range map[string]string{listed.hidden: graphstore.StateProposed, listed.ordinary: graphstore.StateLive} {
				if _, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ($1, $2, $1, 'project', $3, '{}', now(), '{"kind":"user","id":"alice"}', 0)`, StoredKindOf(listed.kind), id, state); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the listed nodes: %v", err)
	}
	for _, listed := range cases {
		hideArmEndpoint(t, database, listed.kind, listed.hidden)
	}
	return cases
}

func countOf(t *testing.T, ctx context.Context, q store.Queryer, statement string, args ...any) int {
	t.Helper()
	var rows int
	if err := q.QueryRow(ctx, statement, args...).Scan(&rows); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return rows
}

func TestTheListLoadersAnswerNoNodeThatRowSecurityHides(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	cases := seedListedNodeCases(t, database)
	request := storetest.Request(t, database)

	full := statementReader{"a full member while every project is public",
		model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true}}}
	everyone := store.WithViewer(ctx, store.Viewer{Person: "bob", Open: true, Sees: []string{"ARMHIDDEN", "LISTED"}})
	for _, listed := range cases {
		t.Run(listed.kind+" for a full member while every project is public", func(t *testing.T) {
			mains := requireMainsNodes(t, everyone, request.Pool, full, true, allScopes, edgeRowsAt(listed.kind, listed.ids()), "the "+listed.kind+" list")
			if len(mains) != 3 || mains[[2]string{listed.kind, listed.hidden}].State != graphstore.StateProposed {
				t.Errorf("a full member reads %d nodes, want all three and the first at %s", len(mains), graphstore.StateProposed)
			}
		})
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'ARMHIDDEN'`); err != nil {
		t.Fatal(err)
	}
	for _, listed := range cases {
		t.Run(listed.kind+" for a member whom a project is hidden from", func(t *testing.T) {
			for _, open := range []bool{true, false} {
				read, who := readingAs(ctx, store.Viewer{Person: "bob", Open: open, Sees: []string{"LISTED"}})
				if rows := countOf(t, read, request.Pool, listed.itemRow, listed.hidden); rows != 1 {
					t.Fatalf("open=%t: the reader reads %d rows of the item itself, want 1", open, rows)
				}
				if rows := countOf(t, read, request.Pool, `select count(*) from graph_nodes where kind = $1 and id = $2`, StoredKindOf(listed.kind), listed.hidden); rows != 0 {
					t.Fatalf("open=%t: the reader reads %d rows of the hidden node, want 0", open, rows)
				}
				for _, ids := range [][]string{listed.ids(), {listed.hidden}} {
					nodes, err := resolveNodes(read, request.Pool, who, true, allScopes, edgeRowsAt(listed.kind, ids))
					if err != nil {
						t.Fatalf("open=%t: load %d nodes: %v", open, len(ids), err)
					}
					if node, answered := nodes[[2]string{listed.kind, listed.hidden}]; answered {
						t.Errorf("open=%t: a list of %d answers the hidden node, at %s and %s", open, len(ids), node.State, node.Visibility)
					}
					if len(ids) == 1 {
						continue
					}
					for _, id := range []string{listed.ordinary, listed.unrecorded} {
						node, answered := nodes[[2]string{listed.kind, id}]
						if !answered || node.State != graphstore.StateLive || node.Visibility != graphstore.VisibilityProject {
							t.Errorf("open=%t: node %s answered=%t at %q and %q, want a live node of its project", open, id, answered, node.State, node.Visibility)
						}
					}
				}
			}
		})
		t.Run(listed.kind+" for a member who sees that project", func(t *testing.T) {
			for _, open := range []bool{true, false} {
				read, who := readingAs(ctx, store.Viewer{Person: "bob", Open: open, Sees: []string{"ARMHIDDEN", "LISTED"}})
				nodes, err := resolveNodes(read, request.Pool, who, true, allScopes, edgeRowsAt(listed.kind, listed.ids()))
				if err != nil {
					t.Fatalf("open=%t: load the list: %v", open, err)
				}
				if state := nodes[[2]string{listed.kind, listed.hidden}].State; len(nodes) != 3 || state != graphstore.StateProposed {
					t.Errorf("open=%t: %d nodes with the first at %q, want all three and the first at %s", open, len(nodes), state, graphstore.StateProposed)
				}
			}
		})
	}
}

func TestTheListLoadersNameNoParentThatRowSecurityHides(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	parents := map[string]listedNodeCase{}
	for _, listed := range seedListedNodeCases(t, database) {
		parents[listed.kind] = listed
	}
	replies := []struct {
		name, insert, parent                                     string
		hiddenParent, ordinaryParent, underHidden, underOrdinary string
	}{
		{name: "a reply to a comment", insert: `insert into comments (issue_key, author, body, reply_to)`, parent: "comment"},
		{name: "a comment on an ask", insert: `insert into comments (issue_key, author, body, ask_id)`, parent: "ask"},
		{name: "a comment that quotes a block", insert: `insert into comments (issue_key, author, body, replies_to_block)`, parent: "comment_block"},
		{name: "a reply to a message", insert: `insert into messages (issue_key, author, body, in_reply_to)`, parent: "message"},
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for index := range replies {
			reply := &replies[index]
			reply.hiddenParent, reply.ordinaryParent = parents[reply.parent].hidden, parents[reply.parent].ordinary
			cast := "uuid"
			if reply.parent == "comment_block" {
				cast = "text"
			}
			for parent, id := range map[string]*string{reply.hiddenParent: &reply.underHidden, reply.ordinaryParent: &reply.underOrdinary} {
				*id = insertScopeRow(t, tx, reply.name, reply.insert+`
					values ('LISTED-2', '{"kind":"user","id":"alice"}', 'reply', $1::`+cast+`) returning id::text`, parent)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the replies: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'ARMHIDDEN'`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	for _, reply := range replies {
		t.Run(reply.name, func(t *testing.T) {
			kind := "comment"
			if reply.parent == "message" {
				kind = "message"
			}
			for _, open := range []bool{true, false} {
				for _, seesHidden := range []bool{false, true} {
					sees, want := []string{"LISTED"}, map[string]string{reply.underHidden: "", reply.underOrdinary: reply.ordinaryParent}
					if seesHidden {
						sees = append(sees, "ARMHIDDEN")
						want[reply.underHidden] = reply.hiddenParent
					}
					read, who := readingAs(ctx, store.Viewer{Person: "bob", Open: open, Sees: sees})
					nodes, err := resolveNodes(read, request.Pool, who, false, allScopes, edgeRowsAt(kind, []string{reply.underHidden, reply.underOrdinary}))
					if err != nil {
						t.Fatalf("open=%t sees=%v: load the replies: %v", open, sees, err)
					}
					named := map[string]string{}
					for key, node := range nodes {
						named[key[1]] = ""
						if node.Parent != nil {
							named[key[1]] = node.Parent.ID
						}
					}
					if !maps.Equal(named, want) {
						t.Errorf("open=%t sees=%v: the replies name the parents %v, want %v", open, sees, named, want)
					}
				}
			}
		})
	}
}

func TestTheCommentLoaderNamesNoDocumentThatRowSecurityHides(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	type anchored struct{ document, comment, reply string }
	var hidden, shown anchored
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility) values
			('LISTED', 'Listed', 'alice', 'alice', 'public'), ('SECRET', 'Secret', 'alice', 'alice', 'private')`); err != nil {
			return err
		}
		createReferenceIssue(t, tx, "LISTED-1", "LISTED")
		for project, on := range map[string]*anchored{"SECRET": &hidden, "LISTED": &shown} {
			on.document, _ = createReferenceArtifact(t, tx, "", project, "anchor")
			on.comment = insertScopeRow(t, tx, "comment on a document of "+project, `
				insert into comments (issue_key, author, body, anchor)
				values ('LISTED-1', '{"kind":"user","id":"alice"}', 'anchored', jsonb_build_object('artifact_id', $1::text, 'mark_id', 'm'))
				returning id::text`, on.document)
			on.reply = insertScopeRow(t, tx, "reply to it", `
				insert into comments (issue_key, author, body, reply_to)
				values ('LISTED-1', '{"kind":"user","id":"alice"}', 'reply', $1::uuid) returning id::text`, on.comment)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the anchored comments: %v", err)
	}
	request := storetest.Request(t, database)
	ids := []string{hidden.comment, hidden.reply, shown.comment, shown.reply}
	for _, open := range []bool{true, false} {
		for _, seesSecret := range []bool{false, true} {
			sees, want := []string{"LISTED"}, map[string]string{shown.comment: shown.document, shown.reply: shown.document}
			if seesSecret {
				sees = append(sees, "SECRET")
				want[hidden.comment], want[hidden.reply] = hidden.document, hidden.document
			}
			read, who := readingAs(ctx, store.Viewer{Person: "bob", Open: open, Sees: sees})
			nodes, err := resolveNodes(read, request.Pool, who, false, allScopes, edgeRowsAt("comment", ids))
			if err != nil {
				t.Fatalf("open=%t sees=%v: load the comments: %v", open, sees, err)
			}
			if len(nodes) != len(ids) {
				t.Errorf("open=%t sees=%v: %d comments, want %d", open, sees, len(nodes), len(ids))
			}
			named, parents := map[string]string{}, map[string]string{}
			for key, node := range nodes {
				if document := node.NamedDocument.QuestionDocument.Document; document != "" {
					named[key[1]] = document
				}
				if node.Parent != nil && node.Parent.Kind == "comment" && node.Parent.NamedDocument.QuestionDocument.Document != "" {
					parents[key[1]] = node.Parent.NamedDocument.QuestionDocument.Document
				}
			}
			if !maps.Equal(named, want) {
				t.Errorf("open=%t sees=%v: the comments name the documents %v, want %v", open, sees, named, want)
			}
			maps.DeleteFunc(want, func(id, _ string) bool { return !slices.Contains([]string{hidden.reply, shown.reply}, id) })
			if !maps.Equal(parents, want) {
				t.Errorf("open=%t sees=%v: the replies' parents name the documents %v, want %v", open, sees, parents, want)
			}
		}
	}
}
