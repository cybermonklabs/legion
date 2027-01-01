package redeliver

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
)

// sweepCalls collects what one sweep's App client would have counted on Dispatch's GitHub rate
// counter, so that Dispatch counts it under the caller kind githubreads.WebhookRedelivery, as main's
// Dispatch counted the sweep it ran (main's webhookSweeper gave the sweep's App client Dispatch's
// counter, and its ReportHold the client's ReportCallerHold): each request GitHub answered or the
// transport failed, with its duration, as the client hands it to the sweep's request report
// (githubapp.WithRequestReport); each call the client refused under a held limit; and each hold of
// the sweep's own (reportHold).
type sweepCalls struct {
	mu    sync.Mutex
	calls []bus.RedeliveryCall
	holds []bus.RedeliveryCallHold
}

func (c *sweepCalls) observe(answer githubapp.RequestAnswer) {
	call := bus.RedeliveryCall{Method: answer.Method, Path: answer.PathTemplate, Status: answer.Answer, Refused: answer.Refused}
	if answer.Took > 0 {
		call.TookMicros = answer.Took.Microseconds()
	}
	rate := answer.Rate
	if rate.HasResource {
		call.Resource = rate.Resource
	}
	for _, field := range []struct {
		has   bool
		value int64
		into  **int64
	}{
		{rate.HasLimit, rate.Limit, &call.Limit},
		{rate.HasRemaining, rate.Remaining, &call.Remaining},
		{rate.HasUsed, rate.Used, &call.Used},
		{rate.HasReset, rate.Reset, &call.Reset},
	} {
		if field.has {
			value := field.value
			*field.into = &value
		}
	}
	c.mu.Lock()
	c.calls = append(c.calls, call)
	c.mu.Unlock()
}

func (c *sweepCalls) hold(limit limitstate.Limit, struck int) {
	c.mu.Lock()
	c.holds = append(c.holds, bus.RedeliveryCallHold{
		StartedAt: limit.StartedAt, Until: limit.Until, Cause: string(limit.Cause), Struck: struck,
	})
	c.mu.Unlock()
}

func (c *sweepCalls) take() ([]bus.RedeliveryCall, []bus.RedeliveryCallHold) {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls, holds := c.calls, c.holds
	c.calls, c.holds = nil, nil
	return calls, holds
}

// reportCalls sends Dispatch what the sweep's client would have counted (bus.RedeliveryCalls): its
// holds in one request, where it set any, then its calls, batched into as few requests as hold
// them within bus.DispatchRedeliveryRequestBytes each (callBatches). It sends no GitHub request.
// The first request Dispatch does not answer stops the report, and what is left is logged as not
// counted.
func (s *Sweeper) reportCalls(ctx context.Context, collected *sweepCalls) {
	calls, holds := collected.take()
	var requests []bus.DispatchRedeliveryRequest
	if len(holds) > 0 {
		requests = append(requests, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: s.Hook, Holds: holds})
	}
	for _, batch := range callBatches(s.Hook, calls) {
		requests = append(requests, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: s.Hook, Calls: batch})
	}
	for i, request := range requests {
		if _, err := s.Dispatch.RequestDispatchRedelivery(ctx, request); err != nil {
			leftCalls, leftHolds := 0, 0
			for _, unsent := range requests[i:] {
				leftCalls, leftHolds = leftCalls+len(unsent.Calls), leftHolds+len(unsent.Holds)
			}
			s.Logger.Warn("webhook redelivery GitHub calls not counted in Dispatch's GitHub rate counter",
				append(s.hookAttrs(), "calls", leftCalls, "holds", leftHolds, "error", err)...)
			return
		}
	}
}

// callBatches splits calls, in order, into the fewest runs whose request to Dispatch, with hook,
// fits bus.DispatchRedeliveryRequestBytes. A call too large for a request of its own, which the
// bounded fields of bus.RedeliveryCall cannot make, is left out.
func callBatches(hook string, calls []bus.RedeliveryCall) [][]bus.RedeliveryCall {
	envelope, err := json.Marshal(bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: hook})
	if err != nil {
		return nil
	}
	room := bus.DispatchRedeliveryRequestBytes - len(envelope) - len(`,"calls":[]`)
	var batches [][]bus.RedeliveryCall
	var batch []bus.RedeliveryCall
	used := 0
	for _, call := range calls {
		data, err := json.Marshal(call)
		size := len(data) + len(",")
		if err != nil || size > room {
			continue
		}
		if used+size > room {
			batches, batch, used = append(batches, batch), nil, 0
		}
		batch, used = append(batch, call), used+size
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	return batches
}
