package changeplan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

const writeTime = 45 * time.Second

// Writer writes the words of a plan that a person did not give, such as a new issue's title.
type Writer struct {
	Model agentloop.Model
	Pace  *modelpace.Caller
}

// Bound is what one call of the text model may spend under its run's level (R10): the most
// output tokens it writes and the reasoning effort it asks for.
type Bound struct {
	OutputTokens int
	Effort       string
}

// Written is one call to the text model: the words it answered, the tokens the provider
// reported, and how long the call waited for the model pacer before it went out. A caller
// records Paced apart from the call's own time, which is why Write reports it.
type Written struct {
	Words  string
	Tokens int
	Paced  time.Duration
}

// ModelFault is a call to the text model that brought no words.
type ModelFault struct {
	Fault  agentloop.Fault
	Detail string
}

func (f ModelFault) Error() string { return "the model: " + string(f.Fault) + ": " + f.Detail }

// Write answers the model's reply to input under system, within bound, the tokens the call
// spent, and the time it waited for the pacer.
func (w *Writer) Write(ctx context.Context, bound Bound, system, input string) (Written, error) {
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	var held *modelpace.Reservation
	if w.Pace != nil {
		var err error
		if held, err = w.Pace.Reserve(ctx, going.PromptChars(system, messages, nil), bound.OutputTokens); err != nil {
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				return Written{Paced: refused.Waited}, err
			}
			return Written{}, err
		}
	}
	written := Written{}
	if held != nil {
		written.Paced = held.Waited()
	}
	model := w.Model
	model.Effort = bound.Effort
	result, err := agentloop.Call(ctx, agentloop.CallRequest{
		Model: model, System: system, Input: messages, NoCache: true, OutputTokens: bound.OutputTokens, Time: writeTime,
	})
	if err != nil {
		return written, err
	}
	written.Tokens = going.SpentTokens(result.Step.Usage)
	if held != nil && result.Step.Usage.Metered {
		held.Settle(written.Tokens)
	}
	if result.Fault != "" {
		return written, ModelFault{Fault: result.Fault, Detail: fmt.Sprintf("status %d", result.Status)}
	}
	var text strings.Builder
	for _, block := range result.Step.Blocks {
		if block.Kind == agentloop.TextBlock {
			text.WriteString(block.Text)
		}
	}
	written.Words = text.String()
	return written, nil
}
