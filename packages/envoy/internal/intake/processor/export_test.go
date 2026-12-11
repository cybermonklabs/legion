package processor

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
)

// These setters are linked only into this package's tests and run before Run.
func SetMaterializationHooksForTest(p *Processor, read, mapped func(context.Context, admission.Stage, delivery.Delivery)) {
	p.afterBodyRead, p.afterMapping = read, mapped
}

func MaterializationAdmissionForTest(p *Processor) *admission.Limiter { return p.admission }
func HeldTimerForTest(p *Processor) *held.Timer                       { return p.heldTimer }
func HeldStoreForTest(p *Processor) *held.Store                       { return p.heldStore }

// HandlingForTest retries the actual read/map/ack path on one handling. Tests
// can cancel one acknowledgement without restarting that handling's state.
func HandlingForTest(p *Processor, route delivery.Route, msg *nats.Msg) func(context.Context) error {
	h := &handling{p: p, route: route, msg: msg, ci: p.ci}
	return h.try
}

// FailReceiptForTest exercises the production failed-step log and its bounded
// failure-dedup cache for a receipt whose normal handling publishes nothing.
func FailReceiptForTest(p *Processor, d delivery.Delivery) {
	p.failed(d, "slack publish", bus.Stream, errors.New("test publish failure"))
}
