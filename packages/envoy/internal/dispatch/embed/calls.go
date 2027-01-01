package embed

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// The outcomes of one call an embedding sent (Call.Outcome), in the words a search record's steps
// use for theirs: it answered; it failed, on an HTTP status, a transport error or an answer it could
// not read; its caller ended it, as FirstOf ends the calls whose answer it does not take; or a
// deadline ended it, its caller's or the client's own.
const (
	CallOK       = "ok"
	CallFailed   = "failed"
	CallCanceled = "canceled"
	CallTimedOut = "timed_out"
)

// CallHeaders are the headers of Azure's answer a Call keeps, those that say where Azure routed the
// call. An answer to an unauthenticated call carries apim-request-id alone; a Call keeps each that
// an answer carries.
var CallHeaders = []string{"apim-request-id", "azureml-model-session", "x-ms-client-request-id", "x-ms-region", "x-request-id"}

// CallHeaderMax is how many bytes of each header's value, and of each other header's name, a Call
// keeps: a request id is a UUID of 36, and the cut bounds what a search record stores for a value
// or a name Azure makes longer.
const CallHeaderMax = 40

// CallOtherHeadersMax and CallOtherHeaderBytes bound the names of the answer's other headers a Call
// keeps (Call.OtherHeaders), so the worst search record, with both calls of its embedding at these
// bounds beside its cold-drop sample, its filtered-pass steps and its rerank step, stays within its
// 9,000 bytes. Of names cut to CallHeaderMax bytes, a call keeps 2.
const (
	CallOtherHeadersMax  = 16
	CallOtherHeaderBytes = 96
)

// CallDeploymentMax is how many bytes of the deployment's name a Call keeps (Call.Deployment).
// Dispatch sets no bound on a deployment's name, and a call to a deployment Azure refuses is listed
// too, so the cut is what bounds the calls' part of the worst search record.
const CallDeploymentMax = 64

// Call is one HTTP call an embedding sent to its model service, as a CallLog lists it.
type Call struct {
	// Deployment is the deployment the call named, made storable UTF-8 and cut to
	// CallDeploymentMax bytes.
	Deployment string
	// Duration runs from the call's post to the end of its answer, on its client's clock; the
	// sign-in before it is left out.
	Duration time.Duration
	// Outcome is CallOK, CallFailed, CallCanceled or CallTimedOut.
	Outcome string
	// Taken is whether the embedding answered with this call's answer (FirstOf).
	Taken bool
	// Idle is how long the endpoint's host had had no call from this process when the call's
	// embedding began: 0 where another call was in flight, nil where none had ended yet. Every
	// call of one embedding to one host lists the same idle time.
	Idle *time.Duration
	// Headers are the CallHeaders the answer carried, each cut to CallHeaderMax bytes; nil where
	// no answer came.
	Headers map[string]string
	// OtherHeaders are the lower-cased, sorted names alone of the answer's other headers, within
	// CallOtherHeadersMax and CallOtherHeaderBytes; nil where no answer came.
	OtherHeaders []string
}

// CallLog lists the HTTP calls an embedding sends under a context that carries it (WithCallLog), in
// the order they began. Its zero value is ready, and it is safe for concurrent use.
type CallLog struct {
	mu    sync.Mutex
	calls []Call
	began []hostIdle
}

type hostIdle struct {
	host *endpointActivity
	idle *time.Duration
}

type callLogKey struct{}

// WithCallLog is ctx carrying log, in which each call an AzureClient makes under it is listed; ctx
// itself for a nil log.
func WithCallLog(ctx context.Context, log *CallLog) context.Context {
	if log == nil {
		return ctx
	}
	return context.WithValue(ctx, callLogKey{}, log)
}

func callLogOf(ctx context.Context) *CallLog {
	log, _ := ctx.Value(callLogKey{}).(*CallLog)
	return log
}

// Calls answers the calls listed. Its caller reads them once the embedding that sent them has
// returned, when each has ended and has its outcome: an AzureClient's call ends before the client's
// Embed returns, and FirstOf returns only once every call it sent has returned.
func (l *CallLog) Calls() []Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

func (l *CallLog) beginEmbedding(embedders []Embedder) {
	began := make([]hostIdle, 0, len(embedders))
	for _, embedder := range embedders {
		client, ok := embedder.(*AzureClient)
		if !ok || slices.ContainsFunc(began, func(read hostIdle) bool { return read.host == client.activity }) {
			continue
		}
		began = append(began, hostIdle{host: client.activity, idle: client.activity.idle()})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.began = began
}

func (l *CallLog) begin(host *endpointActivity, deployment string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	var idle *time.Duration
	if at := slices.IndexFunc(l.began, func(read hostIdle) bool { return read.host == host }); at >= 0 {
		idle = l.began[at].idle
	} else {
		idle = host.idleLocked(now)
	}
	l.calls = append(l.calls, Call{Deployment: deployment, Idle: idle})
	return len(l.calls) - 1
}

func (l *CallLog) end(at int, duration time.Duration, outcome string, headers map[string]string, others []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	call := &l.calls[at]
	call.Duration, call.Outcome, call.Headers, call.OtherHeaders = duration, outcome, headers, others
}

func (l *CallLog) take(slot *callSlot) {
	if l == nil || slot == nil || slot.at < 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls[slot.at].Taken = true
}

type callSlot struct{ at int }

type callSlotKey struct{}

func callSlotOf(ctx context.Context) *callSlot {
	slot, _ := ctx.Value(callSlotKey{}).(*callSlot)
	return slot
}

func callHeadersOf(header http.Header) (map[string]string, []string) {
	var kept map[string]string
	for _, name := range CallHeaders {
		value := header.Get(name)
		if value == "" {
			continue
		}
		if kept == nil {
			kept = make(map[string]string, len(CallHeaders))
		}
		kept[name], _ = text.HeadBytes(text.StorableReplacement(value), CallHeaderMax)
	}
	names := make([]string, 0, len(header))
	for name := range header {
		name = strings.ToLower(name)
		if !slices.Contains(CallHeaders, name) {
			names = append(names, name[:min(len(name), CallHeaderMax)])
		}
	}
	if len(names) == 0 {
		return kept, nil
	}
	slices.Sort(names)
	size := 0
	for index, name := range names {
		if index == CallOtherHeadersMax || size+len(name) > CallOtherHeaderBytes {
			return kept, names[:index]
		}
		size += len(name)
	}
	return kept, names
}

// CallClock is the clock an AzureClient times its calls on, which clock.Real() and a test's fake
// clock each fit.
type CallClock interface {
	Now() time.Time
}

type endpointActivity struct {
	clock    CallClock
	mu       sync.Mutex
	inFlight int
	lastEnd  time.Time
}

func (a *endpointActivity) begin(log *CallLog, deployment string) (time.Time, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	at := -1
	if log != nil {
		at = log.begin(a, deployment, now)
	}
	a.inFlight++
	return now, at
}

func (a *endpointActivity) idle() *time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.idleLocked(a.clock.Now())
}

func (a *endpointActivity) idleLocked(now time.Time) *time.Duration {
	switch {
	case a.inFlight > 0:
		return new(time.Duration(0))
	case !a.lastEnd.IsZero():
		return new(now.Sub(a.lastEnd))
	}
	return nil
}

func (a *endpointActivity) end() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	a.inFlight--
	if now.After(a.lastEnd) {
		a.lastEnd = now
	}
	return now
}

func (a *endpointActivity) quiet() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastEnd, a.inFlight == 0
}
