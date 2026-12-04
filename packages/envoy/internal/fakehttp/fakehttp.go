// Package fakehttp holds what the Go fakes of Dispatch's browser harness (cipherfake,
// listenerfake, githubtest's Fake and embedtest's BedrockServer) read the same way: a control body
// decoded strictly, a product route's body read for what it holds, a path segment's
// percent-encoding, and a list answered as a JSON array. Each fake writes its own answer around
// them.
package fakehttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
)

// DecodeOne decodes body, which must hold one JSON value and nothing after it, into into with
// unknown members refused. The error names what did not decode, an unknown member by its name,
// and is "the body holds more than one JSON value" for a body with anything after its value.
// encoding/json matches a member's name to a field's without regard to case, so a member that
// differs from a known one in case alone is read as that one.
func DecodeOne(body []byte, into any) error {
	return DecodeOneWith(body, func(decoder *json.Decoder) error { return decoder.Decode(into) })
}

// DecodeOneWith is DecodeOne for a value its caller reads token by token: read reads body's one
// JSON value from decoder, which refuses unknown members in every value read with its Decode, and
// answers what did not decode.
func DecodeOneWith(body []byte, read func(decoder *json.Decoder) error) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := read(decoder); err != nil {
		return err
	}
	if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
		return errors.New("the body holds more than one JSON value")
	}
	return nil
}

// ReadProductBody reads body, a product route's JSON, into into for what it holds: a route
// Dispatch calls takes the members it reads and ignores the rest, and a body that is not JSON
// leaves into as it was, so no product route refuses a body.
func ReadProductBody(body []byte, into any) {
	_ = json.Unmarshal(body, into)
}

// OrEmpty is values, or an empty list for none, so every list a fake answers is a JSON array and
// never null.
func OrEmpty[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// Unescape is a path segment with its percent-encoding read (url.PathUnescape), or the segment as
// sent when it does not decode.
func Unescape(segment string) string {
	if decoded, err := url.PathUnescape(segment); err == nil {
		return decoded
	}
	return segment
}
