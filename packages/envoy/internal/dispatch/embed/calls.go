package embed

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The outcomes of one call an embedding sent (Call.Outcome), in the words a search record's steps
// use for theirs: it answered; it failed, on an HTTP status, a transport error or an answer it could
// not read; its caller ended it, as FirstOf ends the calls whose answer it does not take; or a
// deadline ended it, its caller's or the client's own (azureRequestTimeout).
const (
	CallOK       = "ok"
	CallFailed   = "failed"
	CallCanceled = "canceled"
	CallTimedOut = "timed_out"
)

// CallHeaders are the headers of Azure's answer a Call keeps, those that say where Azure routed the
// call. An unauthenticated POST to the production endpoint on 2026-12-18 answered 401 with
// apim-request-id and none of the others, which only an answer to a signed-in call can carry; a
// Call keeps each that an answer carries.
var CallHeaders = []string{"apim-request-id", "azureml-model-session", "x-ms-client-request-id", "x-ms-region", "x-request-id"}

// CallHeaderMax is how many bytes of each header's value, and of each other header's name, a Call
// keeps: a request id is a UUID of 36, and the cut bounds what a search record stores for a value
// or a name Azure makes longer.
const CallHeaderMax = 40

// CallOtherHeadersMax and CallOtherHeaderBytes bound the names of the answer's other headers a Call
// keeps (Call.OtherHeaders): at most 20 names, and at most 320 bytes of them in all, which keep the
// worst search record within its 9,000 bytes (the api package's
// TestTheWorstSearchRecordRowFitsNineThousandBytes). No answer to a signed-in call has been seen, so
// these names are what the first records of one show.
const (
	CallOtherHeadersMax  = 20
	CallOtherHeaderBytes = 320
)

// CallDeploymentMax is how many bytes of the deployment's name a Call keeps (Call.Deployment): four
// times the longest name Dispatch is set to call, eval-embed-v-4-0. Dispatch sets no bound on
// DISPATCH_AZURE_EMBED_DEPLOYMENT or the hedge's, and a call to a deployment Azure refuses is listed
// too, so the cut is what bounds the calls' part of the worst search record (the api package's
// TestTheWorstSearchRecordRowFitsNineThousandBytes). The record's embedder column holds the
// primary's whole identity, as it did before calls were listed.
const CallDeploymentMax = 64

// Call is one HTTP call an embedding sent to its model service, as a CallLog lists it.
type Call struct {
	// Deployment is the deployment the call's body named, made storable UTF-8 and cut to
	// CallDeploymentMax bytes at a whole character.
	Deployment string
	// Duration is the call's time on its client's clock, from its post to the end of its answer,
	// its sign-in left out.
	Duration time.Duration
	Outcome  string
	// Taken is whether the call's answer is the one the embedding answered with (FirstOf).
	Taken bool
	// Idle is how long the endpoint's host had had no call from this process when the call's
	// embedding began (FirstOf), or when the call began for one sent on its own: since the last
	// call to end, 0 where another was in flight, and nil where none had ended yet. Every call of
	// one embedding to one host lists the same idle time, whichever began first.
	Idle *time.Duration
	// Headers are the CallHeaders the answer carried, made storable UTF-8 and cut to CallHeaderMax
	// bytes at a whole character; nil where no answer came.
	Headers map[string]string
	// OtherHeaders are the names, without their values, of the answer's other headers, lower-cased
	// and sorted, each cut to CallHeaderMax bytes, the first CallOtherHeadersMax of them that fit in
	// CallOtherHeaderBytes; nil where no answer came.
	OtherHeaders []string
}

// CallLog lists the HTTP calls an embedding sends under a context that carries it (WithCallLog), in
// the order they began. A search puts one on its query embedding's context, so its record lists
// each call the embedding sent. Its zero value is ready, and it is safe for concurrent use.
type CallLog struct {
	mu      sync.Mutex
	calls   []Call
	running int
	// ended is closed, and replaced, each time a call ends while Calls waits.
	ended chan struct{}
	// began is the idle time of each host the embedding calls, read as the embedding began
	// (beginEmbedding), which each of its calls to that host lists.
	began []hostIdle
}

// hostIdle is one host's idle time (Call.Idle) as an embedding began.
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

// Calls answers the calls listed, once every call that began has ended, or as they stand once ctx
// ends first, when a call that has not ended has no outcome yet. A search reads them as it stores
// its record. An embedding through FirstOf has every call ended once it returns; a search that
// answered before its embedding did (the api package's queryEmbedding) ended the embedding as it
// answered, and Calls waits for its calls to return.
func (l *CallLog) Calls(ctx context.Context) []Call {
	for {
		l.mu.Lock()
		if l.running == 0 {
			defer l.mu.Unlock()
			return slices.Clone(l.calls)
		}
		if l.ended == nil {
			l.ended = make(chan struct{})
		}
		ended := l.ended
		l.mu.Unlock()
		select {
		case <-ended:
		case <-ctx.Done():
			l.mu.Lock()
			defer l.mu.Unlock()
			return slices.Clone(l.calls)
		}
	}
}

// beginEmbedding reads, as an embedding sent through embedders begins, the idle time of each
// host the embedding calls, so each of its calls to that host lists it however long its sign-in
// took and whichever call began first. Only an AzureClient keeps a record of its host's calls.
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

// begin lists a call to deployment that begins at now on host, whose lock its caller holds, and
// answers its place. The call lists the idle time the log read for host as its embedding began
// (beginEmbedding), or else host's at now.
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
	l.running++
	return len(l.calls) - 1
}

// end records how the call at at ended.
func (l *CallLog) end(at int, duration time.Duration, outcome string, headers map[string]string, others []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	call := &l.calls[at]
	call.Duration, call.Outcome, call.Headers, call.OtherHeaders = duration, outcome, headers, others
	l.running--
	if l.ended != nil {
		close(l.ended)
		l.ended = nil
	}
}

// take marks the call slot names as the one whose answer was taken; a nil log or slot, or a slot no
// client wrote, marks nothing.
func (l *CallLog) take(slot *callSlot) {
	if l == nil || slot == nil || slot.at < 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls[slot.at].Taken = true
}

// callSlot is where the client that one of FirstOf's calls reached writes the place of its call in
// the CallLog, so FirstOf marks the call whose answer it takes. at is -1 until a client writes it.
type callSlot struct{ at int }

type callSlotKey struct{}

func callSlotOf(ctx context.Context) *callSlot {
	slot, _ := ctx.Value(callSlotKey{}).(*callSlot)
	return slot
}

// callHeadersOf is the CallHeaders header carries, made storable UTF-8 and cut to CallHeaderMax
// bytes at a whole character, and the names of its other headers as Call.OtherHeaders keeps them;
// nil for none.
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

// CallClock is the clock an AzureClient times its calls on: a narrowing of clock.Clock
// (internal/clock), so clock.Real() and a test's clocktest.Fake each fit it.
type CallClock interface {
	Now() time.Time
}

// endpointActivity is when this process's calls to one endpoint's host ran: how many are in flight
// and when the last one ended, which a Call's idle time and KeepWarm read. An AzureClient shares
// one with each client ForDeployment makes of it, so the calls of every caller of those clients
// count: a search's, the related-item check's, the embedding queue's and the keep-warm's.
type endpointActivity struct {
	clock    CallClock
	mu       sync.Mutex
	inFlight int
	// lastEnd is when the last call to end ended, zero before the first.
	lastEnd time.Time
}

// begin records a call that begins now, and lists it in log, if any, as a call to deployment
// (CallLog.begin), under the one hold of the host's lock that counts it in flight, so the order
// of log's calls is the order they began on the host and each call's idle time is read before
// it counts. It answers when the call began and its place in log, -1 for no log.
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

// idle answers the host's idle time now (Call.Idle).
func (a *endpointActivity) idle() *time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.idleLocked(a.clock.Now())
}

// idleLocked is the host's idle time at now, under the lock its caller holds: since its last call
// ended, 0 while a call is in flight, and nil before the first has ended.
func (a *endpointActivity) idleLocked(now time.Time) *time.Duration {
	switch {
	case a.inFlight > 0:
		return new(time.Duration(0))
	case !a.lastEnd.IsZero():
		return new(now.Sub(a.lastEnd))
	}
	return nil
}

// end records a call that ends now, and answers when.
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

// quiet answers when the host's last call ended, zero before the first, and whether no call to it
// is in flight.
func (a *endpointActivity) quiet() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastEnd, a.inFlight == 0
}
