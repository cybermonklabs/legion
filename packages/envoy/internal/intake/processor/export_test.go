package processor

import (
	"context"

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
