package listenertest

import (
	"encoding/json"
	"net/http"
	"testing"
)

const (
	BarrierAPIAttemptRecorded            = "api-attempt-recorded"
	BarrierAPIAnswerBeforeAccounting     = "api-answer-before-accounting"
	BarrierAPIAnswerAccounted            = "api-answer-accounted"
	BarrierAPIRawRefusalBeforeAccounting = "api-raw-refusal-before-accounting"
	BarrierAPICutCopied                  = "api-cut-copied"
	BarrierAPIStartupComplete            = "api-startup-requests-complete"
	BarrierAPIPeriodicBeforeWork         = "api-periodic-before-work"
	BarrierAPIOperationSettled           = "api-operation-settled"
	BarrierAPIResetRequestParked         = "api-reset-request-parked"
	BarrierAPIResetBeforeAccounting      = "api-reset-before-accounting"
	BarrierConsumerNamesBeforePage       = "consumer-names-before-page"
	BarrierConsumerNamesAfterFailure     = "consumer-names-after-failure"
	EventAPIResetArrived                 = "api-reset-request-arrived"
	EventAPIResetParked                  = "api-reset-request-parked"
	EventAPIResetHookReturned            = "api-reset-request-hook-returned"
	EventAPINativeCallSettled            = "api-native-call-settled"
)

// APIReport carries native observation evidence, separately from bank samples.
type APIReport struct {
	Family         string `json:"family,omitempty"`
	Origin         string `json:"origin,omitempty"`
	Caller         string `json:"caller,omitempty"`
	Code           string `json:"code,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
	Offset         *int   `json:"offset,omitempty"`
	Error          string `json:"error,omitempty"`
	CallbackID     uint64 `json:"callback_id,omitempty"`
	DeliverSubject string `json:"deliver_subject,omitempty"`
	// Subject is, on an api-attempt-recorded event and on an SDK answer's events, the request's
	// subject; a raw answer or refusal carries none.
	Subject string `json:"subject,omitempty"`
	// Epoch is, on an api-cut-copied event, the number of the bank's cuts copied so far, this one
	// included, and on an api-attempt-recorded, api-answer-accounted, api-raw-refusal-accounted or
	// api-operation-settled event the number copied before the count.
	Epoch uint64 `json:"epoch,omitempty"`
	// ReportCount is a count report's serial or a cut's watermark of all earlier reports. It is
	// nil in older captures; an own-head read needs the watermark, including an explicit zero.
	ReportCount *uint64 `json:"report_count,omitempty"`
	// AnsweredEpoch is, on an api-operation-settled event, the number of cuts copied before the
	// latest answer of the outcome's operation since its last outcome; nil for none.
	AnsweredEpoch *uint64 `json:"answered_epoch,omitempty"`
}

// APICommand selects a native fixture action on the tagged listener. Counts-off
// builds take exactly the same commands and inputs as counted builds.
type APICommand struct {
	Action    string `json:"action"`
	Client    string `json:"client"`
	Call      string `json:"call"`
	URL       string `json:"url,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	Seed      string `json:"seed,omitempty"`
	Method    string `json:"method,omitempty"`
	Stream    string `json:"stream,omitempty"`
	Name      string `json:"name,omitempty"`
	Oversized bool   `json:"oversized,omitempty"`
	Timeout   string `json:"timeout,omitempty"`
}

type APIResult struct {
	Error              string `json:"error"`
	Draining           bool   `json:"draining"`
	MaxPayload         bool   `json:"max_payload"`
	ReconnectBuffer    bool   `json:"reconnect_buffer"`
	Canceled           bool   `json:"canceled"`
	Closed             bool   `json:"closed"`
	Deadline           bool   `json:"deadline"`
	Consumer           string `json:"consumer,omitempty"`
	Status             string `json:"status"`
	SubscriptionClosed bool   `json:"subscription_closed"`
	NumSubscriptions   int    `json:"num_subscriptions,omitempty"`
	// SubjectsRead is, for an open, whether the client's Connect saw its read of the deployed
	// stream's subjects answered.
	SubjectsRead bool `json:"subjects_read"`
}

func (c *Control) API(t testing.TB, command APICommand) APIResult {
	t.Helper()
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	status := http.StatusOK
	switch command.Action {
	case "cancel", "close", "drain", "flush", "stop":
		status = http.StatusNoContent
	}
	var result APIResult
	var answer any = &result
	if status == http.StatusNoContent {
		answer = nil
	}
	c.call(t, http.MethodPost, "/test/jsapi", data, status, answer)
	return result
}
