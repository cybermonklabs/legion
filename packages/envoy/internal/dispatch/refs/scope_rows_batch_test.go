package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBatchedScopeRowsAgreeWithSingleRootScopes compares the list and single-root forms for
// independent roots, reply chains, cycles, missing selections and hidden intermediates, with and
// without a viewer. A root's ending must not become another root's ending.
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
	createPrivateReferenceProject(t, tx, "PRIV")
	createReferenceIssue(t, tx, "ACME-1", "ACME")
	insertResolverIssue(t, tx, "ACME-2", 2)
	insertResolverIssue(t, tx, "ACME-3", 3)
	createReferenceIssue(t, tx, "PRIV-1", "PRIV")
	spec := insertScopeDocument(t, tx, "ACME-1", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-1", "notes", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")
	secret := insertScopeDocument(t, tx, "ACME-1", "secret", false)
	secretSpec := insertScopeDocument(t, tx, "ACME-3", "spec", true)
	privateDocument, _ := createReferenceArtifact(t, tx, "", "PRIV", "private-md")
	for _, document := range []string{secret, secretSpec} {
		reserveForAuthor(t, tx, "artifact", documentAddress(t, tx, document))
	}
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
	for _, document := range []string{spec, notes, project, secret, missing} {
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
	privateComment := comment("a reserved comment", scopeComment{issueKey: "ACME-1"})
	reserveForAuthor(t, tx, "comment", privateComment)
	privateReply := reply("a reply to a reserved comment", privateComment)
	reply("a second reply below a reserved comment", privateReply)
	comment("an anchored reply to a reserved comment", scopeComment{issueKey: "ACME-1", anchor: notes, replyTo: privateComment})
	privateReply = reply("a reserved reply", issueComment)
	reserveForAuthor(t, tx, "comment", privateReply)
	reply("a reply to a reserved reply", privateReply)
	privateAnchored := comment("a reserved anchored comment", scopeComment{issueKey: "ACME-1", anchor: notes})
	reserveForAuthor(t, tx, "comment", privateAnchored)
	reply("a reply to a reserved anchored comment", privateAnchored)
	secretComment := comment("a hidden document selected before a readable reply", scopeComment{issueKey: "ACME-1", anchor: secret, replyTo: anchored})
	reply("a reply to a hidden document's comment", secretComment)
	secretBlockAsk := add("a block ask on a hidden document", "ask", insertScopeBlockAsk(t, tx, "ACME-1", secret, "q2"))
	comment("a reply to a block ask on a hidden document", scopeComment{issueKey: "ACME-1", askID: secretBlockAsk})
	privateAsk := ask("a reserved issue ask", "ACME-1", "", nil)
	reserveForAuthor(t, tx, "ask", privateAsk)
	comment("a reply to a reserved issue ask", scopeComment{issueKey: "ACME-1", askID: privateAsk})
	privateMessage := message("a reserved message", "ACME-1")
	reserveForAuthor(t, tx, "message", privateMessage)
	ask("an ask of a hidden spec", "ACME-3", "", nil)
	secretIssueComment := comment("a comment of a hidden spec", scopeComment{issueKey: "ACME-3"})
	comment("a reply of a hidden spec", scopeComment{issueKey: "ACME-3", replyTo: secretIssueComment})
	message("a message of a hidden spec", "ACME-3")
	comment("an anchored comment on an issue with a hidden spec", scopeComment{issueKey: "ACME-3", anchor: notes})
	for _, kind := range []string{"ask", "comment", "message", "issue"} {
		add("an absent source", kind, missing)
	}
	for _, value := range []struct {
		name, issue, document string
	}{
		{"a private-project document", "ACME-1", privateDocument},
		{"an absent selected document", "ACME-1", missing},
	} {
		selectedAsk := ask(value.name+" ask", value.issue, "anchor", value.document)
		selectedComment := comment(value.name+" comment", scopeComment{issueKey: value.issue, anchor: value.document, replyTo: anchored})
		comment(value.name+" ask reply", scopeComment{issueKey: value.issue, askID: selectedAsk})
		reply(value.name+" comment reply", selectedComment)
	}
	for _, intermediate := range []struct {
		name, issue, document string
	}{
		{"a private intermediate", "PRIV-1", privateDocument},
		{"a reserved anchored intermediate", "ACME-1", notes},
	} {
		parent := comment(intermediate.name, scopeComment{issueKey: intermediate.issue, anchor: intermediate.document})
		parentAsk := ask(intermediate.name+" ask", intermediate.issue, "anchor", intermediate.document)
		if intermediate.issue == "ACME-1" {
			reserveForAuthor(t, tx, "comment", parent)
			reserveForAuthor(t, tx, "ask", parentAsk)
		}
		comment(intermediate.name+" comment reply", scopeComment{issueKey: "ACME-1", replyTo: parent})
		comment(intermediate.name+" ask reply", scopeComment{issueKey: "ACME-1", askID: parentAsk})
	}
	for _, reserved := range []struct {
		name, id string
	}{
		{"a reserved block ask", insertScopeBlockAsk(t, tx, "ACME-1", notes, "q3")},
		{"a reserved owner-document ask", insertScopeAsk(t, tx, nil, "artifact_id", project)},
		{"a reserved cross-issue spec ask", insertScopeAsk(t, tx, "ACME-3", "", nil)},
		{"a reserved no-scope ask", insertScopeAsk(t, tx, "ACME-2", "", nil)},
	} {
		add(reserved.name, "ask", reserved.id)
		reserveForAuthor(t, tx, "ask", reserved.id)
		root := comment("a comment under "+reserved.name, scopeComment{issueKey: "ACME-1", askID: reserved.id})
		reply("a later reply under "+reserved.name, reply("a reply under "+reserved.name, root))
		comment("an anchored-thread reply under "+reserved.name, scopeComment{issueKey: "ACME-1", askID: reserved.id, replyTo: anchored})
	}
	unquoted := append([]shape(nil), shapes...)
	for _, source := range unquoted {
		if source.Kind == "issue" {
			continue
		}
		add("a block quoted from "+source.name, "comment", quotingComment(t, tx, source.Kind+"/"+source.ID+"#b1"))
	}
	byKind := map[string][]string{}
	for _, source := range shapes {
		byKind[source.Kind] = append(byKind[source.Kind], source.ID)
	}
	for _, who := range []model.Actor{privateAuthor, privateReader, {}} {
		for _, viewer := range []*model.Viewer{nil, &referencedByAlice.viewer, &referencedByBob.viewer} {
			name := who.ID + "/ordinary"
			if viewer != nil {
				name = who.ID + "/viewer-" + viewer.Person
			}
			t.Run(name, func(t *testing.T) {
				for _, kind := range []string{"ask", "comment", "message"} {
					args := []any{byKind[kind], VisibilityArg(who)}
					scopes := nodeScopes{include: true, viewer: viewer}
					reader := scopes.reader(&args)
					list := newLoaderScopeList(scopes, kind, "$1::uuid[]", "$2", reader)
					column := ScopeColumn(kind, "source.id", "$2")
					if viewer != nil {
						column = loaderScopeColumn(kind, "source.id", "$2", reader)
					}
					statement := list.withScopes("") + `select source.id::text, ` + list.column(kind, "source.id") + `, ` + column + `
						from (select distinct id from unnest($1::uuid[]) roots (id)) source`
					rows, err := tx.Query(ctx, statement, args...)
					if err != nil {
						t.Fatalf("compare the %s scopes: %v", kind, err)
					}
					seen := map[string]bool{}
					for rows.Next() {
						var id string
						var batched, scalar *string
						if err := rows.Scan(&id, &batched, &scalar); err != nil {
							rows.Close()
							t.Fatalf("scan the %s scopes: %v", kind, err)
						}
						if seen[id] {
							t.Errorf("the %s list resolves root %s twice", kind, id)
						}
						seen[id] = true
						if model.ScopeNamed(batched) != model.ScopeNamed(scalar) {
							t.Errorf("the %s list resolves root %s to %v; the single-root form resolves to %v", kind, id, model.ScopeNamed(batched), model.ScopeNamed(scalar))
						}
					}
					rows.Close()
					if err := rows.Err(); err != nil {
						t.Fatalf("compare the %s scopes: %v", kind, err)
					}
					for _, id := range byKind[kind] {
						if !seen[id] {
							t.Errorf("the %s list omits root %s", kind, id)
						}
					}
				}
			})
		}
	}
	for _, spelling := range []string{"c1", strings.ToUpper(anchored), "{" + anchored + "}"} {
		var got, want *string
		id := store.CastableUUID(`$1::text`)
		rows := sourceScopeRows("comment", id, scopeVisibleAt("$2"), scopeRelations{})
		if err := tx.QueryRow(ctx, `select (select doc_id::text from (`+rows+`) scoped), `+ScopeColumn("comment", id, "$2"), spelling, VisibilityArg(privateReader)).Scan(&got, &want); err != nil {
			t.Fatalf("compare the root spelled %q: %v", spelling, err)
		}
		if model.ScopeNamed(got) != model.ScopeNamed(want) {
			t.Errorf("root %q: rows %v, scalar %v", spelling, model.ScopeNamed(got), model.ScopeNamed(want))
		}
	}
}
