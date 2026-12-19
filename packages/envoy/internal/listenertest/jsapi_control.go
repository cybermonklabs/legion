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

// APIReport carries native observation evidence, separately from bank samples. Source and Subject
// name a reset request's owner, the inbox prefix of the connection whose trace counted it, and its
// subject; an api-cut-copied report carries its cut's timestamp, CutAt, which equals the scrape's
// APICut.At, and the bank's owner ledger at that cut, Owned.
type APIReport struct {
	Family         string          `json:"family,omitempty"`
	Origin         string          `json:"origin,omitempty"`
	Caller         string          `json:"caller,omitempty"`
	Code           string          `json:"code,omitempty"`
	Kind           string          `json:"kind,omitempty"`
	Outcome        string          `json:"outcome,omitempty"`
	Offset         *int            `json:"offset,omitempty"`
	Error          string          `json:"error,omitempty"`
	CallbackID     uint64          `json:"callback_id,omitempty"`
	DeliverSubject string          `json:"deliver_subject,omitempty"`
	Source         string          `json:"source,omitempty"`
	Subject        string          `json:"subject,omitempty"`
	CutAt          float64         `json:"cut_at,omitempty"`
	Owned          []APIOwnedCount `json:"owned,omitempty"`
	// Epoch orders each count against the bank's copied cuts.
	Epoch uint64 `json:"epoch,omitempty"`
	// AnsweredEpoch links an outcome to its operation's latest answer before the cut.
	AnsweredEpoch *uint64 `json:"answered_epoch,omitempty"`
}

// APIOwnedCount is one count of the bank's owner ledger at a cut, cumulative over the listener's
// lifetime: the attempts (Kind "A") or answers (Kind "R") of the SDK requests on Subject that the
// trace of the connection with inbox prefix Source counted, an answer by its own Code ("none", a
// decimal err_code, "missing" or "undecodable") and its Status header.
type APIOwnedCount struct {
	Source  string `json:"source"`
	Subject string `json:"subject"`
	Kind    string `json:"kind"`
	Code    string `json:"code,omitempty"`
	Status  string `json:"status,omitempty"`
	N       uint64 `json:"n"`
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
