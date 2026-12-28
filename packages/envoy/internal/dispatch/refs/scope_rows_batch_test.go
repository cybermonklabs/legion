package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBatchedScopeRowsAgreeWithSingleRootScopes compares the list and single-root forms for
// independent roots, reply chains, cycles and missing selections. A root's ending must not become
// another root's ending.
func TestBatchedScopeRowsAgreeWithSingleRootScopes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`drop index comments_anchor_artifact`,
		`drop index asks_anchor_artifact`,
		`alter table comments drop constraint comments_reply_to_fkey`,
	} {
		execFixture(t, tx, "permit malformed anchors and missing reply parents", statement)
	}
	createReferenceProject(t, tx, "ACME")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	insertResolverIssue(t, tx, "ACME-2", 2)
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")
	const missing = "00000000-0000-4000-8000-0000000000ff"
	const malformed = "not-a-uuid"
	type shape struct {
		name string
		Target
	}
	var shapes []shape
	add := func(name, kind, id string) string {
		shapes = append(shapes, shape{name, Target{Kind: kind, ID: id}})
		return id
	}
	ask := func(name string, issue any, column string, value any) string {
		return add(name, "ask", insertScopeAsk(t, tx, issue, column, value))
	}
	comment := func(name string, value scopeComment) string {
		return add(name, "comment", insertScopeComment(t, tx, value))
	}
	reply := func(name, parent string) string {
		return add(name, "comment", replyToOf(t, tx, parent))
	}
	message := func(name, issue string) string {
		return add(name, "message", insertScopeMessage(t, tx, issue))
	}
	for _, document := range []string{spec, notes, project, missing} {
		add("a document version", "artifact", document)
	}
	blockAsk := add("a block ask", "ask", insertScopeBlockAsk(t, tx, "ACME-1", notes, "q1"))
	ask("an anchored ask", "ACME-1", "anchor", notes)
	issueAsk := ask("an issue ask", "ACME-1", "", nil)
	ask("a project document's ask", nil, "artifact_id", project)
	anchored := comment("an anchored comment", scopeComment{issueKey: "ACME-1", anchor: notes})
	comment("an owner-document comment", scopeComment{artifactID: project})
	askReply := comment("a reply to a block ask", scopeComment{issueKey: "ACME-1", askID: blockAsk})
	comment("a reply to an issue ask", scopeComment{issueKey: "ACME-1", askID: issueAsk})
	threadReply := reply("a thread reply", anchored)
	reply("a nested thread reply", threadReply)
	issueComment := comment("an issue comment", scopeComment{issueKey: "ACME-1"})
	reply("a reply to an issue comment", issueComment)
	selfLoop := comment("a reply looping on itself", scopeComment{issueKey: "ACME-1"})
	execFixture(t, tx, "close a self-reply loop", `update comments set reply_to = id where id = $1::uuid`, selfLoop)
	message("an issue message", "ACME-1")
	message("a direct message", "")
	reply("a reply to a block ask's reply", askReply)
	comment("an anchored reply in another document's thread", scopeComment{issueKey: "ACME-1", anchor: notes, replyTo: issueComment})
	deep := anchored
	for depth := range 50 {
		deep = reply(fmt.Sprintf("anchored reply at depth %d", depth), deep)
	}
	bareAsk := ask("an ask whose issue has no spec", "ACME-2", "", nil)
	bareComment := comment("a comment whose issue has no spec", scopeComment{issueKey: "ACME-2"})
	comment("a reply whose issue has no spec", scopeComment{issueKey: "ACME-2", replyTo: bareComment})
	comment("an ask reply whose issue has no spec", scopeComment{issueKey: "ACME-2", askID: bareAsk})
	message("a message whose issue has no spec", "ACME-2")
	anchoredOnBare := comment("an anchored comment whose issue has no spec", scopeComment{issueKey: "ACME-2", anchor: notes})
	comment("a reply to an unscoped ask in an anchored thread", scopeComment{issueKey: "ACME-2", askID: bareAsk, replyTo: anchoredOnBare})
	add("a malformed block ask anchor", "ask", insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a2", "ACME-1", malformed, &notes))
	malformedAsk := add("a malformed issue ask anchor", "ask", insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a3", "ACME-1", malformed, nil))
	comment("a reply to a malformed ask anchor", scopeComment{issueKey: "ACME-1", askID: malformedAsk})
	comment("a malformed comment anchor", scopeComment{issueKey: "ACME-1", anchor: malformed})
	comment("a malformed owner-document comment anchor", scopeComment{artifactID: project, anchor: malformed})
	comment("a malformed anchor in a reply", scopeComment{issueKey: "ACME-1", anchor: malformed, replyTo: anchored})
	loopHead := comment("the head of a two-comment loop", scopeComment{issueKey: "ACME-1"})
	loopFoot := reply("the foot of a two-comment loop", loopHead)
	execFixture(t, tx, "close a two-comment loop", `update comments set reply_to = $2::uuid where id = $1::uuid`, loopHead, loopFoot)
	reply("a reply into a two-comment loop", loopFoot)
	orphan := reply("a reply to an absent comment", missing)
	reply("a reply to an orphan", orphan)
	for _, kind := range []string{"ask", "comment", "message", "issue"} {
		add("an absent source", kind, missing)
	}
	unquoted := append([]shape(nil), shapes...)
	for _, source := range unquoted {
		if source.Kind == "issue" {
			continue
		}
		add("a block quoted from "+source.name, "comment", quotingComment(t, tx, source.Kind+"/"+source.ID+"#b1"))
	}
	byKind, names := map[string][]string{}, map[string]string{}
	for _, source := range shapes {
		byKind[source.Kind] = append(byKind[source.Kind], source.ID)
		if _, named := names[source.ID]; !named {
			names[source.ID] = source.name
		}
	}
	for _, who := range []model.Actor{privateAuthor, privateReader, {}} {
		t.Run(who.ID, func(t *testing.T) {
			for _, kind := range []string{"ask", "comment", "message"} {
				args := []any{byKind[kind], VisibilityArg(who)}
				list := newLoaderScopeList(allScopes, kind, "$1::uuid[]")
				single := func(kind, id string) string { return ScopeColumn(kind, id, "$2") }
				quoted := func(column string) string { return ReplyBlockScopeColumn(column, "$2") }
				from, listParent, singleParent := "", "null::text", "null::text"
				switch kind {
				case "comment":
					from = ` left join comments c on c.id = source.id`
					listParent = list.commentParent("c")
					singleParent = `case
							when c.replies_to_block is not null then ` + quoted("c.replies_to_block") + `
							when c.reply_to is not null then ` + single("comment", "c.reply_to") + `
							when c.ask_id is not null then ` + single("ask", "c.ask_id") + `
						end`
				case "message":
					from = ` left join messages m on m.id = source.id`
					listParent = list.messageParent("m")
					singleParent = `case when m.in_reply_to is not null then ` + single("message", "m.in_reply_to") + ` end`
				}
				statement := withClause(list.with) + `select source.id::text, ` + list.column(kind, "source.id") + `, ` + single(kind, "source.id") + `,
						       ` + listParent + `, ` + singleParent + `
						from (select distinct id from unnest($1::uuid[]) roots (id)) source` + from
				rows, err := tx.Query(ctx, statement, args...)
				if err != nil {
					t.Fatalf("compare the %s scopes: %v", kind, err)
				}
				for rows.Next() {
					var id string
					var listed, alone, listedParent, aloneParent *string
					if err := rows.Scan(&id, &listed, &alone, &listedParent, &aloneParent); err != nil {
						rows.Close()
						t.Fatalf("scan the %s scopes: %v", kind, err)
					}
					if model.ScopeNamed(listed) != model.ScopeNamed(alone) {
						t.Errorf("the %s list resolves %s to %v; the single-root form resolves it to %v", kind, names[id], model.ScopeNamed(listed), model.ScopeNamed(alone))
					}
					if model.ScopeNamed(listedParent) != model.ScopeNamed(aloneParent) {
						t.Errorf("the %s list resolves the parent of %s to %v; the single-root form resolves it to %v", kind, names[id], model.ScopeNamed(listedParent), model.ScopeNamed(aloneParent))
					}
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					t.Fatalf("compare the %s scopes: %v", kind, err)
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
