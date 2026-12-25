package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A comment's or suggestion's margin record is written without reading or rendering the document
// twice (applyMargin), where it was once written as every other document write is (applyLive): the
// record set on the marks map, the document read and rendered before and after to tell what the
// write changed. The margin write keeps everything that write left - the stored update and the
// class it is stored with, the anchors it refreshes and the events that refresh appends, the
// rendering the transaction keeps for its version, the credits, the room's record of the publish
// and the rendering the room keeps after it - only cheaper. This drives both writes through the
// document calls each comment route makes, on real-size specs whose open anchors a browser has
// just moved, and holds the margin write to what the whole-document write leaves, field by field.
// A margin write that recorded its update as a content change would be settled as an edit and
// credited to its comment's author; one that skipped the anchor refresh would leave a moved
// comment quoting text the document no longer holds; one that kept a rendering from before a
// browser edit landed in its transaction would version, and refresh anchors against, a document
// that never existed.
//
// Each comparison uses two services with a database each. Both sides start from the same bytes
// and ids. The generated anchored-comment flows run side by side with a fresh pair per flow,
// since comment ids and the service's observation counters cannot be shared by concurrent flows.
// When DISPATCH_TEST_SPEC_CORPUS names a directory, every *.md in it is one more document.
// Those may be private specs: the test logs only their size, sha256 and anchor count, and a
// difference on one names only lengths and sha256s.
// If this test fails because it is brittle, delete it.
func TestAMarginWriteMatchesTheWholeDocumentWrite(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, anchoredCommentFlows(), true)
	for _, source := range corpusSpecs(t) {
		t.Run(source.name, func(t *testing.T) {
			runMarginEquivalence(t, source, append(append(anchoredCommentFlows(), existingCommentFlows()...), invalidSchemaMarginFlows()...), false)
		})
	}
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnExistingComments(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, existingCommentFlows(), false)
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOutsideTheSchema(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, invalidSchemaMarginFlows(), false)
}

func runGeneratedMarginEquivalence(t *testing.T, sizeKiB int, flows []equivalenceFlow, parallelFlows bool) {
	t.Helper()
	name := fmt.Sprintf("generated-%dKiB", sizeKiB)
	t.Run(name, func(t *testing.T) {
		runMarginEquivalence(t, equivalenceSource{name: name, markdown: generatedSpec(sizeKiB << 10)}, flows, parallelFlows)
	})
}

func runMarginEquivalence(t *testing.T, source equivalenceSource, flows []equivalenceFlow, parallelFlows bool) {
	t.Helper()
	var shared [2]*equivalenceSide
	if !parallelFlows {
		shared = newEquivalenceSides(t)
	}
	document := prepareEquivalenceDocument(t, source)
	for i, flow := range flows {
		t.Run(flow.name, func(t *testing.T) {
			sides := shared
			if parallelFlows {
				t.Parallel()
				sides = newEquivalenceSides(t)
			}
			compareFlow(t, sides, document, flow, flowIDsFor(i+1))
		})
	}
}

func newEquivalenceSides(t *testing.T) [2]*equivalenceSide {
	t.Helper()
	return [2]*equivalenceSide{
		newEquivalenceSide(t, "margin write", true, projectMarginRecord),
		newEquivalenceSide(t, "whole-document write", false, wholeDocumentWrite),
	}
}

type marginWriter func(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error

func projectMarginRecord(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	return s.ProjectMark(ctx, artifactID, markID, record, actor)
}

func wholeDocumentWrite(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	plain, err := toPlain(record)
	if err != nil {
		return err
	}
	return s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		marks := doc.GetMap(marksMapName)
		transact(func(txn *crdt.Transaction) {
			marks.Set(txn, markID, plain)
		})
		return nil
	})
}
