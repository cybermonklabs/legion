package refs

import (
	"context"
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
				if got, wanted := notReadsWant.unaddressed(notReadsJoined), notReadsWant.unaddressed(notReadsWant.edges); !reflect.DeepEqual(got, wanted) {
					t.Errorf("the pages %s joins hold\n  %s\nwant the list less PRIV's rows, naming no document of PRIV\n  %s%s",
						notReads.name, edgeNames(notReadsJoined), edgeNames(notReadsWant.edges), firstDifferingRow(got, wanted))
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
				if got, wanted := want.unaddressed(joined), want.unaddressed(want.edges); !reflect.DeepEqual(got, wanted) {
					t.Errorf("the pages joined hold\n  %s\nwant the whole read's list less what the seed reserves for alice from another reader\n  %s%s",
						edgeNames(joined), edgeNames(want.edges), firstDifferingRow(got, wanted))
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
