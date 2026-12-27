package rolelease

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

// MaxCounter is the largest position, sequence or other counter that a record holds, 2^53−1, so that
// every reader, the TypeScript ones included, reads it exactly. A generation has MaxGeneration, and the
// count of a lease the range of its generation.
const MaxCounter uint64 = 1<<53 - 1

// Kind names the form of a key, and of the value stored under it.
type Kind string

// ErrMalformed marks a key or a value that its kind's strict codec refuses. A malformed value
// never reads as absent, vacant, epoch 0 or frontier 0.
var ErrMalformed = errors.New("rolelease: malformed record")

// DecodeError is a strict codec's refusal: the kind it decoded, the key, and why. The role service
// reads Kind to name the affected kind in its errors, logs and counters.
type DecodeError struct {
	Kind Kind
	Key  string
	Err  error
}

func (e *DecodeError) Error() string {
	if e.Key == "" {
		return fmt.Sprintf("rolelease: a %s value is malformed: %v", e.Kind, e.Err)
	}
	return fmt.Sprintf("rolelease: the %s value at %q is malformed: %v", e.Kind, e.Key, e.Err)
}

func (e *DecodeError) Unwrap() []error { return []error{ErrMalformed, e.Err} }

func malformed(kind Kind, key string, format string, args ...any) error {
	return &DecodeError{Kind: kind, Key: key, Err: fmt.Errorf(format, args...)}
}

func decodeStrict(kind Kind, key string, data []byte, v any) error {
	if !utf8.Valid(data) {
		return malformed(kind, key, "the value is not UTF-8")
	}
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	if err := json.UnmarshalDecode(dec, v, json.RejectUnknownMembers(true)); err != nil {
		if errors.Is(err, io.EOF) {
			return malformed(kind, key, "the value holds no JSON")
		}
		return malformed(kind, key, "%w", err)
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return malformed(kind, key, "text follows the JSON value")
	}
	if place, err := firstNull(data); err != nil {
		return malformed(kind, key, "%w", err)
	} else if place != nil {
		return malformed(kind, key, "the member at %q is null", *place)
	}
	return nil
}

func firstNull(data []byte) (*string, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.ReadToken()
		switch {
		case errors.Is(err, io.EOF):
			return nil, nil
		case err != nil:
			return nil, err
		case token.Kind() == 'n':
			place := string(dec.StackPointer())
			return &place, nil
		}
	}
}

func encodeCanonical(v any) ([]byte, error) {
	return json.Marshal(v, json.Deterministic(true))
}

func checkCounter(kind Kind, key, member string, value uint64) error {
	if value > MaxCounter {
		return malformed(kind, key, "member %q is %d, above 2^53-1", member, value)
	}
	return nil
}

// The kinds of key, one for each form that a lease-bucket key, a succession-bucket key or a
// stored message takes.
const (
	KindLease                Kind = "lease"
	KindAdmission            Kind = "adm"
	KindIndex                Kind = "seq"
	KindStamp                Kind = "stamp"
	KindComplete             Kind = "complete"
	KindForward              Kind = "fwd"
	KindRebuilt              Kind = "dropped.rebuilt"
	KindImportGroup          Kind = "kimp"
	KindImportCoverage       Kind = "kcov"
	KindMoveDecision         Kind = "kdec"
	KindControlHead          Kind = "ctl"
	KindControlOperation     Kind = "ctl.operation"
	KindAccountsMoved        Kind = "accounts.moved"
	KindMarkerCheckpoint     Kind = "markers"
	KindOtherOwner           Kind = "other-owner"
	KindSuccessionLink       Kind = "succession.link"
	KindSuccessionCheckpoint Kind = "succession.checkpoint"
	KindStoredRoleWrapper    Kind = "stored-role-wrapper"
	KindFenceBinding         Kind = "fence.binding"
	KindRoleTurn             Kind = "fence.turn"
)

func generationToken(generation uint64) string { return strconv.FormatUint(generation, 10) }

func parseGenerationToken(kind Kind, key, token string) (uint64, error) {
	if token == "" || token[0] == '0' {
		return 0, malformed(kind, key, "%q is no generation", token)
	}
	generation, err := strconv.ParseUint(token, 10, 64)
	if err != nil || generation > MaxGeneration {
		return 0, malformed(kind, key, "%q is no generation from 1 to 2^26-1", token)
	}
	return generation, nil
}

func isLowerHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
