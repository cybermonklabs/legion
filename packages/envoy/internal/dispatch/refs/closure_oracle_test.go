package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var closureOrigins = text.NewOrigins("https://dispatch.example")

// TestTheReferencesReadAnswersTheOneHopFixtureForEveryReader holds the references read (Closure)
// of the one-hop fixture, whose content holds every kind of link the read reads
// (newOneHopFixture), to the fixture's links, linked-from rows and members (checkAnswer) for every
// reader of edgeReaders: no node of the fixture is hidden from any of them.
func TestTheReferencesReadAnswersTheOneHopFixtureForEveryReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newOneHopFixture(t)
	for _, who := range edgeReaders {
		t.Run(edgeReaderName(who), func(t *testing.T) {
			who := recordedReader(t, fixture.database.Pool, who)
			references, err := Closure(ctx, fixture.database.Pool, who, fixture.issue, text.Origins{})
			if err != nil {
				t.Fatalf("read the references of %s: %v", fixture.issue, err)
			}
			fixture.checkAnswer(t, references)
		})
	}
}

// TestTheReferencesReadKeepsEachNodesAndParentsNamedDocument holds the named document of each node
// that links into the issue or that the issue's own comment links to, and of its parent, to the
// literal scope each case below expects, for every reader of edgeReaders. The references read
// answers no block, so the test takes a block's node from resolveNodes, which the read loads its
// nodes with.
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
	project, _ := createReferenceArtifact(t, tx, "", "ACME", "handbook")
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
		{"comment", loop, none, "comment", loop, none},
		{"comment", askReply, inSpec, "ask", ask.ID, inNotes},
		{"comment_block", commentBlock, absent, "comment", root, inNotes},
		{"message", message, inSpec, "issue", "ACME-2", none},
		{"message", messageReply, none, "message", message, inSpec},
		{"message", directMessage, none, "", "", absent},
		{"message", messageQuote, none, "block", messageBlock, inSpec},
		{"message_block", messageBlock, absent, "message", message, inSpec},
	}
	linking := createReferenceComment(t, tx, "ACME-1")
	var blocks []edgeRow
	for _, source := range cases {
		switch source.kind {
		case "artifact", "ask", "comment":
			insertReference(t, tx, source.kind, source.id, "issue", "ACME-1")
		case "issue", "message":
			insertReference(t, tx, "comment", linking, source.kind, source.id)
		default:
			blocks = append(blocks, edgeRow{otherKind: source.kind, otherID: source.id})
		}
	}
	for _, who := range edgeReaders {
		who = recordedReader(t, tx, who)
		got, err := Closure(ctx, tx, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("read for %s: %v", edgeReaderName(who), err)
		}
		resolved, err := resolveNodes(ctx, tx, who, true, allScopes, blocks)
		if err != nil {
			t.Fatalf("resolve the blocks for %s: %v", edgeReaderName(who), err)
		}
		nodes := map[string]model.GraphNode{}
		for _, link := range slices.Concat(got.Links, got.LinkedFrom) {
			nodes[link.Node.ID] = link.Node
		}
		for _, block := range resolved {
			nodes[block.ID] = block.GraphNode
		}
		for _, source := range cases {
			node, found := nodes[source.id]
			if !found {
				t.Errorf("read for %s omits %s %s", edgeReaderName(who), source.kind, source.id)
				continue
			}
			if node.QuestionDocument != source.scope {
				t.Errorf("%s %s for %s names scope %#v, want %#v", source.kind, source.id, edgeReaderName(who), node.QuestionDocument, source.scope)
			}
			if source.parentKind == "" {
				if node.Parent != nil {
					t.Errorf("%s %s names parent %#v, want none", source.kind, source.id, node.Parent)
				}
			} else if node.Parent == nil || node.Parent.Kind != source.parentKind || node.Parent.ID != source.parentID || node.Parent.QuestionDocument != source.parentScope {
				t.Errorf("%s %s for %s names parent %#v, want %s %s with scope %#v", source.kind, source.id, edgeReaderName(who), node.Parent, source.parentKind, source.parentID, source.parentScope)
			}
		}
	}
}

type reasoningPlacement struct {
	issue, parentKind, parentID, parentRef string
	version                                int
}

func reasoningPlacementOf(node model.GraphNode) reasoningPlacement {
	placement := reasoningPlacement{version: -1}
	if node.IssueKey != nil {
		placement.issue = *node.IssueKey
	}
	if node.Parent != nil {
		placement.parentKind, placement.parentID, placement.parentRef = node.Parent.Kind, node.Parent.ID, node.Parent.Ref
	}
	if node.ParentVersion != nil {
		placement.version = *node.ParentVersion
	}
	return placement
}

// TestTheReferencesReadPlacesALensOfARetiredDocumentAndWhatStandsBelowIt: a lens part of a
// document of ACME-2 that was versioned twice and then retired, a finding of that lens and a risk
// part of it are each mentioned by a comment of ACME-1. For every reader of edgeReaders, the
// references read places each at the issue, parent and parent version written below: the lens on its
// document at version 2, the document's last version, and the finding and the risk on the lens, with
// no version.
func TestTheReferencesReadPlacesALensOfARetiredDocumentAndWhatStandsBelowIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2"} {
		s.issue(key, nil, s.at(0))
	}
	retired, retiredKey := s.document("ACME-2", "retired-md", s.at(1))
	execFixture(t, s.tx, "version the retired document twice", `
		insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, retired)
	execFixture(t, s.tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired)
	const lens, risk = "66666666-6666-4666-8666-666666666661", "66666666-6666-4666-8666-666666666662"
	finding := graphstore.FindingID(lens, "f1")
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(2))
	s.storeNode(BlockNodeKind, finding, "ACME", s.at(2))
	s.storeNode(graphstore.KindRisk, risk, "ACME", s.at(2))
	s.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, graphstore.KindArtifact, retiredKey, s.at(2))
	s.storeTuple(BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens, s.at(2))
	s.storeTuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, graphstore.KindLens, lens, s.at(2))
	want := map[[2]string]reasoningPlacement{
		{graphstore.KindLens, lens}:         {issue: "ACME-2", parentKind: graphstore.KindArtifact, parentID: retired, parentRef: "dispatch://ACME-2/artifact/retired-md@v2", version: 2},
		{graphstore.KindLensBlock, finding}: {issue: "ACME-2", parentKind: graphstore.KindLens, parentID: lens, parentRef: "dispatch://lens/" + lens, version: -1},
		{graphstore.KindRisk, risk}:         {issue: "ACME-2", parentKind: graphstore.KindLens, parentID: lens, parentRef: "dispatch://lens/" + lens, version: -1},
	}
	linking := s.comment("ACME-1", nil, s.at(3))
	insertReference(t, s.tx, "comment", linking, graphstore.KindLens, lens)
	insertReference(t, s.tx, "comment", linking, BlockNodeKind, finding)
	insertReference(t, s.tx, "comment", linking, graphstore.KindRisk, risk)
	s.commit()
	for _, who := range edgeReaders {
		who = recordedReader(t, database.Pool, who)
		got, err := Closure(ctx, database.Pool, who, "ACME-1", closureOrigins)
		if err != nil {
			t.Fatalf("the read for %s: %v", edgeReaderName(who), err)
		}
		placed := map[[2]string]reasoningPlacement{}
		for _, link := range got.Links {
			placed[[2]string{graphstore.AddressKind(link.Node.Kind, link.Node.ID), link.Node.ID}] = reasoningPlacementOf(link.Node)
		}
		for row, placement := range want {
			if found, held := placed[row]; !held {
				t.Errorf("the read for %s answers no %s %s", edgeReaderName(who), row[0], row[1])
			} else if found != placement {
				t.Errorf("%s %s for %s is placed at %+v, want %+v", row[0], row[1], edgeReaderName(who), found, placement)
			}
		}
	}
}
