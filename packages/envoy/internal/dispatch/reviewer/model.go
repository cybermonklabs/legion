package reviewer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// Bounds of one model call where the caller's Model sets none.
const (
	// DefaultTimeout bounds one call, its wait for the pacer included.
	DefaultTimeout = 120 * time.Second
	// DefaultOutputTokens bounds one reply, the model's reasoning included: a model that reasons
	// spends its reasoning against this bound before it writes a rewrite or its definitions.
	DefaultOutputTokens = 32768
	// callTries is the most tries one call makes: a reply that is not the object its schema
	// names, or one its caller cannot use, is asked again up to twice more.
	callTries = 3
)

// The bounds of a model the operator's model gateway serves.
const (
	// GatewayHold is the longest the gateway holds one request before it answers: a rate limit's
	// retry-after, at most 60 s, and up to 0.75 s of jitter, while every deployment of the model's
	// pool cools down. It sends nothing while it holds.
	GatewayHold = 60*time.Second + 750*time.Millisecond
	// GatewayTimeout bounds one call of a model the gateway serves, its wait for the pacer
	// included. A person's Rewrite gives its first call no more than this from the run's start
	// either (api's askRewriteBound less the time to write its end), so a call of the gateway's
	// model has one bound wherever it is made. One hold and the longest rewrite take 130.75 s of
	// it, which leaves the pacer 139.25 s (Model.Hold).
	GatewayTimeout = 270 * time.Second
)

// The longest a reply takes once the model sends its first byte, by purpose: an ask's whole
// wording, 32,000 characters, rewritten, and the 20 selections a Define takes at most, defined
// over a record of about 100,000 tokens, each on claude-opus-5-5 with some time to spare.
const (
	RewriteReplyTime = 70 * time.Second
	DefineReplyTime  = 30 * time.Second
)

// The purposes of a model call, as Call.Purpose names them: each the name of the call's system
// prompt (prompts/<purpose>.md).
const (
	PurposeRewrite = "rewrite"
	PurposeDefine  = "define"
)

// replyTime is the longest reply of purpose (RewriteReplyTime, DefineReplyTime).
func replyTime(purpose string) time.Duration {
	if purpose == PurposeDefine {
		return DefineReplyTime
	}
	return RewriteReplyTime
}

// Model is the model the component calls and how. The caller chooses it: the server builds it
// from a model group's settings (DISPATCH_REWRITE_DEFINE_MODEL_*, pointed at the stand-in under
// DISPATCH_TEST_MODEL_URL).
type Model struct {
	// Model is the model and its endpoint.
	Model agentloop.Model
	// Pace is the caller's share of the model's deployment on the process's one pacer
	// (modelpace); nil paces nothing.
	Pace *modelpace.Caller
	// Timeout bounds one call, its wait for the pacer included; zero is DefaultTimeout (Bound).
	Timeout time.Duration
	// Hold is the longest the model's endpoint may hold one request before it answers
	// (GatewayHold for the model gateway). Where it is set, the pacer serves a try only while the
	// call has that hold and its purpose's longest reply (RewriteReplyTime, DefineReplyTime) left,
	// so no try is sent that a hold would leave no time to answer, and a call with less than that
	// from its start has its tries served only at once. Zero is an endpoint that holds nothing,
	// whose tries the pacer serves until the call's end.
	Hold time.Duration
	// Clock sets the call's deadline, runs each try's model run (agentloop.Request.Clock) and
	// measures each try's model time; nil is clock.Real().
	Clock clock.Clock
	// end, where it is not zero, is a moment on Clock by which each call ends, if it comes before
	// Bound's end (Within).
	end time.Time
}

// Bound is how long one call of the model may take, its wait for the pacer included: Timeout, or
// DefaultTimeout where Timeout is zero.
func (m Model) Bound() time.Duration {
	return cmp.Or(m.Timeout, DefaultTimeout)
}

// Within is m with each call ending within left of now on m's Clock, or at its Bound's end where
// that comes first; a left of zero or less ends a call before its first try. A caller that must
// answer or write by a moment of its own passes the time that moment leaves, so what it did
// before the call counts against the call.
func (m Model) Within(left time.Duration) Model {
	m.end = m.clock().Now().Add(left)
	return m
}

// callEnd is when a call that starts at now ends: Bound after now, or Within's end where that is
// sooner.
func (m Model) callEnd(now time.Time) time.Time {
	end := now.Add(m.Bound())
	if !m.end.IsZero() && m.end.Before(end) {
		return m.end
	}
	return end
}

// paced is ctx, the call's, as the pacer weighs a try of purpose against it. Where the model's
// endpoint holds requests (Hold), its deadline is the call's end less that hold and the
// purpose's longest reply. The pacer refuses a wait past a deadline and serves a try that needs
// none whatever its deadline (modelpace.Caller.Reserve), so a try it could serve only too late to
// be answered is refused when it asks.
func (m Model) paced(ctx context.Context, purpose string) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if m.Hold <= 0 || !ok {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline.Add(-(m.Hold + replyTime(purpose))))
}

func (m Model) clock() clock.Clock {
	if m.Clock == nil {
		return clock.Real()
	}
	return m.Clock
}

// deployment is the deployment the model's requests name: an Azure deployment where the endpoint
// names one apart from the model, else the model id, which is a Foundry chat deployment's name.
func (m Model) deployment() string {
	return cmp.Or(m.Model.Endpoint.Deployment, m.Model.ID)
}

// Call is one model call the component made: what it was for, the deployment its request named,
// the tries it made (Attempts), the model id the provider says served its last reply ("" where
// no reply came), what its tries used and cost together, how long they waited for the pacer
// (Queued) and how long their model runs took (Elapsed), and the fault its last try ended on, if
// any.
type Call struct {
	Purpose    string          `json:"purpose"`
	Deployment string          `json:"deployment"`
	Attempts   int             `json:"attempts"`
	Served     string          `json:"served"`
	Usage      agentloop.Usage `json:"usage"`
	Queued     time.Duration   `json:"queued"`
	Elapsed    time.Duration   `json:"elapsed"`
	Fault      agentloop.Fault `json:"fault,omitempty"`
}

// ModelError is a model call that gave no usable answer: the pacer could not serve it in time,
// the run could not be made, it ended on a fault (a provider error, the time bound, a refusal, a
// reply cut at its length), or its reply was not the object its schema names.
type ModelError struct {
	// Purpose is the call's purpose (Call.Purpose).
	Purpose string
	// Fault is the run's fault, and FaultMalformed for a reply this package could not read;
	// empty where Err ended the call.
	Fault agentloop.Fault
	// Detail says what happened, for a log.
	Detail string
	// Status is the HTTP error status the provider answered the call's last try with, where
	// Fault is FaultProviderError for that answer (agentloop.Result.Status), and zero
	// otherwise. It is a number and nothing of the provider's body, so a reader may be shown
	// it where Detail is kept for a log.
	Status int
	// Err is the error that ended the call before an answer: the pacer's, the run's or the
	// context's.
	Err error
	// QuotaFull is whether the pacer refused the try before it was made because the caller's
	// share of the deployment could not serve it in time (modelpace.ErrPastDeadline), as distinct
	// from a call that was made and ran out of time; RetryIn is how much longer the share needed
	// to serve it then, zero where it named no wait.
	QuotaFull bool
	RetryIn   time.Duration
}

func (e *ModelError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("reviewer: the %s call failed: %v", e.Purpose, e.Err)
	}
	return fmt.Sprintf("reviewer: the %s call ended on %s: %s", e.Purpose, e.Fault, cmp.Or(e.Detail, "no detail"))
}

func (e *ModelError) Unwrap() error { return e.Err }

// call makes one model call for purpose: system as the system prompt, input as the one user
// message, and a reply that must be one object of schema, decoded as T, which usable may still
// refuse with a detail ("" for a reply it can use; nil refuses none). A reply that is not such an
// object, or that usable refuses, is FaultMalformed, and the call asks again, callTries tries in
// all; so does a try that failed with no error status (FaultProviderError with Status 0): an
// Anthropic stream a proxy ended before its message_stop, and also a dial failure, a refused
// redirect or a token that could not be read. Every try waits for the pacer first, charged with
// the prompt's estimated tokens and the whole reply's bound, so every try is paid for, and settles
// that charge to the tokens the provider reported it used, where the provider reported them.
// Every try runs inside the call's one time bound (Model.Bound, Model.Within's end and ctx's own
// deadline, whichever is soonest): a try that cannot start inside it is not made, nor one the
// pacer could serve only too late to outlast the endpoint's hold (Model.Hold), and the call ends
// on the fault of the try before it. So a retry never makes a call last longer. Every failure is
// a *ModelError, and the Call holds every try made.
func call[T any](ctx context.Context, m Model, purpose, system, input string, schema json.RawMessage, usable func(T) string) (T, Call, error) {
	var none T
	c := Call{Purpose: purpose, Deployment: m.deployment()}
	ctx, cancel := context.WithDeadline(ctx, m.callEnd(m.clock().Now()))
	defer cancel()
	var last error
	for c.Attempts < callTries {
		if last != nil && ctx.Err() != nil {
			break
		}
		value, made, err := m.try(ctx, &c, system, input, schema)
		switch {
		case !made && last != nil:
			return none, c, last
		case err != nil:
			var failed *ModelError
			if !errors.As(err, &failed) || !(failed.Fault == agentloop.FaultMalformed ||
				failed.Fault == agentloop.FaultProviderError && failed.Status == 0) {
				return none, c, err
			}
			last = err
			continue
		}
		var reply T
		if err := json.Unmarshal(value, &reply); err != nil {
			last = malformed(&c, err.Error())
			continue
		}
		if usable != nil {
			if detail := usable(reply); detail != "" {
				last = malformed(&c, detail)
				continue
			}
		}
		return reply, c, nil
	}
	return none, c, last
}

// try makes one try of c: it waits for the pacer, runs the model and reads the object its reply
// must be, and adds to c what the try used, its wait and its run's time, its served model and its
// fault. It settles the try's reservation to the usage the provider reported, and keeps the whole
// charge where the provider reported none, as after a stream that broke, since what the try used
// is then unknown. made is false where no try was made, because the pacer could not serve it
// inside the call's bound, or early enough to outlast the endpoint's hold (Model.paced), or the
// bound was spent; the error then says so, and a reservation the pacer served for a try never
// sent is settled to nothing.
func (m Model) try(ctx context.Context, c *Call, system, input string, schema json.RawMessage) (value json.RawMessage, made bool, err error) {
	output := DefaultOutputTokens
	var reservation *modelpace.Reservation
	if m.Pace != nil {
		paced, cancel := m.paced(ctx, c.Purpose)
		reservation, err = m.Pace.Reserve(paced, utf8.RuneCountInString(system)+utf8.RuneCountInString(input), output)
		cancel()
		if err != nil {
			failed := &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", err)}
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				c.Queued += refused.Waited
				failed.QuotaFull, failed.RetryIn = errors.Is(refused, modelpace.ErrPastDeadline), refused.Needed
			}
			return nil, false, failed
		}
		c.Queued += reservation.Waited()
	}
	clk := m.clock()
	// The run's own bound is the time the call has left after the pacer's wait.
	left := m.Bound()
	if deadline, ok := ctx.Deadline(); ok {
		left = deadline.Sub(clk.Now())
	}
	if left <= 0 {
		if reservation != nil {
			reservation.Settle(0)
		}
		return nil, false, &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", context.DeadlineExceeded)}
	}
	c.Attempts++
	started := clk.Now()
	result, err := agentloop.Run(ctx, agentloop.Request{
		Model:   m.Model,
		System:  system,
		Input:   []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}},
		NoCache: true,
		Bounds:  agentloop.Bounds{Time: left, Calls: 1, OutputTokens: output},
		Final:   schema,
		Clock:   clk,
	})
	c.Elapsed += clk.Now().Sub(started)
	if reservation != nil && result.Usage.Metered {
		u := result.Usage
		reservation.Settle(u.Input + u.CacheWrite + u.CacheRead + u.Output)
	}
	c.Usage, c.Fault = plus(c.Usage, result.Usage), result.Fault
	if n := len(result.Steps); n > 0 {
		c.Served = result.Steps[n-1].Model
	}
	switch {
	case err != nil:
		return nil, true, &ModelError{Purpose: c.Purpose, Err: err}
	case result.Fault != "":
		return nil, true, &ModelError{Purpose: c.Purpose, Fault: result.Fault, Detail: result.Detail, Status: result.Status}
	}
	return result.Value, true, nil
}

// plus is two usages added, as agentloop adds a run's calls: the sum is metered where either
// side is.
func plus(a, b agentloop.Usage) agentloop.Usage {
	return agentloop.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheWrite: a.CacheWrite + b.CacheWrite, CacheRead: a.CacheRead + b.CacheRead,
		Reasoning: a.Reasoning + b.Reasoning,
		CostUSD:   a.CostUSD + b.CostUSD,
		Metered:   a.Metered || b.Metered,
	}
}

// malformed is a *ModelError for a reply that fits its schema and still cannot be used, and marks
// the call with it.
func malformed(c *Call, detail string) error {
	c.Fault = agentloop.FaultMalformed
	return &ModelError{Purpose: c.Purpose, Fault: agentloop.FaultMalformed, Detail: detail}
}
