package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, withoutPrevious(mutate))
}

func rewriteLive(doc *crdt.Doc, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	return rewriteLiveWith(doc, edit, pmdoc.Update, func(rewrite liveRewrite) error {
		return doc.TransactE(rewrite.uncounted, nil)
	})
}
