package listenerwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	deliberateDelivery        = "deliberate"
	invalidControllerDelivery = "[invalid]"
)

// DispatchDeliberate is absent at zero and otherwise takes only the JSON literal true.
type DispatchDeliberate uint8

const (
	dispatchDeliberateSet DispatchDeliberate = iota + 1
	dispatchDeliberateInvalid
)

// Validate reports whether the stored marker is absent or true.
func (d DispatchDeliberate) Validate() error {
	if d == 0 || d == dispatchDeliberateSet {
		return nil
	}
	return fmt.Errorf("dispatch_deliberate must be true or omitted")
}

func (d DispatchDeliberate) MarshalJSON() ([]byte, error) {
	if d == dispatchDeliberateSet {
		return []byte("true"), nil
	}
	return nil, fmt.Errorf("dispatch_deliberate must be true or omitted")
}

func (d *DispatchDeliberate) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
		*d = dispatchDeliberateSet
		return nil
	}
	*d = dispatchDeliberateInvalid
	return fmt.Errorf("dispatch_deliberate must be true or omitted")
}

// ValidateDispatchDeliveryClass refuses malformed or conflicting classification fields.
func (e Envelope) ValidateDispatchDeliveryClass() error {
	if e.ControllerDelivery == invalidControllerDelivery {
		return fmt.Errorf("controller_delivery must be a nonempty string")
	}
	if err := e.DispatchDeliberate.Validate(); err != nil {
		return err
	}
	if e.DispatchDeliberate == dispatchDeliberateSet && e.ControllerDelivery != "" {
		return fmt.Errorf("cannot combine controller_delivery and dispatch_deliberate")
	}
	return nil
}

// DispatchDeliveryClass reads the class of an envelope whose classification fields have been validated.
func (e Envelope) DispatchDeliveryClass() string {
	if e.DispatchDeliberate == dispatchDeliberateSet {
		return deliberateDelivery
	}
	return e.ControllerDelivery
}

// ForBroker writes deliberately delivered mail in the additive form old readers can ignore.
func (e Envelope) ForBroker() Envelope {
	if e.ControllerDelivery == deliberateDelivery && e.DispatchDeliberate == 0 {
		e.ControllerDelivery = ""
		e.DispatchDeliberate = dispatchDeliberateSet
	}
	return e
}

// ReadControllerDelivery records the difference between an absent class and an unreadable class.
func (e *Envelope) ReadControllerDelivery(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var class string
	if json.Unmarshal(raw, &class) != nil || class == "" {
		class = invalidControllerDelivery
	}
	e.ControllerDelivery = class
}

// DecodeDeliveryEnvelope reads the classification fields without requiring a full stored envelope.
func DecodeDeliveryEnvelope(data []byte) (Envelope, error) {
	var item Envelope
	wire := struct {
		IgnoredClass ignoredEnvelopeField `json:"CONTROLLER_DELIVERY"`
		Class        json.RawMessage      `json:"controller_delivery"`
		*Envelope
	}{Envelope: &item}
	err := json.Unmarshal(data, &wire)
	item.ReadControllerDelivery(wire.Class)
	return item, errors.Join(err, item.ValidateDispatchDeliveryClass())
}
