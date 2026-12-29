package rolelease

import (
	"errors"
	"time"
)

// AnsweredKey is where Answered stands, beside the answers to the suspend marks.
const AnsweredKey = "answered"

// Answered notes that a pass has seen every suspend mark, and that each one that stood had its answer in the store
// of the links with this identity, as it was after the restore at RestoredAt, zero for none. Only under such a note
// does a missing answer say that no mark stood. A store that was lost takes the note with it, and a note that names
// another store or another restore says nothing.
type Answered struct {
	Store      string
	RestoredAt time.Time
}

// Is says that both notes name one store after one restore.
func (a Answered) Is(b Answered) bool {
	return a.Store == b.Store && orZero(millis(a.RestoredAt)) == orZero(millis(b.RestoredAt))
}

type answeredWire struct {
	V          int    `json:"v"`
	Store      string `json:"store"`
	RestoredAt *int64 `json:"restored_at"`
}

func (a Answered) check() error {
	if a.Store == "" {
		return errors.New("it names no store")
	}
	return checkTimes(a.RestoredAt)
}

// EncodeAnswered is the stored text of a.
func EncodeAnswered(a Answered) ([]byte, error) {
	return encodeRecord("the note of the answers", a.check(), answeredWire{V: recordVersion, Store: a.Store, RestoredAt: millis(a.RestoredAt)})
}

// DecodeAnswered reads the note that stands at AnsweredKey.
func DecodeAnswered(raw []byte) (Answered, error) {
	return decodeRecord("the note of the answers", raw, func(wire answeredWire) Answered {
		return Answered{Store: wire.Store, RestoredAt: instant(wire.RestoredAt)}
	}, EncodeAnswered)
}
