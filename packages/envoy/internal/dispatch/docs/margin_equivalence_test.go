//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// in separate tests by size and operation: a shard need not run the whole matrix at once. The race
// build runs each matrix on a smaller generated spec (generatedMarginKiB), and the plain build runs
// it on the real-size one (docs_norace_full_size_test). When DISPATCH_TEST_SPEC_CORPUS names a
// directory, every *.md in it is one more document. Those may be private specs: the test logs only
// their size, sha256 and anchor count, and a difference on one names only lengths and sha256s.
// If this test fails because it is brittle, delete it.
func TestAMarginWriteMatchesTheWholeDocumentWrite(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, generatedMarginKiB(raceEnabled), anchoredCommentFlows())
	for _, source := range corpusSpecs(t) {
		t.Run(source.name, func(t *testing.T) {
			runMarginEquivalence(t, source, append(append(anchoredCommentFlows(), existingCommentFlows()...), invalidSchemaMarginFlows()...))
		})
	}
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOnExistingComments(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, generatedMarginKiB(raceEnabled), existingCommentFlows())
}

func TestAMarginWriteMatchesTheWholeDocumentWriteOutsideTheSchema(t *testing.T) {
	t.Parallel()
	runGeneratedMarginEquivalence(t, generatedMarginKiB(raceEnabled), invalidSchemaMarginFlows())
}

// generatedMarginKiB is the size of the generated spec each matrix runs on. The plain build takes
// a real-size spec. Under the race detector, which makes every parse and render of the spec several
// times slower, each flow runs on a spec of 80 KiB. That spec still holds every block kind
// generatedSpec writes, several times the candidate sentences pickQuotes needs for the anchors,
// and more than the 64 KiB past which the store marks a query's argument large.
func generatedMarginKiB(race bool) int {
	if race {
		return 80
	}
	return 390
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
	// The floor under a generated spec, held against the store's own bound rather than a copy of
	// it, and against the bytes the store is given: each side's setUp passes this Markdown as one
	// statement's argument, and the store marks a statement large when its arguments pass the
	// bound (markLargeArguments). Under the floor every flow would compare the two writes with the
	// store on the short side of that bound, where a real spec never is, and the matrix would go on
	// passing. Keep every generated size above it, the race build's included. A corpus spec is a
	// reader's own file and carries no floor.
	if !source.private && len(document.markdown) <= store.LargeArgumentBytesForTest {
		t.Fatalf("%s stores %d bytes of Markdown, want more than the store's large-argument bound of %d",
			source.name, len(document.markdown), store.LargeArgumentBytesForTest)
	}
	for i, flow := range flows {
		t.Run(flow.name, func(t *testing.T) {
			compareFlow(t, sides, document, flow, flowIDsFor(i+1))
		})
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
