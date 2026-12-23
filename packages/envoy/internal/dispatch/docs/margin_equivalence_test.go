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
// Each source uses two services with a database each. Each flow starts from the same bytes and
// ids on both sides, so any difference after it comes from the write. The generated documents run
// in separate tests by size and operation: a shard need not run the whole matrix at once. When
// DISPATCH_TEST_SPEC_CORPUS names a directory, every *.md in it is one more document. Those may be
// private specs: the test logs only their size, sha256 and anchor count, and a difference on one
// names only lengths and sha256s.
func TestAMarginWriteMatchesTheWholeDocumentWrite(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, anchoredCommentFlows())
	for _, source := range corpusSpecs(t) {
		t.Run(source.name, func(t *testing.T) {
			runMarginEquivalence(t, source, append(append(anchoredCommentFlows(), existingCommentFlows()...), invalidSchemaMarginFlows()...))
		})
	}
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnALargeAnchoredComment(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 600, anchoredCommentFlows())
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnExistingComments(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, existingCommentFlows())
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnLargeExistingComments(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 600, existingCommentFlows())
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOutsideTheSchema(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 390, invalidSchemaMarginFlows())
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnALargeDocumentOutsideTheSchema(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, 600, invalidSchemaMarginFlows())
}

func runGeneratedMarginEquivalence(t *testing.T, sizeKiB int, flows []equivalenceFlow) {
	t.Helper()
	name := fmt.Sprintf("generated-%dKiB", sizeKiB)
	t.Run(name, func(t *testing.T) {
		runMarginEquivalence(t, equivalenceSource{name: name, markdown: generatedSpec(sizeKiB << 10)}, flows)
	})
}

func runMarginEquivalence(t *testing.T, source equivalenceSource, flows []equivalenceFlow) {
	t.Helper()
	sides := [2]*equivalenceSide{
		newEquivalenceSide(t, "margin write", true, projectMarginRecord),
		newEquivalenceSide(t, "whole-document write", false, wholeDocumentWrite),
	}
	document := prepareEquivalenceDocument(t, source)
	for i, flow := range flows {
		t.Run(flow.name, func(t *testing.T) {
			compareFlow(t, sides, document, flow, flowIDsFor(i+1))
		})
	}
}

// marginWriter writes record as markID's margin record in the transaction ctx joined: the margin
// write (ProjectMark) on one side, the whole-document write on the other. Every flow takes it, so
// one flow's code drives both.
type marginWriter func(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error

func projectMarginRecord(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	return s.ProjectMark(ctx, artifactID, markID, record, actor)
}

// wholeDocumentWrite is ProjectMark as it was before the margin write: the record set on the marks
// map through applyLive, which reads and renders the document on either side of the write, as
// every other document write still does.
func wholeDocumentWrite(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error {
	plain, err := toPlain(record)
	if err != nil {
		return err
	}
	return s.applyLive(ctx, artifactID, actor, func(txn *crdt.Transaction, _ pmdoc.ValidDocument) error {
		marks := txn.GetMap(marksMapName)
		was, _ := txn.MapGet(marks, markID)
		marks.Set(txn, markID, plain)
		now, _ := txn.MapGet(marks, markID)
		// Keep the old writer's margin measurement independent of ProjectMark: the generic
		// speculation no longer observes map changes on behalf of its caller.
		margin := &marginWatch{was: map[string]any{markID: was}, now: map[string]any{markID: now}}
		if marginText(now) > marginText(was) {
			for _, held := range txn.MapEntries(marks) {
				margin.held += marginText(held)
			}
		}
		return margin.refusal()
	})
}
