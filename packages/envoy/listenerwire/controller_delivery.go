package listenerwire

import "time"

// ControllerDeliveryState describes eligibility at one session's membership epoch.
type ControllerDeliveryState struct {
	Epoch      uint64 `json:"epoch"`
	Controller bool   `json:"controller"`
	Pending    bool   `json:"pending"`
}

// ControllerDeliveryPermit names the original broker record that commit and cancellation must match.
type ControllerDeliveryPermit struct {
	ID       string `json:"id"`
	Sequence uint64 `json:"sequence"`
}

// ControllerDeliveryReservation binds a permit to a recipient and its eligibility epoch.
type ControllerDeliveryReservation struct {
	Permit    ControllerDeliveryPermit `json:"permit"`
	SessionID string                   `json:"session_id"`
	Epoch     uint64                   `json:"epoch"`
}

// ControllerClaimChange fixes one conditional write to the authoritative role bucket. An empty
// holder means vacant. The expected revision may be zero for a put that creates a new key.
type ControllerClaimChange struct {
	ID        string              `json:"id"`
	Role      string              `json:"role"`
	Key       string              `json:"key"`
	OldHolder string              `json:"old_holder"`
	NewHolder string              `json:"new_holder"`
	Revision  uint64              `json:"revision"`
	Value     []byte              `json:"value,omitempty"`
	Headers   map[string][]string `json:"headers,omitempty"`
	Delete    bool                `json:"delete,omitempty"`
}

// ControllerPendingClaimChange carries the write a helper can resume and the permits it must settle.
type ControllerPendingClaimChange struct {
	Change       ControllerClaimChange           `json:"change"`
	Reservations []ControllerDeliveryReservation `json:"reservations"`
}

const HistoricalMailPositionRoute = "/v1/sessions/{session}/historical-mail-position"

const (
	HistoricalMailPending       = "pending"
	HistoricalMailSettled       = "settled"
	HistoricalMailIndeterminate = "indeterminate"
)

// HistoricalMailPositionRequest binds the listener's read to an exact retained copy.
type HistoricalMailPositionRequest struct {
	Nonce                string `json:"nonce"`
	StreamID             string `json:"stream_id"`
	StreamEpoch          int64  `json:"stream_epoch"`
	Sequence             uint64 `json:"sequence"`
	Subject              string `json:"subject"`
	Operator             bool   `json:"operator,omitempty"`
	RelaySequence        uint64 `json:"relay_sequence,omitempty"`
	RelayDeliveries      uint64 `json:"relay_deliveries,omitempty"`
	RelayReaderCreatedNS int64  `json:"relay_reader_created_ns,omitempty"`
}

// HistoricalMailPosition binds the listener's verdict to the original and its reader.
type HistoricalMailPosition struct {
	Request           HistoricalMailPositionRequest `json:"request"`
	Verdict           string                        `json:"verdict"`
	Consumer          string                        `json:"consumer"`
	ConsumerCreatedAt time.Time                     `json:"consumer_created_at"`
	SelectionRevision *uint64                       `json:"selection_revision"`
}
