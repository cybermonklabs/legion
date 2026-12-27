package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestProbeLeftoverShapes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private') on conflict do nothing`)
	numbers := map[string]int{}
	issue := func(project string) string {
		numbers[project]++
		key := fmt.Sprintf("%s-%d", project, numbers[project])
		exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', 'U')`, key, project, numbers[project])
		return key
	}
	names := map[string]string{"": "null"}
	document := func(key, slug, name string, primary bool) string {
		id := insertScopeDocument(t, tx, key, slug, primary)
		names[id] = name
		return id
	}
	private := func(id string) string {
		exec(`update artifacts set project_key = 'PRIV' where id = $1::uuid`, id)
		var project string
		if err := tx.QueryRow(ctx, `select a.project_key || ' ' || p.visibility from artifacts a join projects p on p.key = a.project_key where a.id = $1::uuid`, id).Scan(&project); err != nil || project != "PRIV private" {
			t.Fatalf("the hidden document is of %q: %v", project, err)
		}
		return id
	}
	hiddenBy := map[string]func(slug string) string{
		"project": func(slug string) string { return private(document(issue("PRIV"), slug, "THE HIDDEN DOCUMENT", false)) },
		"author": func(slug string) string {
			id := document(issue("ACME"), slug, "THE HIDDEN DOCUMENT", false)
			reserveForAuthor(t, tx, "artifact", documentAddress(t, tx, id))
			return id
		},
	}
	type row struct{ shape, hidden, world, comment string }
	var rows []row
	shapes := []struct {
		name  string
		write func(own, hidden string) scopeComment
	}{
		{"C1a own anchor, and an owning document Bob may read", func(own, hidden string) scopeComment {
			return scopeComment{artifactID: document(own, "owning", "the owning document", false), anchor: hidden}
		}},
		{"C1b own anchor, and a readable ask of a readable document", func(own, hidden string) scopeComment {
			return scopeComment{issueKey: own, anchor: hidden, askID: insertScopeAsk(t, tx, nil, "artifact_id", document(own, "asked", "the ask's document", false))}
		}},
		{"C1c own anchor, and a readable parent comment on a readable document", func(own, hidden string) scopeComment {
			return scopeComment{issueKey: own, anchor: hidden, replyTo: insertScopeComment(t, tx, scopeComment{issueKey: own, anchor: document(own, "thread", "the parent comment's document", false)})}
		}},
		{"C2a no selection, under a readable parent comment with the anchor", func(own, hidden string) scopeComment {
			return scopeComment{issueKey: own, replyTo: insertScopeComment(t, tx, scopeComment{issueKey: own, anchor: hidden})}
		}},
		{"C2b no selection, under a readable ask with the anchor", func(own, hidden string) scopeComment {
			ask := insertScopeAsk(t, tx, own, "", nil)
			if hidden != "" {
				ask = insertScopeAsk(t, tx, own, "anchor", hidden)
			}
			return scopeComment{issueKey: own, askID: ask}
		}},
		{"C2c no selection, under two readable parents, the upper with the anchor", func(own, hidden string) scopeComment {
			upper := insertScopeComment(t, tx, scopeComment{issueKey: own, anchor: hidden})
			return scopeComment{issueKey: own, replyTo: insertScopeComment(t, tx, scopeComment{issueKey: own, replyTo: upper})}
		}},
	}
	for index, shape := range shapes {
		for _, by := range []string{"project", "author"} {
			for _, world := range []string{"full seed", "without the hidden document"} {
				own := issue("ACME")
				document(own, "spec", "the comment's issue spec", true)
				hidden := ""
				if world == "full seed" {
					hidden = hiddenBy[by](fmt.Sprintf("hidden-%d", index))
				}
				id := insertScopeComment(t, tx, shape.write(own, hidden))
				exec(`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
					values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 0, 'paragraph', 'sha', 'A comment.', 1, now())`, id)
				rows = append(rows, row{shape.name, by, world, id})
			}
		}
	}

	block := func(id, address, current, blockID string, position int) {
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'ACME') on conflict do nothing`, current)
		exec(`insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ($1::uuid, $2, $3, 'block', $4, 'paragraph', 'sha', 'A note.', 1, now(), $5)`, id, blockID, address, current, position)
	}
	type listed struct{ hidden, world, issue, risk string }
	var risks []listed
	for number, by := range []string{"project", "author"} {
		for half, world := range []string{"full seed", "without the hidden document"} {
			old, target, list := issue(map[string]string{"project": "PRIV", "author": "ACME"}[by]), issue("ACME"), issue("ACME")
			moved := document(target, "two-md", "the moved document", false)
			names["dispatch://"+target+"/artifact/two-md#b-b1"] = "the moved document's block"
			names["dispatch://"+old+"/artifact/two-md#b-b1"] = "THE HIDDEN DOCUMENT'S BLOCK"
			block(moved, old+"/two-md#b1", target+"/two-md#b1", "b1", 0)
			block(moved, target+"/two-md#b2", target+"/two-md#b2", "b2", 1)
			if world == "full seed" {
				standing := document(old, "two-md", "THE HIDDEN DOCUMENT", false)
				block(standing, old+"/two-md#b1", old+"/two-md#b1", "b1", 0)
				if by == "author" {
					reserveForAuthor(t, tx, "artifact", documentAddress(t, tx, standing))
				} else {
					private(standing)
				}
			}
			for at, address := range []string{old + "/two-md#b1", target + "/two-md#b2"} {
				id := fmt.Sprintf("98820001-0000-4000-8000-%012d", 100*number+10*half+at)
				exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
					values ('risk', $1, 'risk', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, 'ACME')`, id)
				exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('risk', $1, 'part_of', 'block', $2, now(), '{"kind":"user","id":"alice"}', 0)`, id, address)
				exec(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('risk', $1, 'issue', $2, 'mentions')`, id, list)
				if at == 0 {
					risks = append(risks, listed{by, world, list, id})
				}
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	readers := []struct {
		name string
		who  model.Actor
	}{
		{"alice", model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}}},
		{"bob", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, Sees: []string{"ACME"}, AnyPrivate: true}}},
	}
	named := func(scope model.TextScope) string {
		if !scope.Named {
			return "absent"
		}
		if name, known := names[scope.Document]; known {
			return name
		}
		return scope.Document
	}
	for _, one := range rows {
		for _, reader := range readers {
			comment, found, err := Node(ctx, database.Pool, reader.who, "comment", one.comment, true)
			if err != nil || !found {
				t.Fatalf("%+v: read the comment: found %t, error %v", one, found, err)
			}
			block, found, err := Node(ctx, database.Pool, reader.who, "comment_block", "comment/"+one.comment+"#b1", true)
			if err != nil || !found || block.Parent == nil {
				t.Fatalf("%+v: read the comment's block: found %t, parent %v, error %v", one, found, block.Parent, err)
			}
			t.Logf("LEFT | %s | hidden by %s | %s | %s | comment: %s | block's parent: %s", one.shape, one.hidden, one.world, reader.name,
				named(comment.QuestionDocument), named(block.Parent.QuestionDocument))
		}
	}
	origins := text.NewOrigins("https://dispatch.example")
	parentOf := func(node model.GraphNode) string {
		if node.Parent == nil {
			return "none"
		}
		name, known := names[node.Parent.Ref]
		if !known {
			name = node.Parent.Ref
		}
		if node.ParentVersion != nil {
			name += fmt.Sprintf(" at version %d", *node.ParentVersion)
		}
		return name
	}
	for _, one := range risks {
		for _, reader := range readers {
			edges, err := Edges(ctx, database.Pool, reader.who, Query{Origins: origins, Direction: "in", Kind: "issue", ID: one.issue})
			if err != nil {
				t.Fatalf("%+v: %v", one, err)
			}
			whole := "not listed"
			for _, edge := range edges {
				if edge.Node.ID == one.risk {
					whole = parentOf(edge.Node)
				}
			}
			closure, err := Closure(ctx, database.Pool, reader.who, one.issue, origins)
			if err != nil {
				t.Fatalf("%+v: %v", one, err)
			}
			backlinks := "not listed"
			for _, link := range closure.LinkedFrom {
				if link.Node.ID == one.risk {
					backlinks = parentOf(link.Node)
				}
			}
			t.Logf("LEFT | B2 a risk, two addresses looked up | hidden by %s | %s | %s | whole read: %s | backlinks: %s", one.hidden, one.world, reader.name, whole, backlinks)
		}
	}
}
