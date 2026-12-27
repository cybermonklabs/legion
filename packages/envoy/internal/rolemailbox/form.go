package rolemailbox

import (
	"fmt"
	"strings"
	"time"
)

// FirstHeader names the header that holds New.First. A copy without it is as old as the store
// says.
const FirstHeader = "Envoy-First-At"

// Subject is the subject of one copy. It returns ErrInvalid for a name or an id that does not
// give a subject that Parse takes apart again, such as an id with a dot or a wildcard: that
// subject would name a copy of another mailbox, or many.
func Subject(of Name, id ID) (string, error) {
	subject := string(of) + "." + string(id)
	if name, word, ok := Parse(subject); !ok || name != of || word != id {
		return "", fmt.Errorf("%w: %q is not the subject of one copy", ErrInvalid, subject)
	}
	return subject, nil
}

// Parse splits the subject of a copy into its mailbox and its id. A copy has seven words,
// notifications.envoy.mailbox.<kind>.<owner>.<owner>.<id>. Every other subject is no copy, such
// as the operator's message notifications.envoy.mailbox.role.hold.barrier, which stands in the
// same stream during a maintenance stop.
func Parse(subject string) (of Name, id ID, ok bool) {
	words := 0
	for word := range strings.SplitSeq(subject, ".") {
		if word == "" || strings.ContainsAny(word, "*> \t\r\n") {
			return "", "", false
		}
		words++
	}
	if words != 7 {
		return "", "", false
	}
	cut := strings.LastIndexByte(subject, '.')
	return Name(subject[:cut]), ID(subject[cut+1:]), true
}

// Header is what a stored copy keeps beside its body: the owner's record and First. Each writer
// adds its own Nats- headers. It returns ErrInvalid for a record that would not come back as it
// is: NATS drops line breaks and outer spaces of a value without a word.
func Header(c New) (map[string]string, error) {
	header := make(map[string]string, len(c.Meta)+1)
	for name, value := range c.Meta {
		if !validField(name) || ownField(name) || strings.ContainsAny(value, "\r\n") || strings.Trim(value, " \t") != value {
			return nil, fmt.Errorf("%w: the field %q of the record cannot be stored as it is", ErrInvalid, name)
		}
		header[name] = value
	}
	if !c.First.IsZero() {
		header[FirstHeader] = c.First.UTC().Format(time.RFC3339Nano)
	}
	return header, nil
}

func validField(name string) bool {
	return name != "" && !strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == ':' || r > '~' })
}

func ownField(name string) bool {
	const nats = "Nats-"
	return strings.EqualFold(name, FirstHeader) || len(name) >= len(nats) && strings.EqualFold(name[:len(nats)], nats)
}

// ReadHeader takes apart what Header made, and passes over Nats- headers. First is stored, the
// time of the store, unless the header holds one.
func ReadHeader(header map[string]string, stored time.Time) (first time.Time, meta map[string]string, err error) {
	first = stored
	meta = make(map[string]string, len(header))
	for name, value := range header {
		if !ownField(name) {
			meta[name] = value
		}
	}
	if kept, ok := header[FirstHeader]; ok {
		if first, err = time.Parse(time.RFC3339Nano, kept); err != nil {
			return time.Time{}, nil, fmt.Errorf("%w: its first time: %v", ErrUnreadable, err)
		}
	}
	return first, meta, nil
}
