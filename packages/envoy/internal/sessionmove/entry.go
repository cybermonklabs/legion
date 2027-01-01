package sessionmove

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Entry is a session's record as the store holds it. Damage is why Record cannot be read.
type Entry struct {
	Revision uint64
	Record   native.Transfer
	Damage   error

	later, isBack, namesChange, noSide bool
}

var (
	versionField = regexp.MustCompile(`(?i)"v"\s*:\s*"?(\d+)`)
	changeField  = regexp.MustCompile(`(?i)"change"\s*:`)
	stateField   = regexp.MustCompile(`(?i)"state"\s*:\s*("[^"]*"?|[^\s,}]*)`)
)

var (
	errOtherSession = errors.New("the record names another session")
	errLaterVersion = errors.New("the record holds a part of a way back, which a move to native does not act on")
)

// ReadEntry is the entry of raw, which stands at revision under the key of sessionID.
func ReadEntry(sessionID string, raw []byte, revision uint64) Entry {
	e := Entry{Revision: revision}
	e.Record, e.Damage = native.DecodeTransfer(raw)
	if e.Damage == nil && e.Record.SessionID != sessionID {
		e.Record, e.Damage = native.Transfer{}, errOtherSession
	}
	if e.Damage == nil {
		e.isBack = e.Record.Version() == native.TransferBackVersion
		return e
	}
	for _, found := range versionField.FindAllSubmatch(raw, -1) {
		version, err := strconv.ParseUint(string(found[1]), 10, 64)
		e.later = e.later || err != nil || version > native.TransferBackVersion
		e.isBack = e.isBack || version == native.TransferBackVersion
	}
	e.namesChange = changeField.Match(raw)
	e.noSide = slices.ContainsFunc(stateField.FindAllSubmatch(raw, -1), func(found [][]byte) bool {
		state := string(found[1])
		return state != strconv.Quote(string(native.TransferOpen)) && state != strconv.Quote(string(native.TransferClosed))
	})
	return e
}

func (e Entry) forMoveTo(side native.Side) Entry {
	if e.isBack && side != native.SideLegacy {
		e.Record, e.Damage, e.later = native.Transfer{}, cmp.Or(e.Damage, errLaterVersion), true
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
