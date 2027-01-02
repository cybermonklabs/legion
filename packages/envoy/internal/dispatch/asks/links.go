package asks

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (u *Unsent) queueText(ctx context.Context, ask Ask, previous *string, inBlock bool, at time.Time) (model.ReferenceChanges, error) {
	changes, index, err := u.planText(ctx, ask, previous, inBlock, at)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, u.queue(ctx, index)
}

func (u *Unsent) planText(ctx context.Context, ask Ask, previous *string, inBlock bool, at time.Time) (model.ReferenceChanges, writequeue.Step, error) {
	ctx = u.writes.ReadContext(ctx)
	tx := u.writes.Tx()
	var pending *refs.PendingDocument
	if previous == nil {
		pending = refs.PendingAskDocument(ask.Wire())
	}
	reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, u.origins, pending).ReadingWith(u.texts)
	indexed := refs.AskIndexedText(ask.Wire(), inBlock)
	located, err := reader.Read(indexed.Question)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	found := text.Refs(located)
	var edited []refs.Target
	if previous != nil {
		edited = refs.EditedTargets(ctx, u.texts, indexed.Before(*previous), indexed.Question, u.origins, found)
	}
	question, _, err := u.planReferences(ctx, ask.ID, found, nil, nil, false)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	named, err := refs.CountedChanges(ctx, tx, slices.Concat(question.Changed(), edited))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	parts, _, err := u.planParts(ctx, reader, ask, indexed, at)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	parts = parts.SettlingForms()
	moved, err := refs.CountedChanges(ctx, tx, parts.Moved())
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return refs.MergeChanges(named, moved), func(b *store.WriteBatch) error {
		question.Queue(b)
		parts.Queue(b)
		return nil
	}, nil
}

func (u *Unsent) planAnswer(ctx context.Context, ask Ask, inBlock bool, at time.Time) (model.ReferenceChanges, writequeue.Step, error) {
	ctx = u.writes.ReadContext(ctx)
	reader := refs.NewReader(ctx, u.writes.Tx(), ask.Author, "ask", ask.ID, u.origins).ReadingWith(u.texts)
	indexed := refs.AskIndexedText(ask.Wire(), inBlock)
	parts, index, err := u.planParts(ctx, reader, ask, indexed, at)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	stored, read := index.HeldRefs()
	located, err := reader.Read(indexed.Question)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	question, fromIndex, err := u.planReferences(ctx, ask.ID, text.Refs(located), &at, stored, read)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	question = question.SettlingForms()
	moved, err := refs.CountedChanges(ctx, u.writes.Tx(), slices.Concat(parts.Moved(), question.Changed()))
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	unchanged := fromIndex && len(question.Changed()) == 0
	if unchanged {
		parts = parts.SettlingForms().SettlingGrammar()
	}
	return refs.MergeChanges(model.ReferenceChanges{}, moved), func(b *store.WriteBatch) error {
		parts.Queue(b)
		if !unchanged {
			question.Queue(b)
		}
		return nil
	}, nil
}

func (u *Unsent) planReferences(
	ctx context.Context, askID string, found []text.Ref, at *time.Time, stored []refs.Target, read bool,
) (refs.Replacement, bool, error) {
	held, queued := u.references[askID]
	fromStored := !queued && read
	switch {
	case queued:
	case read:
		held = stored
	default:
		var err error
		if held, err = refs.HeldTargets(ctx, u.writes.Tx(), "ask", askID); err != nil {
			return refs.Replacement{}, false, fmt.Errorf("index ask %s: %w", askID, err)
		}
	}
	replacement := refs.PlanReplaceFrom(held, "ask", askID, found, at)
	u.keepReferences(askID, replacement.Held())
	return replacement, fromStored, nil
}

func (u *Unsent) planParts(ctx context.Context, reader *refs.Reader, ask Ask, indexed refs.AskText, at time.Time) (refs.ItemIndexing, refs.ItemIndex, error) {
	index, err := u.partsOf(ctx, ask.ID)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	indexing, err := refs.PlanAskParts(index, reader, ask.Wire(), indexed, at)
	if err != nil {
		return refs.ItemIndexing{}, refs.ItemIndex{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	u.keepParts(ask.ID, indexing.Held())
	return indexing, index, nil
}
