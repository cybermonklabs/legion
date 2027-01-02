package displaymodel

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/advice"
)

func WithSuggestions(payload any, advice *WriteAdvice, suggestions *Suggestions) any {
	if advice != nil {
		advice.Suggestions = suggestions
		return WithAdvice(payload, advice)
	}
	return WithRawAdvice(payload, SuggestionsOnlyAdvice{Suggestions: suggestions})
}

type (
	AdviceAsk              = advice.AdviceAsk
	AdviceDeclinedAsk      = advice.AdviceDeclinedAsk
	DocumentBlocks         = advice.DocumentBlocks
	UnparsedOpeners        = advice.UnparsedOpeners
	SupersededApproval     = advice.SupersededApproval
	SupersededApprovalGate = advice.SupersededApprovalGate
	MovedApprovalRequest   = advice.MovedApprovalRequest
	MovedApprovalDocument  = advice.MovedApprovalDocument
)

type WriteAdvice struct {
	IssueStatus             string      `json:"issue_status" closedset:"issue_status"`
	SessionWritesSinceHuman *int        `json:"session_writes_since_human,omitempty" description:"Counts the caller's messages, comments and asks on this issue since the last event by a person or the last reminder for this session on this issue, whichever came later. A count of 100 means 100 or more. The count excludes merge train acceptance records. A merge train acceptance record omits this field."`
	YourOpenAsks            []AdviceAsk `json:"your_open_asks"`
	LegionManagedStatus     *bool       `json:"legion_managed_status,omitempty"`
	*DocumentBlocks
	*EditBlocks
	SupersededApproval   *SupersededApproval   `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *MovedApprovalRequest `json:"moved_approval_request,omitempty"`
	DeclinedAsks         []AdviceDeclinedAsk   `json:"declined_asks,omitempty"`
	Suggestions          *Suggestions          `json:"suggestions,omitempty"`
}

type SuggestionsOnlyAdvice struct {
	Suggestions *Suggestions `json:"suggestions"`
}

type EditBlocks struct {
	DecisionBlocksAdded   int                  `json:"decision_blocks_added"`
	DecisionBlockChecks   []DecisionBlockCheck `json:"decision_block_checks,omitempty"`
	AnsweredAsksReverting []AdviceAsk          `json:"answered_asks_reverting,omitempty" description:"The answered asks whose question, options, urgency or multiple this edit changed in their blocks. The next settlement of the document writes back what the person answered, so the change does not last. A different question needs a new ask."`
}

type DecisionBlockCheck struct {
	BlockID     string       `json:"block_id"`
	Question    string       `json:"question"`
	Suggestions *Suggestions `json:"suggestions"`
}

type advised struct {
	payload any
	advice  any
}

func (response advised) MarshalJSON() ([]byte, error) {
	payload, err := json.Marshal(response.payload)
	if err != nil {
		return nil, err
	}
	if len(payload) < 2 || payload[0] != '{' || payload[len(payload)-1] != '}' {
		return nil, fmt.Errorf("write advice payload must be a JSON object")
	}
	advice, err := json.Marshal(response.advice)
	if err != nil {
		return nil, err
	}
	key := `"advice":`
	if len(payload) > 2 {
		key = "," + key
	}
	return slices.Concat(payload[:len(payload)-1], []byte(key), advice, []byte("}")), nil
}

// Reshaped is value as reshape makes it, with the advice that WithAdvice or WithRawAdvice put beside
// value, if any.
func Reshaped(value any, reshape func(payload any) any) any {
	if response, ok := value.(advised); ok {
		response.payload = reshape(response.payload)
		return response
	}
	return reshape(value)
}

func WithAdvice(payload any, advice *WriteAdvice) any {
	if advice == nil {
		return payload
	}
	return advised{payload: payload, advice: advice}
}

func WithRawAdvice(payload any, advice any) any {
	return advised{payload: payload, advice: advice}
}
