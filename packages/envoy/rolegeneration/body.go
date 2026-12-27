package rolegeneration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"unicode/utf8"
)

// MaxGeneration is the highest generation the object may hold, 2^53-1: the largest integer that a
// JSON reader keeping numbers as IEEE 754 doubles, as TypeScript does, reads exactly, so every
// reader of the body sees the same generation.
const MaxGeneration int64 = 1<<53 - 1

// State says whether the role service serves the body's generation yet.
type State string

const (
	// Moving is the state an advance writes: a recovery started the generation, and the role
	// service has not finished its move to it, so no replica serves it yet.
	Moving State = "moving"
	// Serving is the state the role service writes once its move to the generation is done.
	Serving State = "serving"
)

// Body is the object's JSON body. Generation is the holder generation, 1 to MaxGeneration.
// RecoveryID names the recovery that wrote the generation, which makes an advance idempotent.
// From is the generation a move copied from, nil while no move set it and 0 when the move had no
// source. Stamp is the stamp the role service wrote when its move ended, nil until then.
type Body struct {
	Generation int64
	RecoveryID string
	State      State
	From       *int64
	Stamp      *string
}

// wire is Body as it is stored: the five fields in their stored order, nil pointers as null.
type wire struct {
	Generation int64   `json:"generation"`
	RecoveryID string  `json:"recovery_id"`
	State      State   `json:"state"`
	From       *int64  `json:"from"`
	Stamp      *string `json:"stamp"`
}

// The body's keys.
const (
	keyGeneration = "generation"
	keyRecoveryID = "recovery_id"
	keyState      = "state"
	keyFrom       = "from"
	keyStamp      = "stamp"
)

// bodyKeys is every key of a body, each exactly once.
var bodyKeys = [...]string{keyGeneration, keyRecoveryID, keyState, keyFrom, keyStamp}

// Decode reads a stored body strictly, refusing with an error that wraps ErrUnreadable anything
// but valid UTF-8 of at most MaxBodyBytes holding one JSON object with exactly the five keys, each
// once, then nothing but whitespace: generation an integer literal (digits alone, no sign,
// fraction or exponent) from 1 to MaxGeneration, recovery_id a non-empty string, state "moving" or
// "serving", from null or an integer literal from 0 to MaxGeneration, and stamp null or a string.
// It reads token by token, keeping each value raw, so it sees a key given twice, which
// encoding/json's Unmarshal would let the last one win.
func Decode(raw []byte) (Body, error) {
	if len(raw) > MaxBodyBytes {
		return Body{}, unreadable("the body is over %d bytes", MaxBodyBytes)
	}
	if !utf8.Valid(raw) {
		return Body{}, unreadable("the body is not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	open, err := dec.Token()
	if err != nil {
		return Body{}, unreadable("the body is not JSON: %v", err)
	}
	if open != json.Delim('{') {
		return Body{}, unreadable("the body is not a JSON object")
	}
	values := make(map[string]json.RawMessage, len(bodyKeys))
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return Body{}, unreadable("the body is not JSON: %v", err)
		}
		key, ok := token.(string)
		if !ok {
			return Body{}, unreadable("the body is not JSON: a key is %v", token)
		}
		if _, seen := values[key]; seen {
			return Body{}, unreadable("the body gives %q twice", key)
		}
		if !slices.Contains(bodyKeys[:], key) {
			return Body{}, unreadable("the body holds the unknown key %q", key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return Body{}, unreadable("the body is not JSON: %v", err)
		}
		values[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return Body{}, unreadable("the body is not JSON: %v", err)
	}
	if token, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return Body{}, unreadable("the body holds more than one JSON object: %v", err)
		}
		return Body{}, unreadable("the body holds more than one JSON object: %v follows it", token)
	}
	for _, key := range bodyKeys {
		if _, ok := values[key]; !ok {
			return Body{}, unreadable("the body has no %q", key)
		}
	}

	var b Body
	if b.Generation, err = decodeInteger(values[keyGeneration], 1); err != nil {
		return Body{}, unreadable("its generation %s", err)
	}
	if b.RecoveryID, err = decodeString(values[keyRecoveryID]); err != nil {
		return Body{}, unreadable("its recovery_id %s", err)
	}
	if b.RecoveryID == "" {
		return Body{}, unreadable("its recovery_id is empty")
	}
	state, err := decodeString(values[keyState])
	if err != nil {
		return Body{}, unreadable("its state %s", err)
	}
	if b.State = State(state); !b.State.valid() {
		return Body{}, unreadable("its state is %q, neither %q nor %q", state, Moving, Serving)
	}
	if !isNull(values[keyFrom]) {
		from, err := decodeInteger(values[keyFrom], 0)
		if err != nil {
			return Body{}, unreadable("its from %s", err)
		}
		b.From = &from
	}
	if !isNull(values[keyStamp]) {
		stamp, err := decodeString(values[keyStamp])
		if err != nil {
			return Body{}, unreadable("its stamp %s", err)
		}
		b.Stamp = &stamp
	}
	return b, nil
}

// Encode writes the body as compact JSON with its five keys in the order generation,
// recovery_id, state, from, stamp, a nil From or Stamp as null. It refuses, wrapping
// ErrWriteRefused, a body that Decode would refuse, so nothing it writes is a body a reader refuses.
func (b Body) Encode() ([]byte, error) {
	if err := b.check(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(wire(b))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBodyBytes {
		return nil, fmt.Errorf("%w: its encoding is %d bytes, over the %d-byte limit", ErrWriteRefused, len(raw), MaxBodyBytes)
	}
	return raw, nil
}

// check refuses a body whose fields Decode would refuse. A string must be valid UTF-8, since
// encoding/json writes each invalid byte as U+FFFD and the stored body would hold another string.
func (b Body) check() error {
	if b.Generation < 1 || b.Generation > MaxGeneration {
		return fmt.Errorf("%w: its generation %d is not from 1 to %d", ErrWriteRefused, b.Generation, MaxGeneration)
	}
	if b.RecoveryID == "" {
		return fmt.Errorf("%w: its recovery_id is empty", ErrWriteRefused)
	}
	if !utf8.ValidString(b.RecoveryID) {
		return fmt.Errorf("%w: its recovery_id is not UTF-8", ErrWriteRefused)
	}
	if !b.State.valid() {
		return fmt.Errorf("%w: its state is %q, neither %q nor %q", ErrWriteRefused, b.State, Moving, Serving)
	}
	if b.From != nil && (*b.From < 0 || *b.From > MaxGeneration) {
		return fmt.Errorf("%w: its from %d is not from 0 to %d", ErrWriteRefused, *b.From, MaxGeneration)
	}
	if b.Stamp != nil && !utf8.ValidString(*b.Stamp) {
		return fmt.Errorf("%w: its stamp is not UTF-8", ErrWriteRefused)
	}
	return nil
}

func (s State) valid() bool { return s == Moving || s == Serving }

func isNull(value json.RawMessage) bool { return string(value) == "null" }

// decodeInteger reads value as an integer literal of digits alone from least to MaxGeneration,
// answering why it is not one. A JSON integer has no leading zero, which the decoder refuses before
// this sees the value.
func decodeInteger(value json.RawMessage, least int64) (int64, error) {
	if len(value) == 0 {
		return 0, errors.New("is empty")
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("is %s, not an integer of digits alone", value)
		}
	}
	n, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil || n < least || n > MaxGeneration {
		return 0, fmt.Errorf("is %s, not from %d to %d", value, least, MaxGeneration)
	}
	return n, nil
}

// decodeString reads value as a JSON string, answering why it is not one.
func decodeString(value json.RawMessage) (string, error) {
	if len(value) == 0 || value[0] != '"' {
		return "", fmt.Errorf("is %s, not a string", value)
	}
	var s string
	if err := json.Unmarshal(value, &s); err != nil {
		return "", fmt.Errorf("is %s, not a string: %v", value, err)
	}
	return s, nil
}

// unreadable is a refusal of a body, wrapping ErrUnreadable.
func unreadable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnreadable, fmt.Sprintf(format, args...))
}
