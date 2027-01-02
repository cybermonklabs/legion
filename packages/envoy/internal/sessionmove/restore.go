package sessionmove

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Restore asks for the path To after a restore of the sign-in service, whatever it has stored. With a TransferID the
// path is recorded as the change of that id with the number Place.
type Restore struct {
	To         native.Side
	TransferID string
	Place      uint64
}

type choiceBy int

const (
	byNobody choiceBy = iota
	bySignIn
	byLog
	byRecord
	byList
	byOperator
)

type pathChoice struct {
	by  choiceBy
	ask *Restore
}

func choosePath(sessionID string, path Path, entry Entry, last *ListEntry, oldPathEnded bool) pathChoice {
	stored := path.newest()
	if stored != nil && stored.Side != native.SideNative && stored.Side != native.SideLegacy {
		stored = nil
	}
	named, by := recordedChange(entry), byRecord
	if inLog := loggedChange(sessionID, last); placeOf(inLog) > placeOf(named) {
		named, by = inLog, byLog
	}
	isStored := stored != nil && stored.Place >= placeOf(named)
	if isStored && named == nil && path.Path == PathUnknown {
		named = stored
	}
	switch {
	case oldPathEnded && named != nil && named.Side == native.SideLegacy && (stored == nil || stored.Place <= named.Place):
		return pathChoice{by: byOperator}
	case isStored && path.Path == PathUnknown:
		return pathChoice{bySignIn, restoreOf(stored)}
	case isStored:
		return pathChoice{by: bySignIn}
	case named != nil:
		return pathChoice{by, restoreOf(named)}
	case last != nil:
		return pathChoice{byList, &Restore{To: native.SideNative}}
	}
	return pathChoice{by: byNobody}
}

func restoreOf(change *Change) *Restore {
	return &Restore{To: change.Side, TransferID: change.TransferID, Place: change.Place}
}

func placeOf(change *Change) uint64 {
	if change == nil {
		return 0
	}
	return change.Place
}

func recordedChange(entry Entry) *Change {
	change := entry.Record.Change
	if change == nil {
		return nil
	}
	return &Change{TransferID: change.TransferID, Place: change.Place, Side: change.Side}
}

func loggedChange(sessionID string, last *ListEntry) *Change {
	if last == nil {
		return nil
	}
	change := &Change{Place: last.stay(), Side: native.SideNative}
	if last.Kind() == listentry.MoveEnd {
		change.Place, change.Side = *last.List.LeftBy, native.SideLegacy
	}
	if change.Place == 0 {
		return nil
	}
	change.TransferID = changeOfLog(sessionID, change.Place, change.Side)
	return change
}

func changeOfLog(sessionID string, place uint64, to native.Side) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "envoy change from the log\n%s\n%d\n%s", sessionID, place, to))
	return hex.EncodeToString(sum[:16])
}
