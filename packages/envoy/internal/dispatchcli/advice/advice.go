// Package advice renders the advice that Dispatch puts beside the answer of a write, and runs the
// reads that the advice needs: the related-item check of the write, the ask blocks it added, the
// questions a person declined, and the lines that tell the writer what the issue asks of them next.
package advice

import (
	"encoding/json"

	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/search"
)

// Hit is one related match of a related-item check, with its snippet tree left undecoded.
type Hit = search.WriteSuggestion[json.RawMessage]

// Suggestions is the result of one related-item check.
type Suggestions = search.Suggestions[Hit]

// Advice is the advice of one write, of an issue or of a document.
type Advice = wire.WriteAdvice[Hit]

// Options says what the write was.
type Options struct {
	AskReply        bool
	PrimarySpec     bool
	Plan            bool
	SetsStatus      bool
	ReplyToOwnAsk   bool
	LegionRunsIssue bool
}

// Lines is the advice of a write of tool on key.
func Lines(tool, key string, a *Advice, opts Options) []string { return nil }

// OtherLines is what render returns.
func OtherLines(render func() ([]string, error)) []string { return nil }
