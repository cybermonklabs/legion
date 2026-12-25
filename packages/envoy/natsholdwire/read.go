// Package natsholdwire keeps the broker's stored row distinct from its transaction's effective
// phase: an effective projection must never replace fields covered by the operator's signature.
package natsholdwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/strictjson"
)

// SnapshotHeader requests and acknowledges verified hold-row snapshot semantics.
const SnapshotHeader = "X-Envoy-Hold-Snapshot"

// SnapshotVersion is the supported verified-snapshot protocol version.
const SnapshotVersion = "1"

// Row is the stored row, also used by write and conflict answers without read metadata.
type Row struct {
	Gen       int64  `json:"gen"`
	Phase     string `json:"phase"`
	HoldID    string `json:"hold_id"`
	Reason    string `json:"reason"`
	UpdatedAt string `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
	SignedAt  string `json:"signed_at"`
	Sig       string `json:"sig"`
}

// Effective is separate from Row because its projection is not a stored signed field.
type Effective struct {
	Phase  string `json:"effective_phase"`
	Reason string `json:"effective_reason"`
	At     string `json:"effective_at"`
}

// Read pairs the stored signed fields and effective projection with one database transaction.
type Read struct {
	Row
	Now string `json:"now"`
	Effective
}

// NoRow distinguishes an absent hold from an old broker that cannot report its hold-read switch.
type NoRow struct {
	Error    string `json:"error"`
	Message  string `json:"message"`
	HoldRead *bool  `json:"hold_read"`
	AnswerID string `json:"answer_id,omitempty"`
}

var (
	readFields        = fieldsOf(Read{})
	effectiveFields   = fieldsOf(Effective{})
	storedFields      = slices.DeleteFunc(slices.Clone(readFields), func(name string) bool { return slices.Contains(effectiveFields, name) })
	noRowFields       = fieldsOf(NoRow{})
	noRowAnswerFields = fieldsOf(NoRow{AnswerID: "present"})
)

func fieldsOf(value any) []string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		panic(err)
	}
	return slices.Sorted(maps.Keys(members))
}

// DecodeRead reads a GET /v1/nats-hold answer: each field Read encodes, once, none null and no
// other, except that Effective's fields are all present or all absent; effective reports which.
func DecodeRead(raw []byte) (read Read, effective bool, err error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return Read{}, false, errors.New("the hold read answer is not a JSON object")
	}
	present := 0
	for _, name := range effectiveFields {
		if _, ok := members[name]; ok {
			present++
		}
	}
	fields := storedFields
	switch present {
	case 0:
	case len(effectiveFields):
		fields = readFields
	default:
		return Read{}, false, errors.New("the hold read answer has only part of its effective fields")
	}
	if err := strictjson.Decode(raw, &read, fields); err != nil {
		return Read{}, false, fmt.Errorf("the hold read answer is not natsholdwire.Read: %w", err)
	}
	return read, present > 0, nil
}

// DecodeNoRow reads the required no-row fields and optional production answer_id, once and non-null.
func DecodeNoRow(raw []byte) (NoRow, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return NoRow{}, errors.New("the no-row answer is not a JSON object")
	}
	fields := noRowFields
	_, hasID := members["answer_id"]
	if hasID {
		fields = noRowAnswerFields
	}
	var answer NoRow
	if err := strictjson.Decode(raw, &answer, fields); err != nil {
		return NoRow{}, fmt.Errorf("the no-row answer is not natsholdwire.NoRow: %w", err)
	}
	if hasID {
		if len(answer.AnswerID) != 32 {
			return NoRow{}, errors.New("the no-row answer_id is not 32 lowercase hexadecimal characters")
		}
		for _, c := range answer.AnswerID {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return NoRow{}, errors.New("the no-row answer_id is not 32 lowercase hexadecimal characters")
			}
		}
	}
	return answer, nil
}
