//go:build !race && testhooks

package apitest

import (
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
)

const (
	TourDecodeCapMargin = 256
	TourDecodeCapAsk    = "# Notes\n\n:::ask{#tour-cap}\nWhich way does the tour go?\n:::\n"
)

var tourDecodeCapFiller struct {
	once   sync.Once
	update []byte
}

func DecodeCapFiller() []byte {
	tourDecodeCapFiller.once.Do(func() {
		writer := crdt.New(crdt.WithClientID(docstest.CapHistoryClient))
		writer.Transact(func(transaction *crdt.Transaction) {
			FillDecodeCap(transaction, "decode-cap-filler", docs.MaxUpdateItems()-TourDecodeCapMargin)
		})
		tourDecodeCapFiller.update = crdt.EncodeStateAsUpdateV1(writer, nil)
	})
	return tourDecodeCapFiller.update
}

func FillDecodeCap(transaction *crdt.Transaction, name string, items int) {
	filler := transaction.GetArray(name)
	for range items {
		filler.Insert(transaction, 0, []any{true})
	}
}
