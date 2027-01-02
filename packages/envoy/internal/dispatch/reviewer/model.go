package reviewer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// Bounds of one model call where the caller's Model sets none.
const (
	// DefaultTimeout bounds one call, its wait for the pacer included.
	DefaultTimeout = 120 * time.Second
	// DefaultOutputTokens bounds one reply, the model's reasoning included: a model that reasons
	// spends its reasoning against this bound before it writes a rewrite or its definitions. A
	// Settle has a bound of its own (SettleReplyBound).
	DefaultOutputTokens = 32768
	// aidTries is the most tries a Rewrite or a Define makes: a reply that is not the object its
	// schema names, or one its caller cannot use, is asked again up to twice more.
	aidTries = 3
)

// The purposes of a model call, as Call.Purpose names them: each the name of the call's prompt
// (prompts/<purpose>.md).
const (
	PurposeRewrite = "rewrite"
	PurposeDefine  = "define"
	PurposeSettle  = "settle"
)

// Model is the model the component calls and how. The caller chooses it: the server builds it
// from a model group's settings (DISPATCH_REWRITE_DEFINE_MODEL_*, pointed at the stand-in under
// DISPATCH_TEST_MODEL_URL).
type Model struct {
	Model   agentloop.Model
	Pace    *modelpace.Caller
	Timeout time.Duration
	Clock   clock.Clock
}

func (m Model) clock() clock.Clock {
	if m.Clock == nil {
		return clock.Real()
	}
	return m.Clock
}

func (m Model) deployment() string {
	return cmp.Or(m.Model.Endpoint.Deployment, m.Model.ID)
}

// Call is one model call the component made: what it was for, the deployment its request named,
// the tries it made (Attempts), the model id the provider says served its last reply ("" where
// no reply came), what its tries used and cost together, how long they waited for the pacer
// (Queued) and how long their model runs took (Elapsed), when the first piece of a reply came, in
// the first try that got one (FirstPiece, the zero time where none did), and the fault its last
// try ended on, if any.
type Call struct {
	Purpose    string          `json:"purpose"`
	Deployment string          `json:"deployment"`
	Attempts   int             `json:"attempts"`
	Served     string          `json:"served"`
	Usage      agentloop.Usage `json:"usage"`
	Queued     time.Duration   `json:"queued"`
	Elapsed    time.Duration   `json:"elapsed"`
	FirstPiece time.Time       `json:"first_piece"`
	Fault      agentloop.Fault `json:"fault,omitempty"`
}

// ModelError is a model call that gave no usable answer: the pacer could not serve it in time,
// the run could not be made, it ended on a fault (a provider error, the time bound, a refusal, a
// reply cut at its length), or its reply was not the object its schema names.
type ModelError struct {
	Purpose string
	Fault   agentloop.Fault
	Detail  string
	Status  int
	Err     error
}

func (e *ModelError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("reviewer: the %s call failed: %v", e.Purpose, e.Err)
	}
	return fmt.Sprintf("reviewer: the %s call ended on %s: %s", e.Purpose, e.Fault, cmp.Or(e.Detail, "no detail"))
}

func (e *ModelError) Unwrap() error { return e.Err }

type terms struct {
	purpose       string
	tries, output int
	schema        json.RawMessage
	cached        bool
}

func aid(purpose string, schema json.RawMessage) terms {
	return terms{purpose: purpose, tries: aidTries, output: DefaultOutputTokens, schema: schema, cached: true}
}

func objectReply[T any](usable func(T) string) func(agentloop.Result) (T, string) {
	return func(result agentloop.Result) (T, string) {
		var reply T
		if err := json.Unmarshal(result.Value, &reply); err != nil {
			return reply, err.Error()
		}
		if usable == nil {
			return reply, ""
		}
		return reply, usable(reply)
	}
}

// call makes one model call on t's terms: p's system prompt, p's user message in the two parts its
// cut makes (prepared.messages), and a reply that is one object of t.schema, or free text where
// that is nil, which read may still refuse with a detail ("" for a reply it can use). A reply that
// is not such an object, or that read refuses, is FaultMalformed, and the call asks again, t.tries
// tries in all; so does a try that failed with no error status
// (FaultProviderError with Status 0): an Anthropic stream a proxy ended before its message_stop,
// and also a dial failure, a refused redirect or a token that could not be read. Every try waits
// for the pacer first, charged with the prompt's estimated tokens and the whole reply's bound, so
// every try is paid for, and settles that charge to the tokens the provider reported it used,
// where the provider reported them. Every try runs inside the call's one time bound
// (Model.Timeout, and ctx's own deadline where it is sooner): a try that cannot start inside it is
// not made, and the call ends on the fault of the try before it. So a retry never makes a call
// last longer. The bound runs on the model's clock, and each try is given it as a moment as well
// as through ctx, since a deadline context on a fake clock reports no deadline. s hands the reply
// on as the model writes it (drafting). Every failure is a *ModelError, and the Call holds every
// try made.
func call[T any](ctx context.Context, m Model, t terms, p prepared, read func(agentloop.Result) (T, string), s streaming) (T, Call, error) {
	var none T
	c := Call{Purpose: t.purpose, Deployment: m.deployment()}
	clk := m.clock()
	deadline := clk.Now().Add(cmp.Or(m.Timeout, DefaultTimeout))
	ctx, cancel := clk.WithDeadline(ctx, deadline)
	defer cancel()
	var last error
	for c.Attempts < t.tries {
		if last != nil && ctx.Err() != nil {
			break
		}
		result, made, err := m.try(ctx, deadline, &c, t, p, s)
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
		reply, detail := read(result)
		if detail != "" {
			last = malformed(&c, detail)
			continue
		}
		return reply, c, nil
	}
	return none, c, last
}

type streaming struct {
	begin    func()
	snapshot func(snapshot json.RawMessage)
}

func drafting[T, D any](draft func(D), read func(T) (D, bool)) streaming {
	if draft == nil {
		return streaming{}
	}
	return streaming{
		begin: func() {
			var zero D
			draft(zero)
		},
		snapshot: func(snapshot json.RawMessage) {
			var reply T
			if json.Unmarshal(snapshot, &reply) != nil {
				return
			}
			if shown, ok := read(reply); ok {
				draft(shown)
			}
		},
	}
}

// try makes one try of c on t's terms, which must end by deadline: it waits for the pacer and runs
// the model, handing the reply on as it streams (s), and adds to c what the try used, its wait and
// its run's time, when the first piece of its reply came where no try before it got one, its served
// model and its fault. It settles the try's reservation to the usage the provider reported, and
// keeps the whole charge where the provider reported none, as after a stream that broke, since what
// the try used is then unknown. made is false where no try was made, because the pacer could not
// serve it inside the call's bound or the bound was spent; the error then says so, and a
// reservation the pacer served for a try never sent is settled to nothing.
func (m Model) try(ctx context.Context, deadline time.Time, c *Call, t terms, p prepared, s streaming) (result agentloop.Result, made bool, err error) {
	var reservation *modelpace.Reservation
	if m.Pace != nil {
		reservation, err = m.Pace.ReserveBy(ctx, deadline, utf8.RuneCountInString(p.system)+utf8.RuneCountInString(p.input), t.output)
		if err != nil {
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				c.Queued += refused.Waited
			}
			return result, false, &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", err)}
		}
		c.Queued += reservation.Waited()
	}
	clk := m.clock()
	left := deadline.Sub(clk.Now())
	if left <= 0 {
		if reservation != nil {
			reservation.Settle(0)
		}
		return result, false, &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", context.DeadlineExceeded)}
	}
	c.Attempts++
	started := clk.Now()
	history, input := p.messages()
	if s.begin != nil {
		s.begin()
	}
	// agentloop calls OnPartial and OnText on a goroutine of its own and waits for it before Run
	// returns, so the moment this writes is the one read below.
	var piece time.Time
	received := func() {
		if piece.IsZero() {
			piece = clk.Now()
		}
	}
	request := agentloop.Request{
		Model:       m.Model,
		System:      p.system,
		History:     history,
		Input:       input,
		CacheSystem: t.cached,
		NoCache:     !t.cached,
		Bounds:      agentloop.Bounds{Time: left, Calls: 1, OutputTokens: t.output},
		Final:       t.schema,
		OnPartial: func(_ int, snapshot json.RawMessage) error {
			received()
			if s.snapshot != nil {
				s.snapshot(snapshot)
			}
			return nil
		},
		Clock: clk,
	}
	if t.cached {
		request.Session = p.session()
	}
	if t.schema == nil {
		request.OnText = func(string) error {
			received()
			return nil
		}
	}
	// arch: sends id=dispatch-model-writing in="Dispatch server" to="Model providers" via="HTTP or HTTPS Anthropic Messages, or HTTPS Azure Chat Completions" crosses="Going questions, rewrite or definition prompts, and model text" direction="two-way" when="DISPATCH_COMMAND_BAR_MODEL_KIND or DISPATCH_REWRITE_DEFINE_MODEL_KIND"
	result, err = agentloop.Run(ctx, request)
	if !piece.IsZero() && c.FirstPiece.IsZero() {
		c.FirstPiece = piece
	}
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
		return result, true, &ModelError{Purpose: c.Purpose, Err: err}
	case result.Fault != "":
		return result, true, &ModelError{Purpose: c.Purpose, Fault: result.Fault, Detail: result.Detail, Status: result.Status}
	}
	return result, true, nil
}

func (p prepared) messages() (history, input []agentloop.Message) {
	text := func(s string) []agentloop.Message {
		return []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: s}}}}
	}
	if p.cut >= len(p.input) {
		return nil, text(p.input)
	}
	return text(p.input[:p.cut]), text(p.input[p.cut:])
}

func (p prepared) session() string {
	sum := sha256.Sum256([]byte(p.system + "\x00" + p.input[:min(p.cut, len(p.input))]))
	return "dispatch-model-aid-" + hex.EncodeToString(sum[:16])
}

func plus(a, b agentloop.Usage) agentloop.Usage {
	return agentloop.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheWrite: a.CacheWrite + b.CacheWrite, CacheRead: a.CacheRead + b.CacheRead,
		Reasoning: a.Reasoning + b.Reasoning,
		CostUSD:   a.CostUSD + b.CostUSD,
		Metered:   a.Metered || b.Metered,
	}
}

func malformed(c *Call, detail string) error {
	c.Fault = agentloop.FaultMalformed
	return &ModelError{Purpose: c.Purpose, Fault: agentloop.FaultMalformed, Detail: detail}
}
