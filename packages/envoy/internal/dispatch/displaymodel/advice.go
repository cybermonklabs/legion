package displaymodel

import (
	"encoding/json"
	"fmt"
	"slices"
)

func WithSuggestions(payload any, advice *WriteAdvice, suggestions *Suggestions) any {
	if advice != nil {
		advice.Suggestions = suggestions
		return WithAdvice(payload, advice)
	}
	return WithRawAdvice(payload, SuggestionsOnlyAdvice{Suggestions: suggestions})
}

type AdviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type AdviceDeclinedAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Note     string `json:"note"`
}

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
	PlanSize             *PlanSize             `json:"plan_size,omitempty" description:"The estimated tokens of each plan_task block of the issue's plan document as written, and one proposed cut of its tasks in two. A task's estimate is the byte length of its whole block over 3.75, rounded. Present only after a write that stored a version of an issue's plan document that holds a plan_task block. The numbers change nothing: the write, its status and every gate stand as they would without them."`
}

type SuggestionsOnlyAdvice struct {
	Suggestions *Suggestions `json:"suggestions"`
}

type DocumentBlocks struct {
	DecisionBlocks  int              `json:"decision_blocks"`
	UnparsedOpeners *UnparsedOpeners `json:"unparsed_openers,omitempty"`
}

type UnparsedOpeners struct {
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

type PlanSize struct {
	Tasks  []PlanTaskSize `json:"tasks" nullable:"false" description:"Each plan_task block in document order, with its estimated tokens."`
	Tokens int            `json:"tokens" description:"The total of the tasks' estimates."`
	Cut    *PlanCut       `json:"cut,omitempty" description:"Absent where the document holds fewer than two tasks, or where no split keeps each part between one third and two thirds of the tokens."`
}

type PlanTaskSize struct {
	ID     string `json:"id"`
	Tokens int    `json:"tokens"`
}

type PlanCut struct {
	Needs  int         `json:"needs" description:"The needs of tasks in b on tasks in a: a task's need on itself or on a task outside this document counts for nothing."`
	Proved bool        `json:"proved" description:"True where no split with each part between one third and two thirds of the tokens has fewer needs across it. False where the search of a plan of more than 20 tasks stopped at its bound, so the cut is the best it found."`
	A      PlanCutPart `json:"a" description:"The part that holds every task its tasks need."`
	B      PlanCutPart `json:"b"`
}

type PlanCutPart struct {
	Tasks  []string `json:"tasks" nullable:"false" description:"The part's task ids in document order."`
	Tokens int      `json:"tokens"`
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

type SupersededApproval struct {
	ApprovedVersion int                      `json:"approved_version"`
	CarriesVersion  *int                     `json:"carries_version"`
	Version         int                      `json:"version"`
	ApprovedBy      string                   `json:"approved_by"`
	DesignGates     []SupersededApprovalGate `json:"design_gates,omitempty"`
}

type SupersededApprovalGate struct {
	Issue string `json:"issue"`
	// kept for one release: steps-write-admits
	Step string `json:"step" enum:"decisions,criteria,spec"`
}

type MovedApprovalRequest struct {
	AskID     string                  `json:"ask_id"`
	Issue     string                  `json:"issue,omitempty"`
	Project   string                  `json:"project,omitempty"`
	Documents []MovedApprovalDocument `json:"documents"`
}

type MovedApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Primary          bool   `json:"primary"`
	Role             string `json:"role,omitempty"`
	RequestedVersion int    `json:"requested_version"`
	Version          int    `json:"version"`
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
