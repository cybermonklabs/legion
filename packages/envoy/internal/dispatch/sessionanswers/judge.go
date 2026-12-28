package sessionanswers

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Tie is what a caller may know of how an item reached the session.
type Tie struct {
	// Unexplained is an item that nothing the caller sees explains. Neither List nor Changes names it, since it would
	// tell the caller that the session wrote an entry whose writer they do not see.
	Unexplained bool
	// Disowned is an item on a question or a message that the caller does not see to be the session's. Its relation is
	// that of an item on another session's.
	Disowned bool
}

// Judge reads the tie of each of refs. It is nil for a caller from whom nothing is hidden: their list is what the
// statements read.
type Judge func(ctx context.Context, q store.Queryer, refs []model.SessionAnswerRef) (map[model.SessionAnswerRef]Tie, error)

func (judge Judge) ties(ctx context.Context, q store.Queryer, refs []model.SessionAnswerRef) (map[model.SessionAnswerRef]Tie, error) {
	if judge == nil || len(refs) == 0 {
		return nil, nil
	}
	ties, err := judge(ctx, q, refs)
	if err != nil {
		return nil, fmt.Errorf("judge what explains the items: %w", err)
	}
	return ties, nil
}

func refsOf(rows []listedRow) []model.SessionAnswerRef {
	refs := make([]model.SessionAnswerRef, len(rows))
	for index, row := range rows {
		refs[index] = row.ref()
	}
	return refs
}

// itemsOf is rows as items of session, by their ties.
func itemsOf(rows []listedRow, session string, ties map[model.SessionAnswerRef]Tie) ([]model.SessionAnswer, error) {
	items := make([]model.SessionAnswer, 0, len(rows))
	for _, row := range rows {
		tie := ties[row.ref()]
		if tie.Unexplained {
			continue
		}
		if tie.Disowned {
			row.owns, row.repliesToSession = false, false
		}
		item, err := row.itemOf(session)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}
