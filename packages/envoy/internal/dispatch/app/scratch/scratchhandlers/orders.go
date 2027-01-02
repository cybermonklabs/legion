package scratchhandlers

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type orderBook struct {
	mu            sync.Mutex
	stored, tried int
}

func (book *orderBook) order(_ context.Context, in *scratchops.OrderPaintInput) (*scratchops.OrderOutput, error) {
	return &scratchops.OrderOutput{Body: book.take(in)}, nil
}

func (book *orderBook) orderRow(w http.ResponseWriter, r *http.Request) {
	request, _ := routing.RequestOf(r.Context())
	write(w, r, http.StatusOK, book.take(scratchops.OrderPaint.Input(request)), nil)
}

func (book *orderBook) take(in *scratchops.OrderPaintInput) scratchops.Order {
	book.mu.Lock()
	defer book.mu.Unlock()
	if in.DryRun {
		book.tried++
	} else {
		book.stored++
	}
	return scratchops.Order{Paint: in.Body.Paint, Stored: book.stored, Tried: book.tried}
}
