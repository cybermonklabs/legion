package refs

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// On the main seed with links from the private project PRIV - a child issue and a block of a
// comment, both on the first page, a document, an ask, a comment and a message in their own text, a
// block of a document, of an ask and of a message, and an issue whose link is the list's last - the
// reader who reads PRIV gets the whole read's list, and the reader who does not gets it without
// those rows and a count as many lower, whose last page ends a full page and says no row follows. A
// reader whose viewer reads every row gets PRIV's rows, held still to what the seed reserves for
// alice. The child issue of PRIV is no issue to the reader who does not read PRIV.
func TestReferencedByPagesAndCountLeaveOutAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, true)
	ctx := context.Background()
	private := fixture.privateRows
	joinedAndCounted := func(t *testing.T, who model.Actor, query ReferencedByQuery) []Edge {
		t.Helper()
		joined, _ := joinPages(t, ctx, fixture.database.Pool, who, query, 20)
		want := referencedByOracle(t, fixture.database.Pool, who, query)
		if !reflect.DeepEqual(joined, want.edges) {
			t.Fatalf("the pages join to\n  %s\nthe whole read's list is\n  %s%s", edgeNames(joined), edgeNames(want.edges), firstDifferingRow(joined, want.edges))
		}
		count, err := ReferencedByCount(ctx, fixture.database.Pool, who, query)
		if err != nil {
			t.Fatalf("count the list: %v", err)
		}
		if count != len(joined) {
			t.Errorf("the count is %d; the pages hold %d rows", count, len(joined))
		}
		return joined
	}
	holds := func(joined []Edge, row referencedByArmRow) bool {
		return slices.ContainsFunc(joined, func(edge Edge) bool { return rowOf(edge) == row })
	}
	for _, surface := range referencedBySurfaces {
		query := referencedByQueryFor(fixture.issue, surface)
		for _, pair := range [][2]referencedByReader{{referencedByAlice, referencedByBob}, {referencedByListingSession, referencedByUnlistedSession}} {
			reads, notReads := pair[0], pair[1]
			t.Run(string(surface)+"/"+notReads.name, func(t *testing.T) {
				readsWho, notReadsWho := privateAuthor, privateAuthor
				readsWho.Viewer, notReadsWho.Viewer = &reads.viewer, &notReads.viewer
				readsJoined, notReadsJoined := joinedAndCounted(t, readsWho, query), joinedAndCounted(t, notReadsWho, query)
				for _, row := range private {
					if !holds(readsJoined, row) {
						t.Errorf("the pages %s joins hold no %s from %s %s: %s", reads.name, row.kind, row.nodeKind, row.nodeID, edgeNames(readsJoined))
					}
					if holds(notReadsJoined, row) {
						t.Errorf("the pages %s joins hold the %s from %s %s of PRIV", notReads.name, row.kind, row.nodeKind, row.nodeID)
					}
				}
				if len(notReadsJoined) != len(readsJoined)-len(private) {
					t.Errorf("the pages %s joins hold %d rows; want the %d of %s less the %d of PRIV", notReads.name, len(notReadsJoined), len(readsJoined), reads.name, len(private))
				}
				for _, row := range private[:2] {
					if at := slices.IndexFunc(readsJoined, func(edge Edge) bool { return rowOf(edge) == row }); at < 0 || at >= 20 {
						t.Errorf("the pages %s joins hold the %s from %s %s at %d; want it on the first page of 20", reads.name, row.kind, row.nodeKind, row.nodeID, at)
					}
				}
				if end := readsJoined[len(readsJoined)-1]; rowOf(end) != fixture.privateEnd {
					t.Errorf("the pages %s joins end at %s; want the %s from %s %s", reads.name, edgeNames([]Edge{end}), fixture.privateEnd.kind,
						fixture.privateEnd.nodeKind, fixture.privateEnd.nodeID)
				}
				size := 20
				for len(notReadsJoined)%size != 0 {
					size--
				}
				last, err := ReferencedByRows(ctx, fixture.database.Pool, notReadsWho, query, len(notReadsJoined)-size, size)
				if err != nil {
					t.Fatalf("read the last page of %s: %v", notReads.name, err)
				}
				if len(last.Edges) != size || last.More {
					t.Errorf("the page of %d rows at %d of the %d rows %s reads holds %d rows and says more %t; want a full page and no row to follow",
						size, len(notReadsJoined)-size, len(notReadsJoined), notReads.name, len(last.Edges), last.More)
				}
			})
		}
		for _, reader := range []referencedByReader{referencedByAllAlice, referencedByAllBob} {
			t.Run("a viewer that reads every row/"+string(surface)+"/"+reader.name, func(t *testing.T) {
				joined := joinedAndCounted(t, reader.actor(), query)
				for _, row := range private {
					if !holds(joined, row) {
						t.Errorf("the pages joined hold no %s from %s %s: %s", row.kind, row.nodeKind, row.nodeID, edgeNames(joined))
					}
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
			who := privateAuthor
			who.Viewer = &read.reader.viewer
			page, err := ReferencedByRows(ctx, recorder, who, referencedByQueryFor(fixture.privateIssue, ReferencedByDetails), 0, 20)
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
		who := privateAuthor
		who.Viewer = &read.reader.viewer
		got, err := ReferencedByFootnoteDocuments(ctx, database.Pool, who, referencedByQueryFor("ACME-1", ReferencedByDetails), 16)
		if err != nil {
			t.Fatalf("read the footnote documents for %s: %v", read.reader.name, err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("the footnote documents for %s are %v; want %v", read.reader.name, got, read.want)
		}
	}
}
