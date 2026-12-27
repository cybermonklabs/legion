package refs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBatchedLoaderScopesKeepOrdinaryNilViewerAnswers holds the comment, ask and message loaders,
// read with every scope and no viewer (allScopes), to the per-row ScopeColumn and
// ReplyBlockScopeColumn answers those loaders selected before their scopes were read for the whole
// list: the node's NamedDocument, and the parent's where a reply, a quoted block or an ask makes the
// scope the parent's. Each comment shape here is one where the ordinary rules and loaderScopeAccess's
// rules part for a reader an ask is reserved from: a comment naming no document under a reserved ask
// that holds a block, that a project document owns, that is on another issue with a spec, or whose
// issue has no spec while the comment continues to the comment it replies to or to its own issue's
// spec. Each also has a reply to it, a reply to that reply and a comment quoting its block. The test
// compares the two answers for the author, for the reader the asks are reserved from and for every
// reader, and pins the value of neither.
func TestBatchedLoaderScopesKeepOrdinaryNilViewerAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	insertResolverIssue(t, tx, "ACME-2", 2)
	insertResolverIssue(t, tx, "ACME-3", 3)
	insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	insertScopeDocument(t, tx, "ACME-2", "spec", true)
	handbook, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")

	blockAsk := insertScopeBlockAsk(t, tx, "ACME-1", notes, "q1")
	ownerAsk := insertScopeAsk(t, tx, nil, "artifact_id", handbook)
	otherIssueAsk := insertScopeAsk(t, tx, "ACME-2", "", nil)
	noSpecAsk := insertScopeAsk(t, tx, "ACME-3", "", nil)
	asks := map[string]string{
		blockAsk:      "a reserved block ask",
		ownerAsk:      "a reserved ask a project document owns",
		otherIssueAsk: "a reserved ask on another issue with a spec",
		noSpecAsk:     "a reserved ask on an issue with no spec",
	}
	for ask := range asks {
		reserveForAuthor(t, tx, "ask", ask)
	}
	readableAsk := insertScopeAsk(t, tx, "ACME-1", "", nil)
	asks[readableAsk] = "an issue ask"

	anchored := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-3", anchor: notes})
	shapes := []struct{ name, id string }{
		{"a comment under a reserved block ask", insertScopeComment(t, tx, scopeComment{issueKey: "ACME-1", askID: blockAsk})},
		{"a comment under a reserved ask a project document owns", insertScopeComment(t, tx, scopeComment{issueKey: "ACME-1", askID: ownerAsk})},
		{"a comment under a reserved ask on another issue with a spec", insertScopeComment(t, tx, scopeComment{issueKey: "ACME-1", askID: otherIssueAsk})},
		{"a reply to an anchored comment under a reserved ask with no scope", insertScopeComment(t, tx, scopeComment{issueKey: "ACME-3", askID: noSpecAsk, replyTo: anchored})},
		{"a comment on an issue with a spec under a reserved ask with no scope", insertScopeComment(t, tx, scopeComment{issueKey: "ACME-1", askID: noSpecAsk})},
	}
	comments := map[string]string{anchored: "an anchored comment"}
	for _, shape := range shapes {
		comments[shape.id] = shape.name
		reply := replyToOf(t, tx, shape.id)
		comments[reply] = "a reply to " + shape.name
		comments[replyToOf(t, tx, reply)] = "a reply to a reply to " + shape.name
		comments[quotingComment(t, tx, "comment/"+shape.id+"#b1")] = "a comment quoting a block of " + shape.name
	}
	comments[quotingComment(t, tx, "ask/"+blockAsk+"#b1")] = "a comment quoting a part of a reserved block ask"

	issueMessage := insertScopeMessage(t, tx, "ACME-1")
	messages := map[string]string{
		issueMessage:                        "an issue message",
		insertScopeMessage(t, tx, "ACME-3"): "a message of an issue with no spec",
	}
	messageReply := insertScopeMessage(t, tx, "ACME-1")
	execFixture(t, tx, "reply to the issue message", `update messages set in_reply_to = $2::uuid where id = $1::uuid`, messageReply, issueMessage)
	messages[messageReply] = "a reply to an issue message"

	lists := []struct {
		kind  string
		names map[string]string
		rows  string
	}{
		{"comment", comments, `
			select c.id::text, ` + ScopeColumn("comment", "c.id", "$2") + `,
			       c.replies_to_block is not null or c.reply_to is not null or c.ask_id is not null,
			       case
			         when c.replies_to_block is not null then ` + ReplyBlockScopeColumn("c.replies_to_block", "$2") + `
			         when c.reply_to is not null then ` + ScopeColumn("comment", "c.reply_to", "$2") + `
			         when c.ask_id is not null then ` + ScopeColumn("ask", "c.ask_id", "$2") + `
			       end
			from comments c where c.id = any($1::uuid[])`},
		{"ask", asks, `
			select k.id::text, ` + ScopeColumn("ask", "k.id", "$2") + `, false, null::text
			from asks k where k.id = any($1::uuid[])`},
		{"message", messages, `
			select m.id::text, ` + ScopeColumn("message", "m.id", "$2") + `,
			       m.replies_to_block is not null or m.in_reply_to is not null,
			       case when m.in_reply_to is not null then ` + ScopeColumn("message", "m.in_reply_to", "$2") + ` end
			from messages m where m.id = any($1::uuid[])`},
	}
	for _, reader := range []struct {
		name string
		who  model.Actor
	}{
		{"the asks' author", privateAuthor},
		{"the reader the asks are reserved from", privateReader},
		{"every reader", model.Actor{}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, list := range lists {
				ids := make([]string, 0, len(list.names))
				for id := range list.names {
					ids = append(ids, id)
				}
				nodes := map[[2]string]resolvedNode{}
				if err := nodeRegistry[list.kind].load(ctx, tx, reader.who, list.kind, false, allScopes, ids, nodes); err != nil {
					t.Fatalf("load the %ss: %v", list.kind, err)
				}
				rows, err := tx.Query(ctx, list.rows, ids, VisibilityArg(reader.who))
				if err != nil {
					t.Fatalf("read the per-row scopes of the %ss: %v", list.kind, err)
				}
				compared := 0
				for rows.Next() {
					var id string
					var scope, parentScope *string
					var scopedParent bool
					if err := rows.Scan(&id, &scope, &scopedParent, &parentScope); err != nil {
						rows.Close()
						t.Fatalf("scan a per-row scope of the %ss: %v", list.kind, err)
					}
					node, answered := nodes[[2]string{list.kind, id}]
					if !answered {
						continue
					}
					compared++
					if want := model.NamedDocumentOf(model.ScopeNamed(scope)); node.NamedDocument != want {
						t.Errorf("the %s loader names %+v for %s; the per-row ScopeColumn names %+v", list.kind, node.NamedDocument, list.names[id], want)
					}
					if !scopedParent {
						continue
					}
					if node.Parent == nil {
						t.Errorf("the %s loader gives %s no parent", list.kind, list.names[id])
						continue
					}
					if want := model.NamedDocumentOf(model.ScopeNamed(parentScope)); node.Parent.NamedDocument != want {
						t.Errorf("the %s loader names %+v for the parent of %s; the per-row scope column names %+v", list.kind, node.Parent.NamedDocument, list.names[id], want)
					}
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					t.Fatalf("read the per-row scopes of the %ss: %v", list.kind, err)
				}
				if list.kind != "ask" && compared != len(list.names) {
					t.Errorf("the %s loader answered %d of the %d %ss, none of which is reserved", list.kind, compared, len(list.names), list.kind)
				}
			}
		})
	}
}

func quotingComment(t *testing.T, tx pgx.Tx, block string) string {
	t.Helper()
	return insertScopeRow(t, tx, "a comment quoting "+block, `
		insert into comments (issue_key, author, body, replies_to_block)
		values ('ACME-1', '{"kind":"user","id":"alice"}', 'quote', $1)
		returning id::text
	`, block)
}
