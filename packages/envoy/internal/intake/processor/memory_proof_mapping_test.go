//go:build intake_memory_proof && unix

package processor

import (
	"context"
	"errors"
	"runtime"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

type memoryProofObservations struct {
	visit func(contracts.CIObservation) error
}

func (r memoryProofObservations) Record(_ context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, r.visit(o)
}
func (r memoryProofObservations) RecordSuite(_ context.Context, o contracts.CIObservation) (cistore.Decision, error) {
	return cistore.DecisionNew, r.visit(o)
}

// MapForMemoryProof uses the real decoder and handling methods. The caller
// owns an actual production admission slot and installs the existing mapping
// hook to pause with raw input, projected CI bytes and mapped envelopes live.
// Its hook cancels ctx before releasing publication; no network payload is
// fabricated and no maximum-sized publication is silently acknowledged.
// The observation visitor counts every CI record without retaining a second
// population. CI storage/cache costs remain separate memory-accounting terms.
func MapForMemoryProof(ctx context.Context, p *Processor, d delivery.Delivery, stage admission.Stage, release func(), visit func(contracts.CIObservation) error) (workflowNumbers int, err error) {
	if p.afterBodyRead != nil {
		p.afterBodyRead(ctx, stage, d)
	}
	payload, err := decodeBody(d)
	if err != nil {
		return 0, err
	}
	var projected contracts.Envelope
	if d.Route == delivery.GitHub && stage == admission.Incoming && cilane.IsKind(d.Event) {
		// Retaining this projection across mapping is conservative: production
		// constructs it after mapping, within the same incoming admission slot.
		projected, err = cilane.Envelope(d.Event, d.SenderID, d.Body)
		if err != nil && !errors.Is(err, cilane.ErrUnprojectable) {
			return 0, err
		}
	}
	h := handling{p: p, route: d.Route, ci: memoryProofObservations{visit}}
	if stage == admission.Held {
		h.materialized = release
	}
	var refusal error
	if d.Route == delivery.Slack {
		refusal, err = h.slack(ctx, d, payload)
	} else {
		refusal, err = h.github(ctx, d, payload)
	}
	if d.Event == "workflow_run" {
		object, _ := payload[d.Event].(map[string]any)
		prs, _ := object["pull_requests"].([]any)
		if len(prs) != 0 {
			first, _ := prs[0].(map[string]any)
			joined, _ := first["number"].(string)
			workflowNumbers = len(joined)
		}
	}
	runtime.KeepAlive(payload)
	runtime.KeepAlive(projected)
	runtime.KeepAlive(d.Body)
	return workflowNumbers, errors.Join(err, refusal)
}
