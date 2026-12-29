package api

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *server) storeDisplayTrees(ctx context.Context, subject string, texts ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayLatest, subject, texts...)
}

func (s *server) storeBodyDisplayTrees(ctx context.Context, subject string, bodies ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayBody, subject, bodies...)
}

func (s *server) storeDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, subject string, texts ...string) {
	if len(texts) == 0 {
		return
	}
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.Store(ctx, mode, texts...)
	}, "subject", subject, "mode", int(mode))
}

type textVisit func(tree *displaymodel.DisplayTree, text string)

func visitTreeText(visit textVisit, tree *displaymodel.DisplayTree, text string) {
	if text != "" {
		visit(tree, text)
	}
}

func visitTreeTextOf(visit textVisit, tree *displaymodel.DisplayTree, text *string) {
	if text != nil {
		visitTreeText(visit, tree, *text)
	}
}

func walkedTexts(walk func(textVisit)) []string {
	var texts []string
	walk(func(_ *displaymodel.DisplayTree, text string) { texts = append(texts, text) })
	return texts
}

func (s *server) readDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayLatest, trees)
}

func (s *server) readVersionDisplayTrees(ctx context.Context, trees bool) *texttrees.Reader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}

func (s *server) readDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, trees bool) *texttrees.Reader {
	return texttrees.NewReader(ctx, mode, trees, s.deps.Store, s.storeTreesDetached)
}

func (s *server) storeTreesDetached(ctx context.Context, write func(context.Context, texttrees.Table) error, attrs ...any) {
	if !texttrees.Storable(ctx) {
		return
	}
	storing := poolguard.ForConcurrentWorker(detachedFrom(ctx))
	table, hold := texttrees.For(s.deps.Store), s.beforeTreeStore
	s.detached.Go(func() {
		if hold != nil {
			hold()
		}
		ctx, cancel := context.WithTimeout(storing, storeTreesTimeout)
		defer cancel()
		if err := write(ctx, table); err != nil {
			s.log().Warn("dispatch: store display trees failed", append(slices.Clip(attrs), "error", err)...)
		}
	})
}

const storeTreesTimeout = 30 * time.Second

func (s *server) storeEventDisplayTrees(ctx context.Context, events []model.Event) {
	var texts []texttrees.ModeText
	var subject string
	for _, event := range events {
		texts = eventDisplayTexts(texts, event)
		if subject == "" && len(texts) > 0 {
			subject = event.Type + " " + strconv.FormatInt(event.ID, 10)
		}
	}
	if len(texts) == 0 {
		return
	}
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.StoreModes(ctx, texts)
	}, "subject", subject)
}

func eventDisplayTexts(texts []texttrees.ModeText, events ...model.Event) []texttrees.ModeText {
	for _, event := range events {
		eventPayloadTexts(event, func(_, text string, mode pmdoc.DisplayMode) {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		})
	}
	return texts
}
