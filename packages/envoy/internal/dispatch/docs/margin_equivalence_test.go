package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
	return s.applyLive(ctx, artifactID, actor, func(doc *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		marks := doc.GetMap(marksMapName)
		transact(func(txn *crdt.Transaction) {
			marks.Set(txn, markID, plain)
		})
		return nil
	})
}
