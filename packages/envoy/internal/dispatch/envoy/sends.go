package envoy

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// SendStateConnected and SendStateStopped are two of the three values of SendResult.State. A stopped session gets
// the message when it runs again. The third, no_receiver, is a running session that advertises no delivery mode.
const (
	SendStateConnected = listenerwire.SendConnected
	SendStateStopped   = listenerwire.SendStopped
)

// SendInput is a targeted Dispatch delivery through Envoy. Project is the event's project, empty for no project.
// Private says that Project was private when the message was sent, and Envoy then refuses a session outside it.
// LimitPassed, when non-nil, is asked before each request and before the message is stored: the caller judges the
// limit on its own clock, and a request that started runs on.
type SendInput struct {
	TargetSession  string
	Message        string
	Payload        json.RawMessage
	IdempotencyKey string
	Urgency        string
	ExpectsReply   contracts.ExpectsReply
	ConnectedOnly  bool
	DirectSend     *listenerwire.DirectSend
	Project        string
	Private        bool
	LimitPassed    func() bool
}

// SendResult identifies the envelope of a successful delivery. Duplicate reports that the stream held this message
// already, so the envelope id can name an earlier attempt's copy, and a caller reads none from a duplicate. How long
// a repeat is recognised: contracts.DeliveryDuplicateWindow. State is what the target was when Envoy was asked:
// SendStateConnected, SendStateStopped or no_receiver, and empty where a daemon took the message for it.
type SendResult struct {
	EnvelopeID string
	Recipient  string
	Duplicate  bool
	State      string
}

const sendSource = "dispatch"

// EnvelopeMessage is the message that is stored for input (contracts.AgentSendEnvelope): from Dispatch, with the
// frame as its payload whole, an empty one included. Dispatch's own queued copy of a send is built from it too.
func (input SendInput) EnvelopeMessage() contracts.Message {
	payload := string(input.Payload)
	return contracts.Message{
		Source:       sendSource,
		Text:         input.Message,
		Payload:      &payload,
		Urgency:      input.Urgency,
		ExpectsReply: input.ExpectsReply,
	}
}

func standInPayload(frame json.RawMessage) json.RawMessage {
	return json.RawMessage(model.StandInFrame(string(frame)))
}

func (input SendInput) described() string { return "a send to " + input.TargetSession }
