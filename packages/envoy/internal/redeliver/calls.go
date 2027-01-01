package redeliver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
)

// maxUnreportedCalls bounds what a sweeper keeps for Dispatch after requests Dispatch did not
// answer (reportQueue): the total of the calls and the holds the kept requests carry, about 1 MiB
// of memory at most. Named limit: past it the oldest kept requests are dropped whole, never
// counted, and a WARN log line says how many calls and holds Dispatch's counter misses; main
// counted each call inline, so it dropped none.
const maxUnreportedCalls = 4096

// maxReportAge bounds how long a sweeper keeps a request Dispatch did not answer: an hour inside
// the 72 hours (retention) after which the bucket's TTL removes the key counted.<batch> by which
// Dispatch counts a request once across its processes (cmd/dispatch's redeliveryCallCounter), so
// a request Dispatch counted, whose answer was lost, is never sent again once that key may be gone
// and counted a second time. Named limit: a request kept longer, read on the sweeper's clock as
// the request is about to go out, is dropped, never counted, with a WARN log line that says how
// many calls and holds Dispatch's counter misses; this loses counts only where Dispatch took none
// of the sweeper's requests for 71 hours.
const maxReportAge = retention - time.Hour

// batchIDBytes bounds a report request's batch ID: rand.Text's 26 characters, a dot and a count.
const batchIDBytes = 26 + 1 + 20

// sweepCalls collects what one sweep's App client would have counted on Dispatch's GitHub rate
// counter, so that Dispatch counts it under the caller kind githubreads.WebhookRedelivery, as main's
// Dispatch counted the sweep it ran (main's webhookSweeper gave the sweep's App client Dispatch's
// counter, and its ReportHold the client's ReportCallerHold): each request GitHub answered or the
// transport failed, with its duration, for one GitHub did not answer how it ended
// (githubapp.RequestAnswer.Unanswered), and whether it went to another origin than GitHub's API, a
// redirect's target, or carried no App bearer (RequestAnswer.OtherOrigin, AppBearer), which main's
// counter counted with no App credential, as the client hands it to the sweep's request report
// (githubapp.WithRequestReport); each call the client refused under a held limit; and each hold of
// the sweep's own (reportHold). The report names no URL and no credential.
//
// Main's counter counted each call as GitHub answered it. So the report sends Dispatch each batch
// of calls as it fills, a request of at most bus.DispatchRedeliveryRequestBytes, during the sweep,
// with the holds set since the last batch, and what is left when the sweep ends (finish): every full
// batch Dispatch answered is counted before the sweep sends its next request.
//
// Named limit: the report lives in the listener's memory, so a listener that stops or dies before
// its report reaches Dispatch loses the calls and holds of the batch it was filling and those of
// the requests it kept after a Dispatch that did not answer (reportQueue), at most
// maxUnreportedCalls, each for at most maxReportAge, none of which Dispatch's counter ever counts.
// A stop that runs the deferred finish sends the batch it was filling; a crash does not. Main
// counted each call inline, in the process that sent it, so it lost none.
type sweepCalls struct {
	s     *Sweeper
	ctx   context.Context
	batch string
	room  int

	mu    sync.Mutex
	calls []bus.RedeliveryCall
	used  int
	holds []bus.RedeliveryCallHold
	sent  int
}

// newSweepCalls starts the call report of a sweep that ctx runs. The report's requests to Dispatch
// outlive ctx's cancellation, each bounded by its own timeout, so that a sweep stopped while GitHub
// answered still has what GitHub answered counted.
func (s *Sweeper) newSweepCalls(ctx context.Context) *sweepCalls {
	return &sweepCalls{s: s, ctx: context.WithoutCancel(ctx), batch: rand.Text(), room: callRoom(s.Hook)}
}

// callRoom is the room for calls, with their separators, in one request of hook's report.
func callRoom(hook string) int {
	envelope, err := json.Marshal(bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: hook, Batch: strings.Repeat("0", batchIDBytes)})
	if err != nil {
		return 0
	}
	return bus.DispatchRedeliveryRequestBytes - len(envelope) - len(`,"calls":[]`)
}

func (c *sweepCalls) observe(answer githubapp.RequestAnswer) {
	call := bus.RedeliveryCall{Method: answer.Method, Path: answer.PathTemplate, Status: answer.Answer, Refused: answer.Refused}
	if call.Status == 0 && !call.Refused {
		call.Unanswered = answer.Unanswered
	}
	if !call.Refused {
		call.OtherOrigin, call.NoAppBearer = answer.OtherOrigin, !answer.AppBearer
	}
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
	data, err := json.Marshal(call)
	size := len(data) + len(",")
	if err != nil || size > c.room {
		// A call too large for a request of its own, which the bounded fields of
		// bus.RedeliveryCall cannot make, is left out.
		return
	}
	c.mu.Lock()
	var full []bus.RedeliveryCall
	var holds []bus.RedeliveryCallHold
	if c.used+size > c.room {
		full, holds = c.calls, c.holds
		c.calls, c.used, c.holds = nil, 0, nil
	}
	c.calls, c.used = append(c.calls, call), c.used+size
	c.mu.Unlock()
	if full != nil {
		c.report(full, holds)
	}
}

func (c *sweepCalls) hold(limit limitstate.Limit, struck int) {
	c.mu.Lock()
	c.holds = append(c.holds, bus.RedeliveryCallHold{
		StartedAt: limit.StartedAt, Until: limit.Until, Cause: string(limit.Cause), Struck: struck,
	})
	c.mu.Unlock()
}

// finish sends Dispatch what the report still holds when the sweep ends: its holds and the calls
// of the batch not yet full, after any requests an earlier send kept.
func (c *sweepCalls) finish() {
	c.mu.Lock()
	calls, holds := c.calls, c.holds
	c.calls, c.used, c.holds = nil, 0, nil
	c.mu.Unlock()
	c.report(calls, holds)
}

func (c *sweepCalls) nextBatch() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent++
	return c.batch + "." + strconv.Itoa(c.sent)
}

// report sends Dispatch holds in one request, where there are any, then calls in another, each
// named by a batch ID of its own (bus.DispatchRedeliveryRequest.Batch), after the requests an
// earlier send kept (reportQueue.send). It sends no GitHub request.
func (c *sweepCalls) report(calls []bus.RedeliveryCall, holds []bus.RedeliveryCallHold) {
	var requests []bus.DispatchRedeliveryRequest
	if len(holds) > 0 {
		requests = append(requests, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: c.s.Hook, Batch: c.nextBatch(), Holds: holds})
	}
	if len(calls) > 0 {
		requests = append(requests, bus.DispatchRedeliveryRequest{Operation: bus.RedeliveryCalls, Hook: c.s.Hook, Batch: c.nextBatch(), Calls: calls})
	}
	c.s.reports.send(c.ctx, c.s, requests)
}

// reportQueue keeps, oldest first, the requests of the sweeper's call reports that Dispatch did not
// answer, for the next send, at most maxUnreportedCalls calls and holds in all, each for at most
// maxReportAge.
type reportQueue struct {
	mu   sync.Mutex
	kept []keptReport
}

// keptReport is a request Dispatch did not answer, and when the sweeper first kept it, on its
// clock.
type keptReport struct {
	request bus.DispatchRedeliveryRequest
	since   time.Time
}

// send sends Dispatch the requests an earlier send kept, oldest first, then requests, one at a
// time. The first request Dispatch does not answer ends the send: it and every request after it
// are kept for the next send, the next batch of this sweep or the end of this or a later sweep, so
// a failed request drops none after it, and a Dispatch that does not answer costs one request's
// timeout a send. A kept request goes again under its batch ID, which Dispatch counts once across
// its processes (cmd/dispatch's redeliveryCallCounter creates the batch's key in the bucket), where
// a Dispatch process counted it and its answer was lost. Just before each request would go out, it
// reads the sweeper's clock and drops the request instead where it first kept it maxReportAge or
// more before (expired), whose key the bucket's TTL may remove before Dispatch reads it: so no
// request goes out past maxReportAge, however long the requests before it took to be answered. One
// WARN log line names the calls and holds it dropped.
func (q *reportQueue) send(ctx context.Context, s *Sweeper, requests []bus.DispatchRedeliveryRequest) {
	now := s.clock().Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	var expiredCalls, expiredHolds int
	defer func() {
		if expiredCalls+expiredHolds > 0 {
			s.Logger.Warn("webhook redelivery GitHub calls not counted in Dispatch's GitHub rate counter: Dispatch took none of their reports in the time the sweeper keeps them",
				append(s.hookAttrs(), "calls", expiredCalls, "holds", expiredHolds, "kept_for_at_most", maxReportAge.String())...)
		}
	}()
	pending := slices.Clone(q.kept)
	for _, request := range requests {
		pending = append(pending, keptReport{request: request, since: now})
	}
	q.kept = nil
	for i, kept := range pending {
		if kept.expired(s.clock().Now()) {
			expiredCalls, expiredHolds = expiredCalls+len(kept.request.Calls), expiredHolds+len(kept.request.Holds)
			continue
		}
		if _, err := s.Dispatch.RequestDispatchRedelivery(ctx, kept.request); err != nil {
			q.kept = pending[i:]
			droppedCalls, droppedHolds := q.bound()
			keptCalls, keptHolds := reportSize(q.kept)
			s.Logger.Warn("webhook redelivery GitHub calls not yet counted in Dispatch's GitHub rate counter; the sweeper sends them with its next report",
				append(s.hookAttrs(), "calls", keptCalls, "holds", keptHolds, "error", err)...)
			if droppedCalls+droppedHolds > 0 {
				s.Logger.Warn("webhook redelivery GitHub calls not counted in Dispatch's GitHub rate counter",
					append(s.hookAttrs(), "calls", droppedCalls, "holds", droppedHolds, "kept_at_most", maxUnreportedCalls)...)
			}
			return
		}
	}
}

// expired reports whether the sweeper first kept kept maxReportAge or more before now.
func (kept keptReport) expired(now time.Time) bool {
	return now.Sub(kept.since) >= maxReportAge
}

// bound drops the oldest kept requests until those left hold at most maxUnreportedCalls calls and
// holds, and answers the calls and holds it dropped.
func (q *reportQueue) bound() (calls, holds int) {
	for len(q.kept) > 0 {
		keptCalls, keptHolds := reportSize(q.kept)
		if keptCalls+keptHolds <= maxUnreportedCalls {
			break
		}
		calls, holds = calls+len(q.kept[0].request.Calls), holds+len(q.kept[0].request.Holds)
		q.kept = q.kept[1:]
	}
	return calls, holds
}

func reportSize(requests []keptReport) (calls, holds int) {
	for _, kept := range requests {
		calls, holds = calls+len(kept.request.Calls), holds+len(kept.request.Holds)
	}
	return calls, holds
}
