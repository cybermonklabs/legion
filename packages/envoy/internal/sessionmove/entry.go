package sessionmove

import (
	"errors"
	"regexp"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Entry is a session's record as the store holds it. Damage is why Record cannot be read.
type Entry struct {
	Revision uint64
	Record   native.Transfer
	Damage   error

	later bool
}

var versionField = regexp.MustCompile(`(?i)"v"\s*:\s*"?(\d+)`)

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
	for _, found := range versionField.FindAllSubmatch(raw, -1) {
		version, err := strconv.ParseUint(string(found[1]), 10, 64)
		e.later = e.later || err != nil || version > native.TransferBackVersion
	}
	return e
}

func (e Entry) unread() Reason {
	if e.later {
		return laterRecord
	}
	return damagedRecord
}

func sideOf(record native.Transfer, path string) native.Side {
	switch {
	case record.Change != nil:
		return record.Change.Side
	case record.To == native.SideLegacy && path == string(native.SideNative):
		return native.SideNative
	}
	return native.SideLegacy
}
