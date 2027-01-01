package changeplan

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
)

const (
	writeTokens = 1500
	writeTime   = 45 * time.Second
)

// Writer writes the words of a plan that a person did not give, such as a new issue's title.
type Writer struct {
	Model agentloop.Model
	Pace  *modelpace.Caller
}

// ModelFault is a call to the text model that brought no words.
type ModelFault struct {
	Fault  agentloop.Fault
	Detail string
}

func (f ModelFault) Error() string { return "the model: " + string(f.Fault) + ": " + f.Detail }

// RefusalLogFields names the fault, and leaves out the detail.
func (f ModelFault) RefusalLogFields() []any { return []any{"model_fault", string(f.Fault)} }

// Write answers the model's reply to input under system, and the tokens the call spent.
func (w *Writer) Write(ctx context.Context, system, input string) (string, int, error) {
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	var held *modelpace.Reservation
	if w.Pace != nil {
		var err error
		if held, err = w.Pace.Reserve(ctx, going.PromptChars(system, messages, nil), writeTokens); err != nil {
			return "", 0, err
		}
	}
	result, err := agentloop.Call(ctx, agentloop.CallRequest{
		Model: w.Model, System: system, Input: messages, NoCache: true, OutputTokens: writeTokens, Time: writeTime,
	})
	if err != nil {
		return "", 0, err
	}
	spent := going.SpentTokens(result.Step.Usage)
	if held != nil && result.Step.Usage.Metered {
		held.Settle(spent)
	}
	if result.Fault != "" {
		return "", spent, ModelFault{Fault: result.Fault, Detail: fmt.Sprintf("status %d", result.Status)}
	}
	var text strings.Builder
	for _, block := range result.Step.Blocks {
		if block.Kind == agentloop.TextBlock {
			text.WriteString(block.Text)
		}
	}
	return text.String(), spent, nil
}
