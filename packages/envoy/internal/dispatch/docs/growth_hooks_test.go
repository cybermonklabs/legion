//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestCountingADocumentsItemsBeforeAWriteEnds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		edits  int
		counts int
		want   error
	}{
		{"once an edit landed after each of its counts", itemCountAttempts, itemCountAttempts, errEditsOutranItemCount},
		{"once its context ended after a count", 0, 1, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			doc := crdt.New()
			counts := 0
			service := &Service{roomItemLimit: maxUpdateItems, serviceSeams: serviceSeams{afterSettleItemsCounted: func() {
				if counts++; counts > test.edits {
					cancel()
					return
				}
				doc.Transact(func(transaction *crdt.Transaction) {
					transaction.GetMap("items").Set(transaction, fmt.Sprint("edit", counts), true)
				})
			}}}

			err := service.transactWithinItemLimit(ctx, doc, func(transaction *crdt.Transaction, _ func() error) error {
				transaction.GetMap("items").Set(transaction, "write", true)
				return nil
			}, nil, func() error { return nil })

			if !errors.Is(err, test.want) || errors.Is(err, ErrDocumentTooLarge) || counts != test.counts {
				t.Errorf("the write ended with %v after %d counts, want %v after %d", err, counts, test.want, test.counts)
			}
			if items := doc.StructCount(); items != test.edits {
				t.Errorf("the document holds %d items, want the %d edits and not the write", items, test.edits)
			}
		})
	}
}
