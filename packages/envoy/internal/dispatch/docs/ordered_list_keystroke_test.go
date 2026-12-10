package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A keystroke in an ordered list costs the server what a keystroke in a plain paragraph costs: no
// render of the document, and the same round trips, each sending the same statements. That holds
// for a character typed into an item of the list as the server stores it, every item labelled "•"
// and typed "bullet", and for the page's first keystroke there, which also writes the labels its
// list plugin derives, as its y-prosemirror writes them: an attribute set on each item
// (setPageListLabels). The room takes either as any browser update. Each keystroke's statements go
// to the test's log, so that a run's log can be read against the same test's at another build.
func TestATypedUpdateInAnOrderedListRendersNothingAndRunsNoMoreStatements(t *testing.T) {
	// Not parallel: countRenders installs documentRenders, a package variable that refuses a second
	// recorder and would count the renders of the tests beside it.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	recorder := &roundTripRecorder{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}
	deps := testServiceDeps(traced)
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, artifactID, "Opening paragraph.\n\n1. First step.\n2. Second step.\n3. Third step.\n")
	settleCurrentGeneration(t, service, artifactID)
	// The first keystroke warms the room, the pool and the store's prepared statements; the ones
	// after it are measured.
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("warm the room: %v", err)
	}
	typeAsAPage(t, service, artifactID, "Opening paragraph.", false)
	waitForLandedAppends(t, service, artifactID)

	rendered := countRenders(t)
	measure := func(keystroke, paragraph string, labels bool) []string {
		t.Helper()
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("warm the room for %s: %v", keystroke, err)
		}
		renders := len(rendered())
		recorder.reset()
		typeAsAPage(t, service, artifactID, paragraph, labels)
		waitForLandedAppends(t, service, artifactID)
		statements := tripStatements(recorder.recorded())
		t.Logf("%s: %d round trips:\n\t%s", keystroke, len(statements), strings.Join(statements, "\n\t"))
		if made := rendered()[renders:]; len(made) != 0 {
			t.Errorf("%s rendered the document %d times:\n%s\nwant no render", keystroke, len(made), renderedList(made))
		}
		return statements
	}
	const plain = "a character typed into a plain paragraph"
	want := measure(plain, "Opening paragraph.", false)
	for _, keystroke := range []struct {
		name, paragraph string
		labels          bool
	}{
		{name: "a character typed into an ordered list's item", paragraph: "Second step."},
		{name: "a character typed into an ordered list's item with the labels a page writes beside it", paragraph: "Third step.", labels: true},
	} {
		if got := measure(keystroke.name, keystroke.paragraph, keystroke.labels); !slices.Equal(got, want) {
			t.Errorf("%s made %d round trips:\n\t%s\nwant those of %s, %d:\n\t%s",
				keystroke.name, len(got), strings.Join(got, "\n\t"), plain, len(want), strings.Join(want, "\n\t"))
		}
	}
}

// typeAsAPage makes, as Bob's browser connected to the room, the update a page sends for one
// character typed at the end of the paragraph whose text begins with paragraph: made in a document
// of its own synced from the room, in one transaction, and with labels holding the labels the
// page's list plugin derives for every ordered list item as well (setPageListLabels). The room
// applies it as a peer's update.
func typeAsAPage(t *testing.T, service *Service, artifactID, paragraph string, labels bool) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	page := crdt.New()
	if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the page from the room: %v", err)
	}
	synced := page.StateVector()
	tree, err := treeOf(page)
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	fragment := page.GetXmlFragment(fragmentName)
	text := paragraphTextStarting(t, fragment, paragraph)
	set := 0
	page.Transact(func(txn *crdt.Transaction) {
		text.Insert(txn, text.Len(), "x", nil)
		if labels {
			set = setPageListLabels(t, txn, fragment, tree)
		}
	})
	if labels && set == 0 {
		t.Fatal("the page's keystroke wrote no label, want each ordered list item relabelled")
	}
	connection := service.nextConnection.Add(1)
	service.addConnection(artifactID, connection, storedOrderBob)
	err = crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(page, synced), "peer")
	service.removeConnection(artifactID, connection)
	if err != nil {
		t.Fatalf("apply the page's keystroke to the room: %v", err)
	}
}

// paragraphTextStarting is the text of the one paragraph of fragment whose text begins with
// prefix.
func paragraphTextStarting(t *testing.T, fragment *crdt.YXmlFragment, prefix string) *crdt.YXmlText {
	t.Helper()
	var found []*crdt.YXmlText
	var walk func(parent *crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			if element.NodeName != "paragraph" {
				walk(&element.YXmlFragment)
				continue
			}
			for _, inner := range element.Children() {
				if text, ok := inner.(*crdt.YXmlText); ok && strings.HasPrefix(text.ToString(), prefix) {
					found = append(found, text)
				}
			}
		}
	}
	walk(fragment)
	if len(found) != 1 {
		t.Fatalf("the document holds %d paragraphs beginning %q, want 1", len(found), prefix)
	}
	return found[0]
}

// tripStatements names each of trips by the statements it sent, in order: whether it was a
// pipeline or a statement of its own, and a prepare or a run, then each statement's SQL on one
// line. The arguments, which carry the keystroke's update, are left out.
func tripStatements(trips []roundTrip) []string {
	statements := make([]string, 0, len(trips))
	for _, trip := range trips {
		kind := "a statement: "
		switch {
		case trip.batch && trip.prepare:
			kind = "a pipeline's prepare: "
		case trip.batch:
			kind = "a pipeline: "
		case trip.prepare:
			kind = "a prepare: "
		}
		sql := make([]string, len(trip.sql))
		for index, statement := range trip.sql {
			sql[index] = oneLineSQL(statement)
		}
		statements = append(statements, kind+strings.Join(sql, "; "))
	}
	return statements
}
