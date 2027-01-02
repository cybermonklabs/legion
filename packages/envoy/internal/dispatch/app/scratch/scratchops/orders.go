package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type NewOrder struct {
	Paint string `json:"paint"`
}

// OrderPaintInput is the input of a write that a request can try out.
type OrderPaintInput struct {
	Project string `path:"key"`
	DryRun  bool   `query:"dry_run"`
	Body    NewOrder
}

// Order is what an order and its trial answer: how many orders the module holds, and how many it
// tried.
type Order struct {
	Paint  string `json:"paint"`
	Stored int    `json:"stored"`
	Tried  int    `json:"tried"`
}

type OrderOutput struct{ Body Order }

// OrderPaint is a typed write that a request can try out.
var OrderPaint = routing.Declare(Operations, routing.Operation[OrderPaintInput, OrderOutput]{
	Huma:   huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-orders", Description: "Order a paint, or try the order with dry_run."},
	Policy: triedProjectWrite,
})

var triedProjectWrite = func() routing.Policy {
	policy := projectWrite
	policy.NeverKeyed = "dry_run"
	return policy
}()
