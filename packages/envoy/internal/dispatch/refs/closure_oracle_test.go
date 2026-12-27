package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var closureOrigins = text.NewOrigins("https://dispatch.example")

// The references read (Closure) answers, for every reader of edgeReaders, what main 2847aebb's
// read answers (main2847aebbClosure): its out and in statements and its loaders, frozen as that
// build rendered them and assembled as it assembled them, with the question_document members the
// incorporated main adds named from each source's own scope beside them
// (incorporatedClosureDocuments). The answers are compared as the JSON the routes write of them,
// byte for byte: the members, the links and the linked-from rows, each with its node, its name,
// its kinds, its via and its named documents.
//
// The comparison runs on the three shapes of issue (seedReferencesShape: the issue with the 2nd
// most 503s on production, about 12,000 links in and 8,000 comments linking it; a sparse issue; an
// issue whose blocks far outnumber the links into its content), each with links planted into it
// from nodes reserved for another author and from a private project (seedReferencesPlants), each
// shape tested on its own (TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s and
// the tests beside it); and here on the one-hop fixture, whose content holds every kind of link the
// read reads (newOneHopFixture), and on 50 random graphs (loadRandomGraphs), whose links reach
// documents, blocks and blocks no version holds. A separate fixture puts direct block-source rows
// in refs, including a block whose document moved, so the inbound statement sends both block ids
// to the frozen and current block loaders.
//
// It is not vacuous: on each shape the answers hold rows of each list, of documents, comments,
// asks and messages linking in, and alice's answer differs from bob's, since the shapes reserve
// nodes for alice, among them citing asks and messages and near issues the issue's comments
// mention, which the read leaves to their loaders' visibility alone: with the visibility test of
// the issue, the ask or the message loader taken out, the comparison fails. Its control: main's in
// statement with its test that a link read by a range ends at a current block of the issue's
// content taken out, which then answers the links into the blocks no row holds, fails the
// comparison with main on the shapes. The block-source fixture compares the two loaders through
// Closure itself and fails when the sparse-list document filter is removed; the edge-read oracle
// TestTheEdgeReadResolvesBlocksAsMain2847aebb exercises the same moved document through refs.Edges.
func TestTheReferencesReadAnswersAsMain2847aebb(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("direct references from blocks after a document moves", func(t *testing.T) {
		database := storetest.Open(t)
		seedMovedDocument(t, database.Pool)
		seedInOneTransaction(t, ctx, database.Pool, "direct block references", []struct{ what, statement string }{
			{"create an outside document", `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				values (md5('mov-outside')::uuid, 'MOV-2', 'MOV', 'outside', 'Outside', 'doc', '{"kind":"user","id":"alice"}')`},
			{"version the outside document", `
				insert into artifact_versions (artifact_id, number, authors)
				values (md5('mov-outside')::uuid, 1, '[{"kind":"user","id":"alice"}]')`},
			{"write its block", `
				insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values (md5('mov-outside')::uuid, 'b1', 'MOV-2/outside#b1', 'paragraph', 'sha', 'Outside block', 1, now())`},
			{"link the issue directly from both blocks", `
				insert into refs (from_kind, from_id, to_kind, to_id, kind) values
				('block', 'MOV-1/moved#b1', 'issue', 'MOV-1', 'mentions'),
				('block', 'MOV-2/outside#b1', 'issue', 'MOV-1', 'mentions')`},
		})
		sources := []plantedSource{
			{BlockNodeKind, "MOV-1/moved#b1", "a block whose document moved"},
			{BlockNodeKind, "MOV-2/outside#b1", "a block whose document stayed"},
		}
		for _, who := range edgeReaders {
			want, err := main2847aebbClosure(t, ctx, database.Pool, who, "MOV-1", closureOrigins)
			if err != nil {
				t.Fatalf("main's read for %s: %v", edgeReaderName(who), err)
			}
			named := linkedFrom(want, sources)
			if len(named) != 1 || named[0].id != "MOV-2/outside#b1" {
				t.Fatalf("main's read for %s names %v; want only the outside block, so the comparison exercises the moved block", edgeReaderName(who), named)
			}
			got, err := Closure(ctx, database.Pool, who, "MOV-1", closureOrigins)
			if err != nil {
				t.Fatalf("the read for %s: %v", edgeReaderName(who), err)
			}
			if marshalReferences(t, got) != marshalReferences(t, want) {
				t.Errorf("the references of MOV-1 for %s differ from main's:\n%s", edgeReaderName(who), referencesDiff(t, got, want))
			}
		}
	})
	t.Run("the one-hop fixture", func(t *testing.T) {
		fixture := newOneHopFixture(t)
		for _, who := range edgeReaders {
			requireMainsAnswer(t, ctx, fixture.database.Pool, who, fixture.issue)
		}
	})
	t.Run("50 random graphs", func(t *testing.T) {
		database := storetest.Open(t)
		for _, graph := range loadRandomGraphs(t, database, 0, 50) {
			requireMainsAnswer(t, ctx, database.Pool, model.ServerReader, graph.issue)
		}
	})
}

// TestTheReferencesReadKeepsEachNodesAndParentsNamedDocument uses literal scope expectations so
// a shared mistake in the current loader and the frozen oracle cannot make their JSON agree.
func TestTheReferencesReadKeepsEachNodesAndParentsNamedDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "ACME")
	for number, issue := range []string{"ACME-1", "ACME-2", "ACME-3"} {
		insertResolverIssue(t, tx, issue, number+1)
	}
	spec := insertScopeDocument(t, tx, "ACME-2", "spec", true)
	notes := insertScopeDocument(t, tx, "ACME-2", "notes", false)
	secret := insertScopeDocument(t, tx, "ACME-2", "secret", false)
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")
	reserveForAuthor(t, tx, "artifact", documentAddress(t, tx, secret))
	documentBlock := documentAddress(t, tx, notes) + "#b1"
	insertDocumentBlock(t, tx, notes, "b1", documentBlock)

	root := insertIndexedItem(t, tx, ItemComment, "ACME-2", "A comment with a block.")
	if _, err := tx.Exec(ctx, `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, root, notes); err != nil {
		t.Fatal(err)
	}
	commentBlock := "comment/" + root + "#b1"
	child := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", anchor: spec, replyTo: root})
	inherited := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-3", replyTo: root})
	quoted := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", anchor: spec, replyTo: root})
	if _, err := tx.Exec(ctx, `update comments set replies_to_block = $2 where id = $1`, quoted, commentBlock); err != nil {
		t.Fatal(err)
	}
	bare := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-3"})
	reserved := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", anchor: secret})
	privateRoot := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", anchor: notes})
	reserveForAuthor(t, tx, "comment", privateRoot)
	privateReply := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", replyTo: privateRoot})
	loop := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2"})
	if _, err := tx.Exec(ctx, `update comments set reply_to = id where id = $1`, loop); err != nil {
		t.Fatal(err)
	}
	ask := insertAsk(t, tx, "ACME-2", "Which document?", model.AskOption{Label: "Use the notes"})
	indexAskPartsAt(t, tx, ask, 1)
	if _, err := tx.Exec(ctx, `
		update asks set anchor = jsonb_build_object('artifact_id', $2::text),
		                block_artifact_id = $3::uuid, block_id = 'q1'
		where id = $1`, ask.ID, spec, notes); err != nil {
		t.Fatal(err)
	}
	askReply := insertScopeComment(t, tx, scopeComment{issueKey: "ACME-2", anchor: spec, askID: ask.ID})
	message := insertIndexedItem(t, tx, ItemMessage, "ACME-2", "A message with a block.")
	messageBlock := "message/" + message + "#b1"
	messageReply := insertScopeMessage(t, tx, "ACME-3")
	directMessage := insertScopeMessage(t, tx, "")
	messageQuote := insertScopeMessage(t, tx, "ACME-3")
	if _, err := tx.Exec(ctx, `
		update messages set in_reply_to = $1::uuid,
		                    replies_to_block = case when id = $3::uuid then $4::text end
		where id = any($2::uuid[])`, message, []string{messageReply, messageQuote}, messageQuote, messageBlock); err != nil {
		t.Fatal(err)
	}

	absent := model.TextScope{}
	none := model.TextScope{Named: true}
	inSpec := model.TextScope{Named: true, Document: spec}
	inNotes := model.TextScope{Named: true, Document: notes}
	cases := []struct {
		kind, id             string
		scope                model.TextScope
		parentKind, parentID string
		parentScope          model.TextScope
	}{
		{"issue", "ACME-2", absent, "", "", absent},
		{"artifact", notes, inNotes, "issue", "ACME-2", none},
		{"artifact", project, model.TextScope{Named: true, Document: project}, "", "", absent},
		{"block", documentBlock, absent, "artifact", notes, inNotes},
		{"ask", ask.ID, inNotes, "artifact", spec, inSpec},
		{"ask_block", "ask/" + ask.ID + "#b1", absent, "ask", ask.ID, inNotes},
		{"comment", root, inNotes, "artifact", notes, inNotes},
		{"comment", child, inSpec, "comment", root, inNotes},
		{"comment", inherited, inNotes, "comment", root, inNotes},
		{"comment", quoted, inSpec, "block", commentBlock, inNotes},
		{"comment", bare, none, "issue", "ACME-3", none},
		{"comment", reserved, none, "artifact", secret, model.TextScope{Named: true, Document: secret}},
		{"comment", privateReply, none, "comment", privateRoot, none},
		{"comment", loop, none, "comment", loop, none},
		{"comment", askReply, inSpec, "ask", ask.ID, inNotes},
		{"comment_block", commentBlock, absent, "comment", root, inNotes},
		{"message", message, inSpec, "issue", "ACME-2", none},
		{"message", messageReply, none, "message", message, inSpec},
		{"message", directMessage, none, "", "", absent},
		{"message", messageQuote, none, "block", messageBlock, inSpec},
		{"message_block", messageBlock, absent, "message", message, inSpec},
	}
	for _, source := range cases {
		insertReference(t, tx, source.kind, source.id, "issue", "ACME-1")
	}
	type reservation struct {
		issue, issueProject, project, document string
		author                                 model.Actor
	}
	reservations := map[string]reservation{}
	for _, source := range []struct{ id, kind, parent, document string }{
		{reserved, "artifact", secret, secret},
		{privateReply, "comment", privateRoot, notes},
	} {
		fact := reservation{document: source.document}
		var author []byte
		if err := tx.QueryRow(ctx, `
			select own.key, own.project_key, coalesce(document.project_key, parent_issue.project_key), mark.made_by
			from comments source
			join issues own on own.key = source.issue_key
			left join artifacts document on $2 = 'artifact' and document.id::text = $3
			left join comments parent on $2 = 'comment' and parent.id::text = $3
			left join issues parent_issue on parent_issue.key = parent.issue_key
			join graph_nodes mark on mark.kind = $2
				and mark.id = case when $2 = 'artifact' then document.ref_key else parent.id::text end
			where source.id = $1::uuid and mark.visibility = 'author'`,
			source.id, source.kind, source.parent).Scan(&fact.issue, &fact.issueProject, &fact.project, &author); err != nil {
			t.Fatalf("read the fixture's reserved parent of %s: %v", source.id, err)
		}
		if err := json.Unmarshal(author, &fact.author); err != nil {
			t.Fatalf("decode the reserved parent's author: %v", err)
		}
		reservations[source.id] = fact
	}
	for _, who := range edgeReaders {
		want, err := main2847aebbClosure(t, ctx, tx, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("frozen read for %s: %v", edgeReaderName(who), err)
		}
		openDocuments := map[string]string{}
		for _, source := range cases {
			index := slices.IndexFunc(want.LinkedFrom, func(link model.ReferenceLink) bool {
				return link.Node.ID == source.id
			})
			if index < 0 {
				t.Errorf("frozen read for %s omits %s %s", edgeReaderName(who), source.kind, source.id)
				continue
			}
			scope := source.scope
			parentKind, parentID, parentScope := source.parentKind, source.parentID, source.parentScope
			openDocument := false
			if fact, reservedParent := reservations[source.id]; reservedParent {
				if who.Viewer == nil {
					t.Fatalf("%s carries no viewer", edgeReaderName(who))
				}
				seesProject := func(project string) bool {
					return who.Viewer.All || slices.Contains(who.Viewer.Sees, project)
				}
				if !seesProject(fact.issueProject) {
					t.Fatalf("%s cannot read the fixture's fallback issue %s", edgeReaderName(who), fact.issue)
				}
				if who.SameAs(fact.author) && seesProject(fact.project) {
					scope = model.TextScope{Named: true, Document: fact.document}
					if source.id == privateReply {
						parentScope = scope
					}
				} else {
					parentKind, parentID, parentScope = "issue", fact.issue, none
					want.LinkedFrom[index].Node.Parent = &model.NodeParent{
						Kind: parentKind, ID: parentID, Ref: "dispatch://" + parentID,
						NamedDocument: model.NamedDocument{QuestionDocument: parentScope},
					}
					want.LinkedFrom[index].Node.ParentVersion = nil
					openDocuments[source.id] = fact.document
					openDocument = true
				}
			}
			node := want.LinkedFrom[index].Node
			if !openDocument && node.QuestionDocument != scope {
				t.Errorf("%s %s for %s names scope %#v, want %#v", source.kind, source.id, edgeReaderName(who), node.QuestionDocument, scope)
			}
			if parentKind == "" {
				if node.Parent != nil {
					t.Errorf("%s %s names parent %#v, want none", source.kind, source.id, node.Parent)
				}
			} else if node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID || node.Parent.QuestionDocument != parentScope {
				t.Errorf("%s %s for %s names parent %#v, want %s %s with scope %#v", source.kind, source.id, edgeReaderName(who), node.Parent, parentKind, parentID, parentScope)
			}
		}
		got, err := Closure(ctx, tx, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("current read for %s: %v", edgeReaderName(who), err)
		}
		for _, link := range got.LinkedFrom {
			if document, open := openDocuments[link.Node.ID]; open {
				if link.Node.ID == reserved {
					if link.Node.QuestionDocument != none {
						t.Errorf("%s names scope %#v for %s, who may not read its own anchor %s; want %#v", link.Node.ID, link.Node.QuestionDocument, edgeReaderName(who), document, none)
					}
				} else if link.Node.QuestionDocument.Document == document {
					t.Errorf("%s names document %s through a parent %s may not read", link.Node.ID, document, edgeReaderName(who))
				}
				fact := reservations[link.Node.ID]
				if parent := link.Node.Parent; parent == nil || parent.Kind != "issue" || parent.ID != fact.issue || link.Node.ParentVersion != nil {
					t.Errorf("%s for %s names parent %#v version %v, want its own fixture issue %s with no version",
						link.Node.ID, edgeReaderName(who), parent, link.Node.ParentVersion, fact.issue)
				}
			}
		}
		compared := func(answer References) string {
			answer.LinkedFrom = slices.Clone(answer.LinkedFrom)
			for index := range answer.LinkedFrom {
				if _, open := openDocuments[answer.LinkedFrom[index].Node.ID]; open {
					answer.LinkedFrom[index].Node.NamedDocument = model.NamedDocument{}
				}
			}
			return marshalReferences(t, answer)
		}
		if compared(got) != compared(want) {
			t.Errorf("named documents for %s differ from the full-seed oracle with withheld parents:\ngot %s\nwant %s", edgeReaderName(who), compared(got), compared(want))
		}
	}
}

func requireShapeAnswersAsMain2847aebb(t *testing.T, shape referencesShape, readers []model.Actor) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
	seedReferencesPlants(t, database.Pool, "SHAPE-1")
	answers := map[string]string{}
	for _, who := range readers {
		answers[edgeReaderName(who)] = requireMainsAnswer(t, ctx, database.Pool, who, "SHAPE-1")
	}
	if alice, held := answers[edgeReaderName(model.Actor{Kind: "user", ID: "alice"})]; held {
		if alice == answers[edgeReaderName(model.Actor{Kind: "user", ID: "bob"})] {
			t.Errorf("alice and bob read the same references of %s, so the comparison holds no node reserved for an author", shape.name)
		}
		var references References
		if err := json.Unmarshal([]byte(alice), &references); err != nil {
			t.Fatal(err)
		}
		requireEveryListHolds(t, shape.name, references)
	}

	control := refstest.Main2847aebbClosure(t)
	cut := `
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)`
	if strings.Count(control.In, cut) != 5 {
		t.Fatalf("main's in statement holds its range reads' test of targets %d times, not once for each of the five link tables", strings.Count(control.In, cut))
	}
	control.In = strings.ReplaceAll(control.In, cut, "")
	differs := false
	for _, who := range readers {
		cutAnswer, err := frozenClosure(ctx, database.Pool, who, "SHAPE-1", closureOrigins, control)
		if err != nil {
			t.Fatalf("the control's read for %s: %v", edgeReaderName(who), err)
		}
		if marshalReferences(t, cutAnswer) != answers[edgeReaderName(who)] {
			differs = true
		}
	}
	if !differs {
		t.Errorf("main's in statement without its range reads' test of targets answers main's references of %s for every reader, so the comparison cannot see a link into a block no row holds", shape.name)
	}
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on the shape of the issue with the 2nd
// most 503s on production, for the anonymous reader, alice and bob, with its control.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503s(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, linkedShape, edgeReaders[:3])
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503sForTheOtherReaders is that
// comparison for the other readers of edgeReaders: carol, frank and a proven session.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfThe2ndMost503sForTheOtherReaders(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, linkedShape, edgeReaders[3:])
}

// TestTheReferencesReadAnswersAsMain2847aebbOnASparseIssue is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on a sparse issue.
func TestTheReferencesReadAnswersAsMain2847aebbOnASparseIssue(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, sparseShape, edgeReaders)
}

// TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfManyBlocks is
// TestTheReferencesReadAnswersAsMain2847aebb's comparison on an issue whose blocks far outnumber
// the links into its content.
func TestTheReferencesReadAnswersAsMain2847aebbOnAnIssueOfManyBlocks(t *testing.T) {
	t.Parallel()
	requireShapeAnswersAsMain2847aebb(t, blockyShape, edgeReaders)
}

func requireMainsAnswer(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, issueKey string) string {
	t.Helper()
	want, err := main2847aebbClosure(t, ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("main's read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	got, err := Closure(ctx, q, who, issueKey, closureOrigins)
	if err != nil {
		t.Fatalf("the read of %s for %s: %v", issueKey, edgeReaderName(who), err)
	}
	wantJSON, gotJSON := marshalReferences(t, want), marshalReferences(t, got)
	if gotJSON != wantJSON {
		t.Errorf("the references of %s for %s differ from main's:\n%s", issueKey, edgeReaderName(who), referencesDiff(t, got, want))
	}
	return wantJSON
}

func requireEveryListHolds(t *testing.T, name string, references References) {
	t.Helper()
	if len(references.Members) == 0 || len(references.Links) == 0 || len(references.LinkedFrom) == 0 {
		t.Errorf("the references of %s hold %d members, %d links and %d linked-from rows; the comparison needs rows of each",
			name, len(references.Members), len(references.Links), len(references.LinkedFrom))
	}
	kinds := map[string]bool{}
	for _, link := range references.LinkedFrom {
		kinds[link.Node.Kind] = true
	}
	for _, kind := range []string{"artifact", "comment"} {
		if !kinds[kind] {
			t.Errorf("no node of kind %s links into %s, so the comparison reads none of its loader's rows", kind, name)
		}
	}
}

func marshalReferences(t *testing.T, references References) string {
	t.Helper()
	encoded, err := json.Marshal(references)
	if err != nil {
		t.Fatalf("encode the references: %v", err)
	}
	return string(encoded)
}

func referencesDiff(t *testing.T, got, want References) string {
	t.Helper()
	lines := func(rows any) []string {
		encoded, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(encoded, &items); err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(items))
		for index, item := range items {
			out[index] = string(item)
		}
		return out
	}
	var problems []string
	for _, list := range []struct {
		name      string
		got, want []string
	}{
		{"members", lines(got.Members), lines(want.Members)},
		{"links", lines(got.Links), lines(want.Links)},
		{"linked_from", lines(got.LinkedFrom), lines(want.LinkedFrom)},
	} {
		var missing, extra []string
		for _, row := range list.want {
			if !slices.Contains(list.got, row) {
				missing = append(missing, row)
			}
		}
		for _, row := range list.got {
			if !slices.Contains(list.want, row) {
				extra = append(extra, row)
			}
		}
		if len(missing) > 0 || len(extra) > 0 || len(list.got) != len(list.want) {
			problems = append(problems, fmt.Sprintf("%s: %d rows, main %d; %d of main's missing, first %v; %d not main's, first %v",
				list.name, len(list.got), len(list.want), len(missing), firstRows(missing, 3), len(extra), firstRows(extra, 3)))
		}
	}
	if len(problems) == 0 {
		return "the same rows in another order"
	}
	return strings.Join(problems, "\n")
}

func firstRows(rows []string, n int) []string {
	return rows[:min(n, len(rows))]
}
