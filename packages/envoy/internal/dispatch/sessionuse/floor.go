package sessionuse

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Floor contains the broker prefix and every exact outstanding identity observed at the hub.
type Floor struct {
	Broker      int64
	Outstanding []store.SessionUseOutstanding
}

type floorWire struct {
	Broker      string      `json:"broker"`
	Outstanding [][2]string `json:"outstanding"`
}

// MarshalJSON orders outstanding identities by number without changing the caller's slice.
func (f Floor) MarshalJSON() ([]byte, error) {
	entries, err := f.canonicalOutstanding()
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, 50+70*len(entries))
	body = append(body, `{"broker":"`...)
	body = strconv.AppendInt(body, f.Broker, 10)
	body = append(body, `","outstanding":[`...)
	var digest [32]byte
	for i, entry := range entries {
		if i != 0 {
			body = append(body, ',')
		}
		if _, err := hex.Decode(digest[:], []byte(entry.SessionSHA256)); err != nil {
			return nil, err
		}
		body = append(body, `["`...)
		body = strconv.AppendInt(body, entry.Number, 10)
		body = append(body, `","`...)
		body = base64.RawURLEncoding.AppendEncode(body, digest[:])
		body = append(body, `"]`...)
	}
	body = append(body, ']', '}')
	return body, nil
}

// ParseFloor requires every field and rejects ambiguous, malformed or oversized evidence.
func ParseFloor(body []byte) (Floor, error) {
	var wire floorWire
	if err := json.Unmarshal(body, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Floor{}, fmt.Errorf("read the session-use floor: %w", err)
	}
	if wire.Outstanding == nil {
		return Floor{}, errors.New("the session-use floor requires a non-null outstanding array")
	}
	if len(wire.Outstanding) > store.MaxSessionUseOutstanding {
		return Floor{}, store.ErrSessionUseOutstandingFull
	}
	broker, err := parseFloorNumber(wire.Broker)
	if err != nil {
		return Floor{}, fmt.Errorf("read the session-use broker number: %w", err)
	}
	floor := Floor{
		Broker:      broker,
		Outstanding: make([]store.SessionUseOutstanding, len(wire.Outstanding)),
	}
	strictEncoding := base64.RawURLEncoding.Strict()
	var digest [32]byte
	var encoded [43]byte
	var hexadecimal [64]byte
	for i, entry := range wire.Outstanding {
		number, err := parseFloorNumber(entry[0])
		if err != nil {
			return Floor{}, fmt.Errorf("read session-use outstanding entry %d: %w", i, err)
		}
		if len(entry[1]) != len(encoded) {
			return Floor{}, fmt.Errorf("session-use outstanding entry %d requires a 43-character raw URL-base64 digest", i)
		}
		size, err := strictEncoding.Decode(digest[:], []byte(entry[1]))
		if err != nil || size != len(digest) {
			return Floor{}, fmt.Errorf("session-use outstanding entry %d requires a 32-byte raw URL-base64 digest", i)
		}
		base64.RawURLEncoding.Encode(encoded[:], digest[:])
		if string(encoded[:]) != entry[1] {
			return Floor{}, fmt.Errorf("session-use outstanding entry %d has a noncanonical raw URL-base64 digest", i)
		}
		hex.Encode(hexadecimal[:], digest[:])
		floor.Outstanding[i] = store.SessionUseOutstanding{Number: number, SessionSHA256: string(hexadecimal[:])}
	}
	slices.SortFunc(floor.Outstanding, compareFloorOutstanding)
	if _, err := floor.canonicalOutstanding(); err != nil {
		return Floor{}, err
	}
	return floor, nil
}

// Merge unions exact identities and takes the larger broker prefix without removing any entry.
// Only the service may remove an identity after durable proof of broker retention or replicated closure.
func (f Floor) Merge(other Floor) (Floor, error) {
	left, err := f.canonicalOutstanding()
	if err != nil {
		return Floor{}, err
	}
	right, err := other.canonicalOutstanding()
	if err != nil {
		return Floor{}, err
	}
	merged := Floor{
		Broker:      max(f.Broker, other.Broker),
		Outstanding: make([]store.SessionUseOutstanding, 0, min(len(left)+len(right), store.MaxSessionUseOutstanding)),
	}
	for i, j := 0, 0; i < len(left) || j < len(right); {
		var entry store.SessionUseOutstanding
		switch {
		case j == len(right) || i < len(left) && left[i].Number < right[j].Number:
			entry = left[i]
			i++
		case i == len(left) || right[j].Number < left[i].Number:
			entry = right[j]
			j++
		default:
			if left[i].SessionSHA256 != right[j].SessionSHA256 {
				return Floor{}, fmt.Errorf("session-use outstanding number %d: %w", left[i].Number, store.ErrBrokerUseConflict)
			}
			entry = left[i]
			i++
			j++
		}
		if len(merged.Outstanding) == store.MaxSessionUseOutstanding {
			return Floor{}, store.ErrSessionUseOutstandingFull
		}
		merged.Outstanding = append(merged.Outstanding, entry)
	}
	return merged, nil
}

func parseFloorNumber(value string) (int64, error) {
	if value == "" || len(value) > 19 || len(value) > 1 && value[0] == '0' {
		return 0, errors.New("the number must be a canonical nonnegative signed-int64 decimal string")
	}
	for i := range value {
		if value[i] < '0' || value[i] > '9' {
			return 0, errors.New("the number must be a canonical nonnegative signed-int64 decimal string")
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, errors.New("the number must be a canonical nonnegative signed-int64 decimal string")
	}
	return number, nil
}

func compareFloorOutstanding(left, right store.SessionUseOutstanding) int {
	return cmp.Compare(left.Number, right.Number)
}

func (f Floor) canonicalOutstanding() ([]store.SessionUseOutstanding, error) {
	if f.Broker < 0 {
		return nil, errors.New("the session-use broker number must not be negative")
	}
	if len(f.Outstanding) > store.MaxSessionUseOutstanding {
		return nil, store.ErrSessionUseOutstandingFull
	}
	ordered := true
	for i, entry := range f.Outstanding {
		if entry.Number <= 0 {
			return nil, errors.New("a session-use outstanding number must be positive")
		}
		if !validFloorHash(entry.SessionSHA256) {
			return nil, errors.New("a session-use session_sha256 must contain 64 lowercase hexadecimal characters")
		}
		if i != 0 && f.Outstanding[i-1].Number > entry.Number {
			ordered = false
		}
	}
	entries := f.Outstanding
	if !ordered {
		entries = slices.Clone(entries)
		slices.SortFunc(entries, compareFloorOutstanding)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Number != entries[i].Number {
			continue
		}
		if entries[i-1].SessionSHA256 != entries[i].SessionSHA256 {
			return nil, fmt.Errorf("session-use outstanding number %d: %w", entries[i].Number, store.ErrBrokerUseConflict)
		}
		return nil, fmt.Errorf("session-use outstanding number %d occurs more than once", entries[i].Number)
	}
	return entries, nil
}

func validFloorHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range value {
		if value[i] < '0' || value[i] > '9' {
			if value[i] < 'a' || value[i] > 'f' {
				return false
			}
		}
	}
	return true
}
