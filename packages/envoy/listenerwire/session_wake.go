package listenerwire

import (
	"crypto/sha256"
	"encoding/json"
)

const SessionWakeRoute = "/v1/legion/session-wake"

const (
	WakePrepare  = "prepare"
	WakeRead     = "read"
	WakeOpen     = "open"
	WakeOriginal = "original"
	WakeFallback = "fallback"
)

const CodeWakeRefused = "wake_refused"

// SessionWakeDelivery identifies one original outbox delivery. Sender and opaque key hold the
// original authority and identity across changes of recipient availability.
type SessionWakeDelivery struct {
	Sender  string `json:"source_session"`
	Key     string `json:"key"`
	Session string `json:"target_session"`
	Text    string `json:"message,omitempty"`
}

// Digest binds the answer to the request without repeating its message.
func (delivery SessionWakeDelivery) Digest() [32]byte {
	data, _ := json.Marshal(delivery)
	return sha256.Sum256(data)
}

// SessionWakeGuard names the exact open record in the same incarnation of the notification stream.
type SessionWakeGuard struct {
	Stream   string `json:"stream"`
	Sequence uint64 `json:"sequence"`
}

type SessionWakeRequest struct {
	Action         string              `json:"action"`
	Delivery       SessionWakeDelivery `json:"delivery"`
	DeliveryDigest [32]byte            `json:"delivery_digest"`
	Guard          SessionWakeGuard    `json:"guard"`
}

// ForHTTP binds the full message and sends its text only for the original delivery.
func (request SessionWakeRequest) ForHTTP() SessionWakeRequest {
	request.DeliveryDigest = request.Delivery.Digest()
	if request.Action != WakeOriginal {
		request.Delivery.Text = ""
	}
	return request
}

type SessionWakeResponse struct {
	DeliveryDigest [32]byte         `json:"delivery_digest"`
	Guard          SessionWakeGuard `json:"guard"`
	State          string           `json:"state"`
	EventID        string           `json:"event_id,omitempty"`
}
