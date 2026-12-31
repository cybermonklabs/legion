package model

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
)

type payloadDeclaration struct {
	decode  func([]byte) (any, error)
	accepts func(any) bool
}

var payloadDeclarations = map[string]payloadDeclaration{}

// EventPayload declares the Go payload shared by one event type's writers and readers.
type EventPayload[T any] struct{ kind string }

func declareEventPayload[T any](kind string) EventPayload[T] {
	return declareEventPayloadRead(kind, func(raw []byte) (payload T, err error) {
		err = json.Unmarshal(raw, &payload)
		return payload, err
	})
}

func declareEventPayloadRead[T any](kind string, read func(raw []byte) (T, error)) EventPayload[T] {
	if _, exists := payloadDeclarations[kind]; exists {
		panic("duplicate event payload declaration: " + kind)
	}
	payloadDeclarations[kind] = payloadDeclaration{
		decode: func(raw []byte) (any, error) {
			if data := bytes.TrimSpace(raw); len(data) == 0 || data[0] != '{' {
				return nil, fmt.Errorf("%s payload is not an object", kind)
			}
			payload, err := read(raw)
			if err != nil {
				return nil, err
			}
			return storedEventPayload{raw: json.RawMessage(raw), value: payload}, nil
		},
		accepts: func(payload any) bool { _, ok := payload.(T); return ok },
	}
	return EventPayload[T]{kind: kind}
}

// Type is the event type that the declaration names.
func (declaration EventPayload[T]) Type() string { return declaration.kind }

// New constructs an event of the declared type with its owner's addressing fields.
func (declaration EventPayload[T]) New(owner Event, actor Actor, payload T) Event {
	return Event{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID, ProjectKey: owner.ProjectKey,
		Project: owner.Project, Type: declaration.kind, Actor: actor, Payload: payload}
}

// Payload reads the declared value of a newly written or stored event.
func (declaration EventPayload[T]) Payload(event Event) (T, error) {
	var zero T
	if event.Type != declaration.kind {
		return zero, fmt.Errorf("event %s is not %s", event.Type, declaration.kind)
	}
	value := event.Payload
	if stored, ok := value.(storedEventPayload); ok {
		value = stored.value
	}
	payload, ok := value.(T)
	if !ok {
		return zero, fmt.Errorf("event %s payload is %T, not its declared type", event.Type, value)
	}
	return payload, nil
}

// CheckEventPayload refuses an event of a type with no declared payload, and a payload in any form but
// the declared one.
func CheckEventPayload(kind string, payload any) error {
	declaration, exists := payloadDeclarations[kind]
	if !exists {
		return undeclaredPayload(kind)
	}
	if !declaration.accepts(payload) {
		return fmt.Errorf("%s payload must have its declared Go type, got %T", kind, payload)
	}
	return nil
}

func undeclaredPayload(kind string) error {
	return fmt.Errorf("event type %q has no declared payload", kind)
}

// DeclaresEventPayload reports whether this build declares a payload for the event type. A later build
// can store an event of a type that it does not.
func DeclaresEventPayload(kind string) bool {
	_, exists := payloadDeclarations[kind]
	return exists
}

// DecodeEventPayload decodes a stored payload into the type declared for its event, and keeps the
// stored JSON beside it. An event of a type that this build does not declare, as a later build can store,
// is refused like a payload that does not decode.
func DecodeEventPayload(kind string, raw []byte) (any, error) {
	declaration, exists := payloadDeclarations[kind]
	if !exists {
		return nil, undeclaredPayload(kind)
	}
	return declaration.decode(raw)
}

// DecodedEventPayload is the Go value of an event's payload, whether just written or read back, for a
// reader that serves several event types and switches on the value's type. A payload that did not decode
// is an UndecodedEventPayload.
func DecodedEventPayload(event Event) any {
	if stored, ok := event.Payload.(storedEventPayload); ok {
		return stored.value
	}
	return event.Payload
}

// StoredPayloadString reads a string member by its exact JSON name, including after a decode fails.
func StoredPayloadString(payload any, key string) string {
	var value string
	_ = json.Unmarshal(StoredPayloadMembers(payload)[key], &value)
	return value
}

// StoredPayloadMembers is a payload's JSON object by its exact member names, whichever Go form holds
// the payload, for a reader that withholds and so may not depend on a decode. It is nil for no object.
func StoredPayloadMembers(payload any) map[string]json.RawMessage {
	fields, object := payload.(map[string]json.RawMessage)
	if object {
		return fields
	}
	var raw json.RawMessage
	switch stored := payload.(type) {
	case interface{ StoredJSON() json.RawMessage }:
		raw = stored.StoredJSON()
	case json.RawMessage:
		raw = stored
	default:
		var err error
		if raw, err = json.Marshal(payload); err != nil {
			return nil
		}
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	return fields
}

// SetStoredMember writes value under name into a payload's JSON object.
func SetStoredMember(members map[string]json.RawMessage, name string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode the payload member %s: %w", name, err)
	}
	members[name] = encoded
	return nil
}

// SortedMembers is a stored JSON value with the members of each object in the order of RFC 8785, which
// differs from the order encoding/json writes a map in only for a name outside Unicode's basic plane, and
// with each number as it is stored.
func SortedMembers(stored []byte) (json.RawMessage, error) {
	sorted := jsontext.Value(stored).Clone()
	if err := sorted.Format(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true), jsontext.ReorderRawObjects(true)); err != nil {
		return nil, err
	}
	return json.RawMessage(sorted), nil
}

type storedEventPayload struct {
	raw   json.RawMessage
	value any
}

func (payload storedEventPayload) MarshalJSON() ([]byte, error) { return payload.raw, nil }
func (payload storedEventPayload) StoredJSON() json.RawMessage  { return payload.raw }

// UndecodedEventPayload keeps the stored JSON of a payload that this build cannot read into its declared type.
type UndecodedEventPayload json.RawMessage

// MarshalJSON retains every stored member rather than encoding an empty decoded value.
func (payload UndecodedEventPayload) MarshalJSON() ([]byte, error) { return payload, nil }

// StoredJSON exposes the original object to code that withholds members for a reader.
func (payload UndecodedEventPayload) StoredJSON() json.RawMessage { return json.RawMessage(payload) }
