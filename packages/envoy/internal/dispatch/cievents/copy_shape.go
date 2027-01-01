package cievents

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubbody"
)

// decodeCopy reads a CI copy's payload into shape, its kind's githubbody shape, the fields the
// listener keeps of the delivery (githubbody.ProjectCICopy). A payload that names body_omitted is a
// marker (contracts.GithubCIMarker), which is not decoded as the shape. A payload that is not a
// JSON object is an error.
func decodeCopy(payload string, shape any) (marker bool, err error) {
	var named struct {
		BodyOmitted json.RawMessage `json:"body_omitted"`
	}
	if err := githubbody.UnmarshalCI([]byte(payload), &named); err != nil {
		return false, fmt.Errorf("decode the payload: %w", err)
	}
	if named.BodyOmitted != nil {
		return true, nil
	}
	if err := githubbody.UnmarshalCI([]byte(payload), shape); err != nil {
		return false, fmt.Errorf("decode the payload: %w", err)
	}
	return false, nil
}

func memberError(key string, err error) error {
	return fmt.Errorf("member %s: %w", key, err)
}

// valueOf is m's value, and nil where m is absent, null or not a T.
func valueOf[T any](m githubbody.Member[T]) *T {
	if !m.Set || m.Null || m.Err != nil {
		return nil
	}
	return &m.Value
}

// readText reads m, the member key, into into: an absent member keeps it, null empties it, and a
// string is stored without its U+0000 bytes (clean). A member that is no string is an error, and
// keeps it.
func readText[S ~string](key string, m githubbody.Member[S], into *string) error {
	switch {
	case !m.Set:
	case m.Err != nil:
		return memberError(key, m.Err)
	case m.Null:
		*into = ""
	default:
		*into = clean(string(m.Value))
	}
	return nil
}

// readNumber reads m as readText does a string: null is 0.
func readNumber(key string, m githubbody.Member[int64], into *int64) error {
	switch {
	case !m.Set:
	case m.Err != nil:
		return memberError(key, m.Err)
	case m.Null:
		*into = 0
	default:
		*into = m.Value
	}
	return nil
}

// readTime reads m as readText does a string: null is nil, and a time is stored in UTC.
func readTime(key string, m githubbody.Member[time.Time], into **time.Time) error {
	switch {
	case !m.Set:
	case m.Err != nil:
		return memberError(key, m.Err)
	case m.Null:
		*into = nil
	default:
		t := m.Value.UTC()
		*into = &t
	}
	return nil
}
