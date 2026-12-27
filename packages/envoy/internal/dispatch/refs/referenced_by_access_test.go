package refs

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// On the main seed with a link from the private project PRIV of each source kind the list draws -
// a child issue and a block of a comment, both on the first page, a document, an ask, a comment and
// a message in their own text, a block of a document, of an ask and of a message, a component, a
// lens, a constraint and a risk, a conversation file of a session tied to alice alone and a
// comment's block on it, a role of PRIV and a session that acted in PRIV, a page of that role and a
// page of that session, each held to the rule of the role or session it names, and an issue whose
// link is the list's last - the reader who reads PRIV gets the whole read's list, and the reader
// who does not gets it without those rows and a count as many lower, whose last page ends a full
// page and says no row follows; a person every reader here may read is on both readers' pages; a
// comment of ACME-2 anchored to the document of PRIV names it only to the reader who reads PRIV. A
// reader whose viewer reads every row gets PRIV's rows and names, held still to what the seed
// reserves for alice. The child issue of PRIV is no issue to the reader who does not read PRIV.
func TestReferencedByPagesAndCountLeaveOutAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, true)
	ctx := context.Background()
	private := fixture.privateRows
	privateReplyOf := func(joined []Edge) (model.GraphNode, bool) {
		at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.Kind == "comment" && edge.Node.ID == fixture.privateReply })
		if at < 0 {
			return model.GraphNode{}, false
		}
		return joined[at].Node, true
	}
	namesPrivateDocument := func(node model.GraphNode) bool {
		return node.Parent != nil && node.Parent.Kind == "artifact" && node.Parent.ID == fixture.privateDocument &&
			node.ParentVersion != nil && *node.ParentVersion == 1
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, pair := range [][2]referencedByReader{{referencedByAlice, referencedByBob}, {referencedByListingSession, referencedByUnlistedSession}} {
			reads, notReads := pair[0], pair[1]
			t.Run(string(surface)+"/"+notReads.name, func(t *testing.T) {
				readsQuery, notReadsQuery := referencedByQueryFor(fixture.issue, surface, reads), referencedByQueryFor(fixture.issue, surface, notReads)
				readsJoined, _ := joinPages(t, ctx, fixture.database.Pool, privateAuthor, readsQuery, 20)
				notReadsJoined, _ := joinPages(t, ctx, fixture.database.Pool, privateAuthor, notReadsQuery, 20)
				want := referencedByOracle(t, fixture.database.Pool, privateAuthor, readsQuery)
				if !reflect.DeepEqual(readsJoined, want.edges) {
					t.Fatalf("the pages %s joins hold\n  %s\nthe whole read's list is\n  %s", reads.name, edgeNames(readsJoined), edgeNames(want.edges))
				}
				for _, row := range private {
					if !slices.ContainsFunc(readsJoined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages %s joins hold no %s from %s %s: %s", reads.name, row.kind, row.nodeKind, row.nodeID, edgeNames(readsJoined))
					}
					if slices.ContainsFunc(notReadsJoined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages %s joins hold the %s from %s %s of PRIV", notReads.name, row.kind, row.nodeKind, row.nodeID)
					}
				}
				person := referencedByArmRow{"mentions", graphstore.KindPerson, fixture.everyReadersPerson}
				for name, joined := range map[string][]Edge{reads.name: readsJoined, notReads.name: notReadsJoined} {
					if !slices.ContainsFunc(joined, func(edge Edge) bool { return rowOf(edge) == person }) {
						t.Errorf("the pages %s joins hold no %s from the person %s, whom every reader here may read", name, person.kind, person.nodeID)
					}
				}
				for _, row := range private[:2] {
					if at := slices.IndexFunc(readsJoined, func(edge Edge) bool { return rowOf(edge) == row }); at < 0 || at >= 20 {
						t.Errorf("the pages %s joins hold the %s from %s %s at %d; want it on the first page of 20", reads.name, row.kind, row.nodeKind, row.nodeID, at)
					}
				}
				if len(readsJoined) == 0 || len(notReadsJoined) == 0 {
					t.Fatalf("the pages %s joins hold %d rows and those %s joins %d; want rows for both", reads.name, len(readsJoined), notReads.name, len(notReadsJoined))
				}
				if end := readsJoined[len(readsJoined)-1]; rowOf(end) != fixture.privateEnd {
					t.Errorf("the pages %s joins end at %s; want the %s from %s %s", reads.name, edgeNames([]Edge{end}), fixture.privateEnd.kind,
						fixture.privateEnd.nodeKind, fixture.privateEnd.nodeID)
				}
				size := 20
				for len(notReadsJoined)%size != 0 {
					size--
				}
				last, err := ReferencedByRows(ctx, fixture.database.Pool, privateAuthor, notReadsQuery, len(notReadsJoined)-size, size)
				if err != nil {
					t.Fatalf("read the last page of %s: %v", notReads.name, err)
				}
				if len(last.Edges) != size || last.More {
					t.Errorf("the page of %d rows at %d of the %d rows %s reads holds %d rows and says more %t; want a full page and no row to follow",
						size, len(notReadsJoined)-size, len(notReadsJoined), notReads.name, len(last.Edges), last.More)
				}
				notReadsWant := fixture.oracle(t, referencedByReader{notReads.name + " as alice", privateAuthor, notReads.viewer}, notReadsQuery)
				if !reflect.DeepEqual(notReadsJoined, notReadsWant.edges) {
					t.Errorf("the pages %s joins hold\n  %s\nwant the list less PRIV's rows, naming no document of PRIV\n  %s%s",
						notReads.name, edgeNames(notReadsJoined), edgeNames(notReadsWant.edges), firstDifferingRow(notReadsJoined, notReadsWant.edges))
				}
				for _, read := range []struct {
					reader referencedByReader
					joined []Edge
					named  bool
				}{{reads, readsJoined, true}, {notReads, notReadsJoined, false}} {
					node, found := privateReplyOf(read.joined)
					switch {
					case !found:
						t.Errorf("the pages %s joins hold no comment anchored to a document of PRIV: %s", read.reader.name, edgeNames(read.joined))
					case read.named && !namesPrivateDocument(node):
						t.Errorf("the pages %s joins answer the comment anchored to a document of PRIV with the parent %+v; want that document at version 1",
							read.reader.name, node.Parent)
					case !read.named && (node.Parent != nil || node.ParentVersion != nil):
						t.Errorf("the pages %s joins answer the comment anchored to a document of PRIV with the parent %+v (a version %t); want none",
							read.reader.name, node.Parent, node.ParentVersion != nil)
					}
					if found {
						want := ""
						if read.named {
							want = fixture.privateDocument
						}
						assertReferencedByScopeJSON(t, "the anchored comment of "+read.reader.name, node, want)
					}
				}
				readsCount, err := ReferencedByCount(ctx, fixture.database.Pool, privateAuthor, readsQuery)
				if err != nil {
					t.Fatalf("count the list for %s: %v", reads.name, err)
				}
				notReadsCount, err := ReferencedByCount(ctx, fixture.database.Pool, privateAuthor, notReadsQuery)
				if err != nil {
					t.Fatalf("count the list for %s: %v", notReads.name, err)
				}
				if readsCount != len(readsJoined) || notReadsCount != readsCount-len(private) {
					t.Errorf("the counts are %d for %s and %d for %s; want %d and %d", readsCount, reads.name, notReadsCount, notReads.name,
						len(readsJoined), len(readsJoined)-len(private))
				}
			})
		}
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, reader := range []referencedByReader{referencedByAllAlice, referencedByAllBob} {
			t.Run("a viewer that reads every row/"+string(surface)+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, surface, reader)
				joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
				for _, row := range private {
					if !slices.ContainsFunc(joined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages joined hold no %s from %s %s: %s", row.kind, row.nodeKind, row.nodeID, edgeNames(joined))
					}
				}
				if node, found := privateReplyOf(joined); !found || !namesPrivateDocument(node) {
					t.Errorf("the pages joined answer the comment anchored to a document of PRIV with the parent %+v (a row %t); want that document at version 1",
						node.Parent, found)
				}
				want := fixture.oracle(t, reader, query)
				if !reflect.DeepEqual(joined, want.edges) {
					t.Errorf("the pages joined hold\n  %s\nwant the whole read's list less what the seed reserves for alice from another reader\n  %s%s",
						edgeNames(joined), edgeNames(want.edges), firstDifferingRow(joined, want.edges))
				}
				count, err := ReferencedByCount(ctx, fixture.database.Pool, reader.who, query)
				if err != nil {
					t.Fatalf("count the list: %v", err)
				}
				if count != len(want.edges) {
					t.Errorf("the count is %d; the whole read's list less what the reader may not read holds %d", count, len(want.edges))
				}
			})
		}
	}
	t.Run("an issue of a project the reader may not read", func(t *testing.T) {
		for _, read := range []struct {
			reader referencedByReader
			reads  bool
		}{{referencedByAlice, true}, {referencedByBob, false}, {referencedByListingSession, true}, {referencedByUnlistedSession, false}} {
			recorder := &statementRecorder{Queryer: fixture.database.Pool}
			page, err := ReferencedByRows(ctx, recorder, privateAuthor, referencedByQueryFor(fixture.privateIssue, ReferencedByDetails, read.reader), 0, 20)
			if err != nil {
				t.Fatalf("read the first page of %s for %s: %v", fixture.privateIssue, read.reader.name, err)
			}
			node := page.Node.ID == fixture.privateIssue
			walked := slices.ContainsFunc(recorder.statements, func(statement recordedStatement) bool { return statement.sql == candidatesStatement() })
			if node != read.reads || walked != read.reads {
				t.Errorf("the page of %s for %s holds its node %v and read its candidates %v; want %v and %v",
					fixture.privateIssue, read.reader.name, node, walked, read.reads, read.reads)
			}
			if !read.reads && (page.Node.Kind != "" || len(page.Edges) != 0 || page.More) {
				t.Errorf("the page of %s for %s is %+v; want no node and no row", fixture.privateIssue, read.reader.name, page)
			}
		}
	})
}

func assertReferencedByScopeJSON(t *testing.T, name string, value any, document string) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	want := "null"
	if document != "" {
		want = `"` + document + `"`
	}
	if got, named := fields["question_document"]; !named || string(got) != want {
		t.Errorf("%s has question_document %s (present %t); want %s", name, got, named, want)
	}
}

func TestReferencedByScopeDocumentsRespectReaderAccess(t *testing.T) {
	t.Parallel()
	requireReferencedByScopeDocuments(t, false)
}

func TestReferencedByScopeDocumentsObserveAccessFallbackAndAuthorStops(t *testing.T) {
	t.Parallel()
	requireReferencedByScopeDocuments(t, true)
}

func requireReferencedByScopeDocuments(t *testing.T, authorVisibility bool) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	for _, issue := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "PRIV-1"} {
		seed.issue(issue, nil, seed.at(0))
	}
	spec := insertScopeDocument(t, seed.tx, "ACME-2", "spec", true)
	messageSpec := insertScopeDocument(t, seed.tx, "ACME-3", "spec", true)
	projectDocument, _ := seed.documentIn("PRIV", "", "private-md", seed.at(1))
	type anchorCase struct {
		name, issue, document, bob string
	}
	shapes := []anchorCase{
		{"project-hidden anchor", "ACME-2", projectDocument, ""},
		{"project-hidden anchor without a fallback", "ACME-4", projectDocument, ""},
	}
	if authorVisibility {
		reservedDocument, reservedAddress := seed.document("", "reserved-scope-md", seed.at(1))
		compoundDocument, compoundAddress := seed.documentIn("PRIV", "", "reserved-private-md", seed.at(1))
		reserveForAuthor(t, seed.tx, "artifact", reservedAddress)
		reserveForAuthor(t, seed.tx, "artifact", compoundAddress)
		reserveForAuthor(t, seed.tx, "artifact", documentAddress(t, seed.tx, messageSpec))
		shapes = []anchorCase{
			{"reservation-hidden anchor", "ACME-2", reservedDocument, ""},
			{"reserved and project-hidden anchor", "ACME-2", compoundDocument, ""},
		}
	}
	execFixture(t, seed.tx, "place the scope conversation in PRIV", `
		insert into session_projects (session_id, project_key) values ('scope-conversation', 'PRIV')`)
	execFixture(t, seed.tx, "mark the scope conversation's projects filled", `insert into session_projects_filled default values`)
	execFixture(t, seed.tx, "tie the scope conversation to alice", `
		insert into session_owners (session_id, login) values ('scope-conversation', 'alice')`)
	conversationDocument := scanFixture(t, seed.tx, "write the conversation's scope document", `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('scope-conversation', 'scope-md', 'Scope', 'doc', '{"kind":"user","id":"alice"}') returning id::text`)
	hiddenFromBob := func(reader referencedByReader) bool { return reader.who == privateReader }
	var items []referencedByItem
	for _, document := range []string{projectDocument, conversationDocument} {
		items = append(items, referencedByHiddenDocument("the withheld scope document", hiddenFromBob, document))
	}
	if !authorVisibility {
		shapes = append(shapes, anchorCase{"conversation-hidden anchor", "ACME-2", conversationDocument, ""})
	}

	type fieldCase struct {
		name, kind, id, alice, bob string
		parentKind, parentID       string
		parent                     bool
	}
	var cases []fieldCase
	minute := 200
	cite := func(kind, id string) {
		minute--
		seed.mention(kind, id, "ACME-1", seed.at(minute))
	}
	for _, shape := range shapes {
		ask := insertScopeAsk(t, seed.tx, shape.issue, "anchor", shape.document)
		comment := insertScopeComment(t, seed.tx, scopeComment{issueKey: shape.issue, anchor: shape.document})
		for _, item := range []struct{ kind, id string }{{"ask", ask}, {"comment", comment}} {
			cite(item.kind, item.id)
			cases = append(cases, fieldCase{name: shape.name + "/" + item.kind, kind: item.kind, id: item.id, alice: shape.document, bob: shape.bob})
			replySource := scopeComment{issueKey: shape.issue, askID: item.id}
			if item.kind == "comment" {
				replySource.askID, replySource.replyTo = "", item.id
			}
			reply := insertScopeComment(t, seed.tx, replySource)
			cite("comment", reply)
			cases = append(cases, fieldCase{name: shape.name + "/" + item.kind + " parent", kind: "comment", id: reply,
				alice: shape.document, bob: shape.bob, parentKind: item.kind, parentID: item.id, parent: true})

			var holder string
			if item.kind == "comment" {
				holder = insertScopeComment(t, seed.tx, scopeComment{issueKey: shape.issue, anchor: shape.document})
			} else {
				holder = insertScopeAsk(t, seed.tx, shape.issue, "anchor", shape.document)
			}
			block := seed.itemBlockLink(ItemKind(item.kind), holder, "b1", 0, "ACME-1", seed.at(minute))
			minute--
			cases = append(cases, fieldCase{name: shape.name + "/" + item.kind + " block holder", kind: "block", id: block,
				alice: shape.document, bob: shape.bob, parentKind: item.kind, parentID: holder, parent: true})
			blockReply := insertScopeComment(t, seed.tx, scopeComment{issueKey: shape.issue})
			execFixture(t, seed.tx, "reply to the anchored item's block", `
				update comments set replies_to_block = $2 where id = $1::uuid`, blockReply, block)
			cite("comment", blockReply)
			cases = append(cases, fieldCase{name: shape.name + "/" + item.kind + " block parent", kind: "comment", id: blockReply,
				alice: shape.document, bob: shape.bob, parentKind: "block", parentID: block, parent: true})
		}
	}
	for _, reserved := range []bool{false, true} {
		if !authorVisibility {
			continue
		}
		root := insertScopeComment(t, seed.tx, scopeComment{issueKey: "PRIV-1", anchor: projectDocument})
		ask := insertScopeAsk(t, seed.tx, "PRIV-1", "anchor", projectDocument)
		if reserved {
			reserveForAuthor(t, seed.tx, "comment", root)
			reserveForAuthor(t, seed.tx, "ask", ask)
		}
		want := spec
		if reserved {
			want = ""
		}
		for _, parent := range []struct{ kind, id string }{{"comment", root}, {"ask", ask}} {
			reply := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2"})
			column, bob := "reply_to", want
			if parent.kind == "ask" {
				column, bob = "ask_id", spec
			}
			execFixture(t, seed.tx, "reply through a private scope source", `update comments set `+column+` = $2::uuid where id = $1::uuid`, reply, parent.id)
			cite("comment", reply)
			cases = append(cases, fieldCase{name: "an inaccessible intermediate " + parent.kind, kind: "comment", id: reply, alice: projectDocument, bob: bob})
		}
	}
	message := seed.message("ACME-3", seed.at(1))
	messageScope := messageSpec
	if authorVisibility {
		messageScope = ""
	}
	cite("message", message)
	cases = append(cases, fieldCase{name: "message scope", kind: "message", id: message, alice: messageSpec, bob: messageScope})
	messageReply := seed.message("ACME-3", seed.at(1))
	execFixture(t, seed.tx, "reply to the message", `update messages set in_reply_to = $2::uuid where id = $1::uuid`, messageReply, message)
	cite("message", messageReply)
	cases = append(cases, fieldCase{name: "message parent scope", kind: "message", id: messageReply, alice: messageSpec, bob: messageScope,
		parentKind: "message", parentID: message, parent: true})
	messageHolder := seed.message("ACME-3", seed.at(1))
	messageBlock := seed.itemBlockLink(ItemMessage, messageHolder, "b1", 0, "ACME-1", seed.at(minute))
	minute--
	cases = append(cases, fieldCase{name: "message block holder scope", kind: "block", id: messageBlock, alice: messageSpec, bob: messageScope,
		parentKind: "message", parentID: messageHolder, parent: true})
	blockReply := seed.message("ACME-3", seed.at(1))
	execFixture(t, seed.tx, "reply to the message's block", `
		update messages set replies_to_block = $2, in_reply_to = $3::uuid where id = $1::uuid`, blockReply, messageBlock, messageHolder)
	cite("message", blockReply)
	cases = append(cases, fieldCase{name: "message block parent scope", kind: "message", id: blockReply, alice: messageSpec, bob: messageScope,
		parentKind: "block", parentID: messageBlock, parent: true})
	seed.commit()

	for _, surface := range referencedBySurfaces {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(string(surface)+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor("ACME-1", surface, reader)
				joined, pages := joinPages(t, ctx, database.Pool, reader.who, query, 20)
				if len(pages) < 2 {
					t.Fatalf("read %d pages; want scope fields on first and later pages", len(pages))
				}
				if len(joined) != len(cases) {
					t.Errorf("read %d rows; want every one of the %d visible sources", len(joined), len(cases))
				}
				for _, test := range cases {
					at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.Kind == test.kind && edge.Node.ID == test.id })
					if at < 0 {
						t.Errorf("%s: no readable source row %s %s", test.name, test.kind, test.id)
						continue
					}
					node := joined[at].Node
					want := test.bob
					if reader.who == privateAuthor {
						want = test.alice
					}
					if test.parent {
						if node.Parent == nil || node.Parent.Kind != test.parentKind || node.Parent.ID != test.parentID {
							t.Errorf("%s: parent %+v; want readable %s %s", test.name, node.Parent, test.parentKind, test.parentID)
							continue
						}
						assertReferencedByScopeJSON(t, test.name+" parent", node.Parent, want)
					} else {
						assertReferencedByScopeJSON(t, test.name+" node", node, want)
					}
				}
				if !authorVisibility || reader.who == privateAuthor {
					want := referencedByR3(t, database.Pool, reader, query, 16, items...)
					if !reflect.DeepEqual(joined, want.list.edges) {
						t.Errorf("the pages differ from the whole read without hidden scope sources:%s", firstDifferingRow(joined, want.list.edges))
					}
					requireR3(t, ctx, database.Pool, reader, query, 20, 16, want)
				}
				count, err := ReferencedByCount(ctx, database.Pool, reader.who, query)
				if err != nil || count != len(joined) {
					t.Errorf("count %d, error %v; want the %d readable rows", count, err, len(joined))
				}
			})
		}
	}
}

// The ordinary whole read tests only whom an item is reserved for, and the page also tests access to
// the project of the ask, of the thread and of the document. So where one of them belongs to a
// project bob does not read, he can read a document in the ordinary read and another, or none, on
// the page, and each case names his value in both.
func TestReferencedByScopeStopsAtAuthorReservedIntermediateAsk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	for _, issue := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "PRIV-1"} {
		seed.issue(issue, nil, seed.at(0))
	}
	spec := insertScopeDocument(t, seed.tx, "ACME-2", "spec", true)
	document, _ := seed.document("", "readable-ask-scope-md", seed.at(1))
	direct, _ := seed.document("", "direct-comment-scope-md", seed.at(1))
	otherSpec := insertScopeDocument(t, seed.tx, "ACME-3", "spec", true)
	privateSpec, _ := createReferenceArtifact(t, seed.tx, "PRIV-1", "PRIV", "spec")
	privateDocument, _ := seed.documentIn("PRIV", "", "private-ask-scope-md", seed.at(1))
	threadDocument, _ := seed.document("", "thread-scope-md", seed.at(1))
	thread := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", anchor: threadDocument})
	privateSpecOfACME, _ := createReferenceArtifact(t, seed.tx, "ACME-4", "PRIV", "spec")
	privateThreadDocument, _ := seed.document("", "private-thread-scope-md", seed.at(1))
	privateThread := insertScopeComment(t, seed.tx, scopeComment{issueKey: "PRIV-1", anchor: privateThreadDocument})
	type fieldCase struct {
		name, kind, id, parentID string
		alice, bob, bobPage      string
	}
	var cases []fieldCase
	minute := 100
	for _, askIssue := range []string{"ACME-2", "PRIV-1"} {
		ask := insertScopeAsk(t, seed.tx, askIssue, "anchor", document)
		reserveForAuthor(t, seed.tx, "ask", ask)
		comment := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", askID: ask})
		seed.mention("comment", comment, "ACME-1", seed.at(minute))
		minute--
		cases = append(cases, fieldCase{name: askIssue + "/comment", kind: "comment", id: comment, alice: document, bob: spec, bobPage: spec})
		reply := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", replyTo: comment})
		seed.mention("comment", reply, "ACME-1", seed.at(minute))
		minute--
		cases = append(cases, fieldCase{name: askIssue + "/reply", kind: "comment", id: reply, parentID: comment, alice: document, bob: spec, bobPage: spec})
		holder := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", askID: ask})
		block := seed.itemBlockLink(ItemComment, holder, "b1", 0, "ACME-1", seed.at(minute))
		minute--
		cases = append(cases, fieldCase{name: askIssue + "/comment block holder", kind: "block", id: block, parentID: holder, alice: document, bob: spec, bobPage: spec})
		directComment := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", anchor: direct, askID: ask})
		seed.mention("comment", directComment, "ACME-1", seed.at(minute))
		minute--
		cases = append(cases, fieldCase{name: askIssue + "/direct comment scope", kind: "comment", id: directComment, alice: direct, bob: direct, bobPage: direct})
	}
	unanchored := insertScopeAsk(t, seed.tx, "ACME-2", "", nil)
	reserveForAuthor(t, seed.tx, "ask", unanchored)
	unanchoredComment := insertScopeComment(t, seed.tx, scopeComment{issueKey: "ACME-2", askID: unanchored})
	seed.mention("comment", unanchoredComment, "ACME-1", seed.at(minute))
	minute--
	cases = append(cases, fieldCase{name: "ACME-2/comment on an unanchored ask", kind: "comment", id: unanchoredComment, alice: spec, bob: spec, bobPage: spec})
	reservedBlockAsk := insertScopeBlockAsk(t, seed.tx, "ACME-2", document, "q1")
	reservedDocumentAsk := insertScopeAsk(t, seed.tx, nil, "artifact_id", document)
	reservedOtherIssueAsk := insertScopeAsk(t, seed.tx, "ACME-3", "", nil)
	reservedPrivateDocumentAsk := insertScopeAsk(t, seed.tx, "ACME-2", "anchor", privateDocument)
	for _, ask := range []string{reservedBlockAsk, reservedDocumentAsk, reservedOtherIssueAsk, reservedPrivateDocumentAsk} {
		reserveForAuthor(t, seed.tx, "ask", ask)
	}
	deniedBlockAsk := insertScopeBlockAsk(t, seed.tx, "PRIV-1", document, "q2")
	for _, reply := range []struct {
		name, issue, askID, replyTo string
		alice, bob, bobPage         string
	}{
		{"a reserved ask on a block", "ACME-2", reservedBlockAsk, "", document, spec, spec},
		{"a reserved ask on a block, in a readable thread", "ACME-2", reservedBlockAsk, thread, document, threadDocument, threadDocument},
		{"a reserved ask on a block, in a project-denied thread", "ACME-2", reservedBlockAsk, privateThread, document, privateThreadDocument, spec},
		{"a reserved ask on a block, on an issue whose spec is project-denied", "ACME-4", reservedBlockAsk, "", document, privateSpecOfACME, ""},
		{"a reserved ask of a document", "ACME-2", reservedDocumentAsk, "", document, spec, spec},
		{"a reserved ask of another issue", "ACME-2", reservedOtherIssueAsk, "", otherSpec, spec, spec},
		{"a reserved ask anchored to a project-denied document", "ACME-2", reservedPrivateDocumentAsk, "", privateDocument, spec, spec},
		{"a project-denied ask on a block", "ACME-2", deniedBlockAsk, "", document, document, spec},
		{"a project-denied ask on a block, in a readable thread", "ACME-2", deniedBlockAsk, thread, document, document, threadDocument},
		{"a project-denied ask of a document", "ACME-2", insertScopeAsk(t, seed.tx, nil, "artifact_id", privateDocument), "", privateDocument, privateDocument, spec},
		{"a project-denied ask of another issue", "ACME-2", insertScopeAsk(t, seed.tx, "PRIV-1", "", nil), "", privateSpec, privateSpec, spec},
	} {
		comment := insertScopeComment(t, seed.tx, scopeComment{issueKey: reply.issue, askID: reply.askID, replyTo: reply.replyTo})
		seed.mention("comment", comment, "ACME-1", seed.at(minute))
		minute--
		cases = append(cases, fieldCase{name: reply.name, kind: "comment", id: comment, alice: reply.alice, bob: reply.bob, bobPage: reply.bobPage})
	}
	seed.commit()
	requireScopes := func(t *testing.T, bobSpec string) {
		wantOf := func(who model.Actor, alice, bob string) string {
			switch {
			case who == privateAuthor:
				return alice
			case bob == spec:
				return bobSpec
			}
			return bob
		}
		for _, who := range []model.Actor{privateAuthor, privateReader} {
			whole, err := Edges(ctx, database.Pool, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "ACME-1"})
			if err != nil {
				t.Fatalf("read the ordinary whole list as %s: %v", who.ID, err)
			}
			for _, test := range cases {
				at := slices.IndexFunc(whole, func(edge Edge) bool { return edge.Node.Kind == test.kind && edge.Node.ID == test.id })
				if at < 0 {
					t.Errorf("%s: the ordinary whole list as %s has no readable %s %s", test.name, who.ID, test.kind, test.id)
					continue
				}
				node := whole[at].Node
				want := wantOf(who, test.alice, test.bob)
				if test.kind == "comment" {
					assertReferencedByScopeJSON(t, "ordinary "+test.name+" as "+who.ID, node, want)
				}
				if test.parentID != "" {
					if node.Parent == nil || node.Parent.Kind != "comment" || node.Parent.ID != test.parentID {
						t.Errorf("ordinary %s as %s: parent %+v; want comment %s", test.name, who.ID, node.Parent, test.parentID)
						continue
					}
					assertReferencedByScopeJSON(t, "ordinary "+test.name+" parent as "+who.ID, node.Parent, want)
				}
			}
		}
		for _, surface := range referencedBySurfaces {
			for _, reader := range []referencedByReader{referencedByAlice, referencedByBob, referencedByAllAlice, referencedByAllBob} {
				t.Run(string(surface)+"/"+reader.name, func(t *testing.T) {
					query := referencedByQueryFor("ACME-1", surface, reader)
					joined, _ := joinPages(t, ctx, database.Pool, reader.who, query, 5)
					if len(joined) != len(cases) {
						t.Errorf("read %d rows; want all %d readable comments and blocks", len(joined), len(cases))
					}
					for _, test := range cases {
						at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.Kind == test.kind && edge.Node.ID == test.id })
						if at < 0 {
							t.Errorf("%s: no readable %s %s", test.name, test.kind, test.id)
							continue
						}
						node := joined[at].Node
						bob := test.bobPage
						if reader.viewer.All {
							bob = test.bob
						}
						want := wantOf(reader.who, test.alice, bob)
						if test.kind == "comment" {
							assertReferencedByScopeJSON(t, test.name, node, want)
						}
						if test.parentID != "" {
							if node.Parent == nil || node.Parent.Kind != "comment" || node.Parent.ID != test.parentID {
								t.Errorf("%s: parent %+v; want readable comment %s", test.name, node.Parent, test.parentID)
								continue
							}
							assertReferencedByScopeJSON(t, test.name+" parent", node.Parent, want)
						}
					}
					count, err := ReferencedByCount(ctx, database.Pool, reader.who, query)
					if err != nil || count != len(cases) {
						t.Errorf("count %d, error %v; want %d readable sources", count, err, len(cases))
					}
				})
			}
		}
	}
	requireScopes(t, spec)
	for _, test := range cases {
		if test.kind != "comment" || test.alice == test.bob {
			continue
		}
		var bound bool
		if err := database.Pool.QueryRow(ctx, `select `+CommentScopesReaderBound(`$1::uuid`, `null::text`), test.id).Scan(&bound); err != nil {
			t.Fatalf("read whether the scope of %s is reader-bound: %v", test.name, err)
		}
		if !bound {
			t.Errorf("%s resolves to %s for alice and to %s for bob, yet is not reader-bound", test.name, test.alice, test.bob)
		}
	}
	reserve, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reserving ACME-2's spec: %v", err)
	}
	defer func() { _ = reserve.Rollback(ctx) }()
	reserveForAuthor(t, reserve, "artifact", documentAddress(t, reserve, spec))
	if err := reserve.Commit(ctx); err != nil {
		t.Fatalf("reserve ACME-2's spec for its author: %v", err)
	}
	t.Run("ACME-2 spec reserved for its author", func(t *testing.T) { requireScopes(t, "") })
}

// Of 17 documents that each cite an issue from a block whose excerpt calls a footnote, the second
// newest of the private project PRIV, the reader who reads PRIV gets the first sixteen as the
// documents its page gives footnotes to, and the reader who does not gets the first and the third
// to the seventeenth: the withheld document takes no place among the sixteen.
func TestReferencedByFootnoteDocumentsLeaveOutAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	seed.issue("ACME-1", nil, seed.at(0))
	var documents []string
	for number := range 17 {
		project := "ACME"
		if number == 1 {
			project = "PRIV"
		}
		at := seed.at(100 - number)
		document, _ := seed.documentIn(project, "", "note-"+strconv.Itoa(number+1)+"-md", at)
		seed.indexedBlockLinks(document, 1, at, "Cites dispatch://ACME-1 with a note[^1].\n", "[^1]: The note.\n")
		documents = append(documents, document)
	}
	seed.commit()
	for _, read := range []struct {
		reader referencedByReader
		want   []string
	}{
		{referencedByAlice, documents[:16]},
		{referencedByBob, append([]string{documents[0]}, documents[2:17]...)},
	} {
		got, err := ReferencedByFootnoteDocuments(ctx, database.Pool, privateAuthor, referencedByQueryFor("ACME-1", ReferencedByDetails, read.reader), 16)
		if err != nil {
			t.Fatalf("read the footnote documents for %s: %v", read.reader.name, err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("the footnote documents for %s are %v; want %v", read.reader.name, got, read.want)
		}
	}
}

func TestReferencedBySourceRowsCountOnlyTheRowsTheReaderMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	document, _ := seed.indexedDocument("", "rows-md", seed.at(1), "A reserved note on dispatch://ACME-1.\n", "A readable note on dispatch://ACME-1.\n")
	reserved := seed.blockNode(document, "b1")
	seed.reserveBlock(document, "b1")
	seed.commit()
	for _, surface := range referencedBySurfaces {
		for _, read := range []struct {
			reader referencedByReader
			rows   int
		}{{referencedByAlice, 2}, {referencedByBob, 1}} {
			t.Run(string(surface)+"/"+read.reader.name, func(t *testing.T) {
				query := referencedByQueryFor("ACME-1", surface, read.reader)
				page, err := ReferencedByRows(ctx, database.Pool, read.reader.who, query, 0, 1)
				if err != nil {
					t.Fatalf("read the first page of one row: %v", err)
				}
				if len(page.Edges) != 1 || len(page.Sources) != 1 || page.Sources[0].Rows != read.rows || page.Sources[0].Nodes != read.rows ||
					page.More != (read.rows > 1) {
					t.Fatalf("the first page of one row holds %s, names the sources %+v and says more %t; want one row of one source of %d rows and %d nodes",
						edgeNames(page.Edges), page.Sources, page.More, read.rows, read.rows)
				}
				joined, _ := joinPages(t, ctx, database.Pool, read.reader.who, query, 1)
				if len(joined) != read.rows {
					t.Errorf("the pages of one row joined hold %s; want %d rows", edgeNames(joined), read.rows)
				}
				if hidden := slices.ContainsFunc(joined, func(edge Edge) bool { return edge.Node.ID == reserved }); hidden != (read.rows == 2) {
					t.Errorf("the pages of one row joined hold the reserved block %s %t; want %t", reserved, hidden, read.rows == 2)
				}
				count, err := ReferencedByCount(ctx, database.Pool, read.reader.who, query)
				if err != nil {
					t.Fatalf("count the list: %v", err)
				}
				if count != read.rows {
					t.Errorf("the count is %d; the source's rows are %d", count, read.rows)
				}
			})
		}
	}
}
