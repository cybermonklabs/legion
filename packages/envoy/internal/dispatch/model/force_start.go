package model

import "time"

const (
	ForceStartRequested = "issue.force_start_requested"
	ForceStartDecided   = "issue.force_start_decided"
)

// ForceStartRequest is authorization, not a daemon admission decision. LastSeq is the
// sequence of its own requested event, never the issue's sequence before that append.
// Actor carries no credential. Scopes is the separately recorded resolved scope snapshot.
type ForceStartRequest struct {
	RequestID      string    `json:"request_id" format:"uuid"`
	Project        string    `json:"project"`
	Issue          string    `json:"issue"`
	LastSeq        int       `json:"last_seq"`
	Labels         []string  `json:"labels"`
	Actor          Actor     `json:"actor"`
	CredentialKind string    `json:"credential_kind" enum:"cookie,personal_token,broker_token"`
	Scopes         []string  `json:"scopes"`
	CreatedAt      time.Time `json:"created_at"`
	Deadline       time.Time `json:"deadline"`
}

// WithOwnerLastSeq lets the event insert stamp its actual sequence into the payload.
func (request ForceStartRequest) WithOwnerLastSeq(seq int) any {
	request.LastSeq = seq
	return request
}

// ForceStartResult is the daemon's stored terminal decision. Dispatch never infers one
// from an acknowledgement, a deadline or a newer daemon generation.
type ForceStartResult struct {
	RequestID  string `json:"request_id" format:"uuid"`
	Issue      string `json:"issue"`
	State      string `json:"state" enum:"started,refused"`
	Generation *int64 `json:"generation,omitempty" minimum:"0"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

// ForceStartResponse is the created request's current state. Pending is not a
// terminal daemon result and contains no outcome or invented prerequisite.
type ForceStartResponse struct {
	RequestID  string `json:"request_id" format:"uuid"`
	Issue      string `json:"issue"`
	State      string `json:"state" enum:"started,refused,pending"`
	Generation *int64 `json:"generation,omitempty" minimum:"0"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

// ForceStartStarted is the complete started arm of both public result unions.
type ForceStartStarted struct {
	RequestID  string `json:"request_id" format:"uuid"`
	Issue      string `json:"issue"`
	State      string `json:"state" enum:"started"`
	Generation *int64 `json:"generation,omitempty" minimum:"0"`
}

// ForceStartRefused requires the prerequisite's code and message and no start.
type ForceStartRefused struct {
	RequestID  string `json:"request_id" format:"uuid"`
	Issue      string `json:"issue"`
	State      string `json:"state" enum:"refused"`
	Generation *int64 `json:"generation,omitempty" minimum:"0"`
	Code       string `json:"code" minLength:"1"`
	Message    string `json:"message" minLength:"1"`
}

// ForceStartPending carries correlation only, not a terminal result or generation.
type ForceStartPending struct {
	RequestID string `json:"request_id" format:"uuid"`
	Issue     string `json:"issue"`
	State     string `json:"state" enum:"pending"`
}

// ForceStartRequestState remains pending until a daemon publishes its durable decision.
type ForceStartRequestState struct {
	Request ForceStartRequest `json:"request"`
	Result  *ForceStartResult `json:"result"`
}

// ForceStartGrantHolder names exactly one explicit grant's holder. A token is named
// by its owner and id, never its name, secret, prefix or hash.
type ForceStartGrantHolder struct {
	Person string                `json:"person,omitempty"`
	Token  *ForceStartGrantToken `json:"token,omitempty"`
}

type ForceStartGrantToken struct {
	Owner string `json:"owner"`
	ID    string `json:"id"`
}

type ForceStartGrant struct {
	Holder    ForceStartGrantHolder `json:"holder"`
	GrantedBy string                `json:"granted_by"`
	GrantedAt time.Time             `json:"granted_at"`
}
