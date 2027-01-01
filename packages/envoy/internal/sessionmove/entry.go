package sessionmove

import (
	"errors"
	"regexp"
	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Entry is a session's record as the store holds it. Damage is why Record cannot be read.
type Entry struct {
	Revision uint64
	Record   native.Transfer
	Damage   error

	later, namesChange, noSide bool
}

var (
	versionField = regexp.MustCompile(`(?i)"v"\s*:\s*"?(\d+)`)
	changeField  = regexp.MustCompile(`(?i)"change"\s*:`)
	stateField   = regexp.MustCompile(`(?i)"state"\s*:\s*("[^"]*"?|[^\s,}]*)`)
)

var (
	errOtherSession = errors.New("the record names another session")
	errLaterVersion = errors.New("the record holds a part of a way back, which this command does not act on")
)

// ReadEntry is the entry of raw, which stands at revision under the key of sessionID.
func ReadEntry(sessionID string, raw []byte, revision uint64) Entry {
	e := Entry{Revision: revision}
	e.Record, e.Damage = native.DecodeTransfer(raw)
	if e.Damage == nil && e.Record.SessionID != sessionID {
		e.Record, e.Damage = native.Transfer{}, errOtherSession
	}
	if e.Damage == nil && e.Record.Version() != native.TransferVersion {
		e.Record, e.Damage = native.Transfer{}, errLaterVersion
	}
	if e.Damage == nil {
		return e
	}
	e.later = errors.Is(e.Damage, errLaterVersion) || slices.ContainsFunc(versionField.FindAllSubmatch(raw, -1), func(found [][]byte) bool {
		version, err := strconv.ParseUint(string(found[1]), 10, 64)
		return err != nil || version > native.TransferVersion
	})
	e.namesChange = changeField.Match(raw)
	e.noSide = slices.ContainsFunc(stateField.FindAllSubmatch(raw, -1), func(found [][]byte) bool {
		state := string(found[1])
		return state != strconv.Quote(string(native.TransferOpen)) && state != strconv.Quote(string(native.TransferClosed))
	})
	return e
}

func (e Entry) unread() Reason {
	if e.later {
		return laterRecord
	}
	return damagedRecord
}

func (e Entry) side() native.Side {
	if e.Record.Change == nil {
		return native.SideLegacy
	}
	return e.Record.Change.Side
}
