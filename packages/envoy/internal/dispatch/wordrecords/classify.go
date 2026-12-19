package wordrecords

import (
	"cmp"
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

const (
	DefaultCallTime  = 120 * time.Second
	CallOutputTokens = 1024
)

// Classifier reads one person's text through the records model group.
type Classifier struct {
	Model    agentloop.Model
	Pace     *modelpace.Caller
	CallTime time.Duration
	Clock    clock.Clock
}

type Verdict struct {
	Verdict string
	Words   []string
	Model   string
}

// Classify bounds pacing and the provider together and requests one native-schema verdict.
func (c Classifier) Classify(ctx context.Context, input string) (Verdict, error) {
	callTime := cmp.Or(c.CallTime, DefaultCallTime)
	ctx, cancel := cmp.Or[clock.Clock](c.Clock, clock.Real()).WithTimeout(ctx, callTime)
	defer cancel()
	if c.Pace != nil {
		// The records group keeps its whole charge: it settles no refund.
		if _, err := c.Pace.Reserve(ctx, utf8.RuneCountInString(SelectPrompt)+utf8.RuneCountInString(input), CallOutputTokens); err != nil {
			return Verdict{}, fmt.Errorf("pace the call: %w", err)
		}
	}
	result, err := agentloop.Run(ctx, agentloop.Request{
		Model:   c.Model,
		Clock:   c.Clock,
		System:  SelectPrompt,
		Input:   []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}},
		NoCache: true,
		Bounds:  agentloop.Bounds{Time: callTime, Calls: 1, OutputTokens: CallOutputTokens},
		Final:   VerdictSchema,
	})
	if err != nil {
		return Verdict{}, err
	}
	if result.Fault != "" {
		return Verdict{}, fmt.Errorf("%s: %s", result.Fault, cmp.Or(result.Detail, "no detail"))
	}
	verdict := Verdict{}
	if n := len(result.Steps); n > 0 {
		verdict.Model = result.Steps[n-1].Model
	}
	verdict.Verdict, verdict.Words, err = ParseVerdict(result.Value)
	if err != nil {
		return Verdict{}, err
	}
	if !AboutWords(verdict.Verdict) {
		verdict.Words = []string{}
	}
	verdict.Words = KeptWords(verdict.Words, input)
	return verdict, nil
}
