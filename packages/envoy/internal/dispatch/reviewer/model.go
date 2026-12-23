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
	callTries           = 3
)

// The purposes of a model call, as Call.Purpose names them: each the name of the call's system
// prompt (prompts/<purpose>.md).
const (
	PurposeRewrite = "rewrite"
	PurposeDefine  = "define"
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

func call[T any](ctx context.Context, m Model, purpose string, p prepared, schema json.RawMessage, usable func(T) string, s streaming) (T, Call, error) {
	var none T
	c := Call{Purpose: purpose, Deployment: m.deployment()}
	clk := m.clock()
	deadline := clk.Now().Add(cmp.Or(m.Timeout, DefaultTimeout))
	ctx, cancel := clk.WithDeadline(ctx, deadline)
	defer cancel()
	var last error
	for c.Attempts < callTries {
		if last != nil && ctx.Err() != nil {
			break
		}
		value, made, err := m.try(ctx, deadline, &c, p, schema, s)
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

func (m Model) try(ctx context.Context, deadline time.Time, c *Call, p prepared, schema json.RawMessage, s streaming) (value json.RawMessage, made bool, err error) {
	output := DefaultOutputTokens
	var reservation *modelpace.Reservation
	if m.Pace != nil {
		reservation, err = m.Pace.ReserveBy(ctx, deadline, utf8.RuneCountInString(p.system)+utf8.RuneCountInString(p.input), output)
		if err != nil {
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				c.Queued += refused.Waited
			}
			return nil, false, &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", err)}
		}
		c.Queued += reservation.Waited()
	}
	clk := m.clock()
	left := deadline.Sub(clk.Now())
	if left <= 0 {
		if reservation != nil {
			reservation.Settle(0)
		}
		return nil, false, &ModelError{Purpose: c.Purpose, Err: fmt.Errorf("pace the call: %w", context.DeadlineExceeded)}
	}
	c.Attempts++
	started := clk.Now()
	history, input := p.messages()
	if s.begin != nil {
		s.begin()
	}
	var piece time.Time
	result, err := agentloop.Run(ctx, agentloop.Request{
		Model:       m.Model,
		System:      p.system,
		History:     history,
		Input:       input,
		CacheSystem: true,
		Session:     p.session(),
		Bounds:      agentloop.Bounds{Time: left, Calls: 1, OutputTokens: output},
		Final:       schema,
		OnPartial: func(_ int, snapshot json.RawMessage) error {
			if piece.IsZero() {
				piece = clk.Now()
			}
			if s.snapshot != nil {
				s.snapshot(snapshot)
			}
			return nil
		},
		Clock: clk,
	})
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
		return nil, true, &ModelError{Purpose: c.Purpose, Err: err}
	case result.Fault != "":
		return nil, true, &ModelError{Purpose: c.Purpose, Fault: result.Fault, Detail: result.Detail, Status: result.Status}
	}
	return result.Value, true, nil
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
