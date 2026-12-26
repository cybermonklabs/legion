package listenerwire

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// CatchupBudgetRecordVersion is the stored sender-budget format version.
const CatchupBudgetRecordVersion = 1

// CatchupBudgetRecordMaxBytes bounds an encoded sender-budget record.
const CatchupBudgetRecordMaxBytes = 50

// CatchupBudgetRecord holds a sender's balance and the microsecond time it is refilled to.
// Readers refuse unknown fields and versions rather than refill an unreadable budget.
type CatchupBudgetRecord struct {
	Balance        uint64 `json:"b"`
	RefilledMicros uint64 `json:"t"`
}

// CatchupWireType names the imported catch-up wire shapes.
type CatchupWireType interface {
	CatchupBudgetRecord
}

// DecodeCatchup reads a strict, bounded catch-up value from JSON.
func DecodeCatchup[T CatchupWireType](raw []byte) (T, error) {
	var zero T
	refuse := func(format string, args ...any) (T, error) {
		return zero, fmt.Errorf("listenerwire: a catch-up value is refused: CatchupBudgetRecord: "+format, args...)
	}
	if len(raw) > CatchupBudgetRecordMaxBytes {
		return refuse("an encoding of %d bytes, past %d", len(raw), CatchupBudgetRecordMaxBytes)
	}
	if err := native.CheckJSONText(raw); err != nil {
		return refuse("%v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return refuse("not a JSON object")
	}
	version, ok := native.WholeNumber(fields["v"], native.JSONSequenceMax)
	if !ok || version != CatchupBudgetRecordVersion {
		return refuse("unknown v version %s", fields["v"])
	}
	for key := range fields {
		if key != "v" && key != "b" && key != "t" {
			return refuse("unknown field %s", key)
		}
	}
	balance, ok := native.WholeNumber(fields["b"], native.JSONSequenceMax)
	if !ok {
		return refuse("b is not a whole number from 0 to %d", uint64(native.JSONSequenceMax))
	}
	refilled, ok := native.WholeNumber(fields["t"], native.JSONSequenceMax)
	if !ok {
		return refuse("t is not a whole number from 0 to %d", uint64(native.JSONSequenceMax))
	}
	return T(CatchupBudgetRecord{Balance: balance, RefilledMicros: refilled}), nil
}

// EncodeCatchup writes a validated catch-up value with canonical field order and integer text.
func EncodeCatchup[T CatchupWireType](value T) ([]byte, error) {
	record := CatchupBudgetRecord(value)
	if record.Balance > native.JSONSequenceMax || record.RefilledMicros > native.JSONSequenceMax {
		return nil, fmt.Errorf("listenerwire: a catch-up value is refused: CatchupBudgetRecord: a number is above %d", uint64(native.JSONSequenceMax))
	}
	raw := make([]byte, 0, CatchupBudgetRecordMaxBytes)
	raw = append(raw, `{"v":1,"b":`...)
	raw = strconv.AppendUint(raw, record.Balance, 10)
	raw = append(raw, `,"t":`...)
	raw = strconv.AppendUint(raw, record.RefilledMicros, 10)
	return append(raw, '}'), nil
}
