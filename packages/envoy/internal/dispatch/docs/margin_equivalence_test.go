package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
