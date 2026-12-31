package workflowstore

import (
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// WorkflowAsk holds the current question, answer and approval basis of one issue-owned ask.
type WorkflowAsk struct {
	ID              string                `json:"id"`
	Link            string                `json:"link"`
	Kind            string                `json:"kind"`
	State           string                `json:"state" closedset:"ask_state"`
	Revision        int                   `json:"revision"`
	Author          model.Actor           `json:"author"`
	Question        string                `json:"question"`
	Options         []model.AskOption     `json:"options" nullable:"false"`
	Multiple        bool                  `json:"multiple"`
	WaitingOn       string                `json:"waiting_on,omitempty" enum:"human,agent"`
	WaitingOnPerson string                `json:"waiting_on_person,omitempty"`
	Opened          *WorkflowPeopleSource `json:"opened"`
	Answered        *WorkflowPeopleSource `json:"answered"`
	Answer          *model.AskAnswer      `json:"answer"`
	Resolution      *model.AskResolution  `json:"resolution"`
	Approval        *model.AskApproval    `json:"approval"`
}

// WorkflowAskRevisionEventsSQL lists the events that change an ask's wait basis.
const WorkflowAskRevisionEventsSQL = `('ask.opened', 'ask.edited', 'ask.handed_back')`

// WorkflowAskLink returns the issue-scoped link for an ask.
func WorkflowAskLink(issue, id string) string {
	return "dispatch://" + issue + "/ask/" + id
}

func workflowAnswerFromEvent(raw json.RawMessage) (*model.AskAnswer, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var answer model.AskAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	answer.Act = WorkflowPublicActor(model.Actor{Act: answer.Act}).Act
	return &answer, nil
}
