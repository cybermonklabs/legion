package sessionmove

import (
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Entry is a session's record as the store holds it. Damage is why Record cannot be read.
type Entry struct {
	Revision uint64
	Record   native.Transfer
	Damage   error

	later, namesChange bool
}

var errOtherSession = errors.New("the record names another session")

// ReadEntry is the entry of raw, which stands at revision under the key of sessionID.
func ReadEntry(sessionID string, raw []byte, revision uint64) Entry {
	e := Entry{Revision: revision}
	e.Record, e.Damage = native.DecodeTransfer(raw)
	if e.Damage == nil && e.Record.SessionID != sessionID {
		e.Record, e.Damage = native.Transfer{}, errOtherSession
	}
	if e.Damage == nil {
		return e
	}
	var fields struct {
		V      json.Number     `json:"v"`
		Change json.RawMessage `json:"change"`
	}
	if json.Unmarshal(raw, &fields) == nil {
		version, err := fields.V.Int64()
		e.later = err == nil && version > native.TransferVersion
		e.namesChange = fields.Change != nil
	}
	return e
}

func (e Entry) side() native.Side {
	if e.Record.Change == nil {
		return native.SideLegacy
	}
	return e.Record.Change.Side
}
