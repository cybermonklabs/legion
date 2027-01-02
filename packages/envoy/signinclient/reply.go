package signinclient

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	// ErrUnverified means that the reply is not the authority's signed answer to this request.
	ErrUnverified = errors.New("signinclient: the reply is not verified")
	// ErrMalformed means that the authority signed a reply that breaks the format or contradicts itself, such as changes
	// that end before the position asked. The service stops and alerts, unless a later request has superseded the reply.
	ErrMalformed = errors.New("signinclient: the signed reply breaks the format")
)

var encoding = base64.RawURLEncoding.Strict()

func unverified(reason string) error { return fmt.Errorf("%w: %s", ErrUnverified, reason) }

func malformed(reason string) error { return fmt.Errorf("%w: %s", ErrMalformed, reason) }

// StatusError is an answer with another HTTP status than 200.
type StatusError struct{ Code int }

func (e *StatusError) Error() string {
	return fmt.Sprintf("signinclient: the authority answered with HTTP status %d", e.Code)
}

// transferError leaves the text of its cause out, because net/http quotes what a peer sent.
type transferError struct{ cause error }

func (e transferError) Error() string { return "signinclient: no complete reply arrived" }

func (e transferError) Unwrap() error { return e.cause }

// Reason says why the authority cannot go on from a position.
type Reason string

const (
	// ReasonGap means that the authority cannot send all changes since the position.
	ReasonGap Reason = "gap"
	// ReasonHistory means that the authority has another history, as after a restore.
	ReasonHistory Reason = "history"
	// ReasonConflict means that the authority's history does not contain the position.
	ReasonConflict Reason = "conflict"
)

// RestartError is a verified answer: the service cannot go on from the position that it asked from. A gap needs a new
// snapshot. The other two reasons can mean that the authority was restored, so the service stops and alerts.
type RestartError struct {
	Reason Reason
	Latest Position
	Wait   time.Duration
}

func (e *RestartError) Error() string {
	return fmt.Sprintf("signinclient: the authority cannot go on from this position (%s)", e.Reason)
}

// UnsupportedKindError is a verified answer with entries that the service cannot apply. The service applies the ends in
// Known, but the answer confirms no position.
type UnsupportedKindError struct {
	Count int
	Known []Entry
	Wait  time.Duration
}

func (e *UnsupportedKindError) Error() string {
	return fmt.Sprintf("signinclient: the reply has %d entries of kinds that the service does not support", e.Count)
}

type answer struct {
	Outcome  string
	Position Position
	Entries  []Entry
	More     *bool
	wait     time.Duration
	signed   []byte
}

// open gives the content of a signed reply to one request.
func (c *Client) open(signed []byte, challenge string, body []byte) (answer, error) {
	if len(signed) > MaxReplyBytes {
		return answer{}, unverified("it is too long")
	}
	// Go's base64 decoder skips line breaks, so text that differs from what the authority sent would pass.
	parts := strings.SplitN(string(signed), ".", 4)
	if len(parts) != 3 || bytes.ContainsAny(signed, "\r\n") {
		return answer{}, unverified("it is not a compact JWS")
	}
	head, err := encoding.DecodeString(parts[0])
	var algorithm, keyID, format string
	if err != nil || !object(head, map[string]any{"alg": &algorithm, "kid": &keyID, "typ": &format}) ||
		algorithm != "EdDSA" || format != "sign-in-ends.v1+jws" {
		return answer{}, unverified("its header is not the one of this format")
	}
	key, trusted := c.keys[keyID]
	signature, err := encoding.DecodeString(parts[2])
	if !trusted || err != nil || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), signature) {
		return answer{}, unverified("no trusted key signed it")
	}
	content, err := encoding.DecodeString(parts[1])
	var signedChallenge, signedRequest, signedSource string
	var position json.RawMessage
	var entries []json.RawMessage
	var wait int64
	var reply answer
	if err != nil || !object(content, map[string]any{
		"challenge": &signedChallenge,
		"request":   &signedRequest,
		"source":    &signedSource,
		"outcome":   &reply.Outcome,
		"position":  &position,
		"wait_ms":   &wait,
		"entries":   &entries,
		"more":      &reply.More,
	}, "more") {
		return answer{}, malformed("its content is not the JSON of this format")
	}
	digest := sha256.Sum256(body)
	if signedChallenge != challenge || signedRequest != encoding.EncodeToString(digest[:]) {
		return answer{}, unverified("it answers another request")
	}
	if signedSource != c.source {
		return answer{}, unverified("it comes from another source")
	}
	if !object(position, map[string]any{
		"history":  &reply.Position.History,
		"number":   &reply.Position.Number,
		"entry_id": &reply.Position.EntryID,
	}, "entry_id") || !reply.Position.valid() {
		return answer{}, malformed("it has no valid position")
	}
	if wait < 0 || wait > math.MaxInt64/int64(time.Millisecond) {
		return answer{}, malformed("it has no valid time to wait")
	}
	for _, text := range entries {
		entry, ok := readEntry(text)
		if !ok {
			return answer{}, malformed("an entry is not the JSON of this format")
		}
		reply.Entries = append(reply.Entries, entry)
	}
	reply.wait = time.Duration(wait) * time.Millisecond
	reply.signed = signed
	return reply, nil
}

func readEntry(text []byte) (Entry, bool) {
	var entry Entry
	var parts []json.RawMessage
	if !object(text, map[string]any{
		"number":   &entry.Number,
		"entry_id": &entry.ID,
		"time":     &entry.Time,
		"kind":     &entry.Kind,
		"parts":    &parts,
	}) {
		return Entry{}, false
	}
	for _, part := range parts {
		var name string
		if !scan(part, &name) {
			return Entry{}, false
		}
		entry.Parts = append(entry.Parts, name)
	}
	return entry, true
}

// object reads a JSON object that has each of the fields once, under its exact name, and no other. encoding/json alone
// matches names in any case, takes the last of two equal names, and leaves a missing field at its zero value.
func object(text []byte, fields map[string]any, optional ...string) bool {
	decoder := json.NewDecoder(bytes.NewReader(text))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		name, _ := token.(string)
		into, known := fields[name]
		var value json.RawMessage
		if err != nil || !known || seen[name] || decoder.Decode(&value) != nil || !scan(value, into) {
			return false
		}
		seen[name] = true
	}
	if _, err := decoder.Token(); err != nil {
		return false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return false
	}
	for name := range fields {
		if !seen[name] && !slices.Contains(optional, name) {
			return false
		}
	}
	return true
}

// scan reads a value that is not null. It refuses U+FFFD, which encoding/json puts in place of damaged text.
func scan(value json.RawMessage, into any) bool {
	if string(value) == "null" || json.Unmarshal(value, into) != nil {
		return false
	}
	text, ok := into.(*string)
	return !ok || !strings.ContainsRune(*text, unicode.ReplacementChar)
}

// restart reads an answer that says why the authority cannot go on from the position asked.
func (a answer) restart(asked Position) error {
	same := a.Position.History == asked.History
	var fits bool
	switch Reason(a.Outcome) {
	case ReasonGap:
		fits = same && a.Position.Number > asked.Number && a.Position.EntryID != asked.EntryID
	case ReasonHistory:
		fits = !same
	case ReasonConflict:
		fits = same && a.Position != asked
	}
	if !fits || len(a.Entries) != 0 || a.More != nil {
		return malformed("its outcome is unknown or does not fit the rest")
	}
	return &RestartError{Reason: Reason(a.Outcome), Latest: a.Position, Wait: a.wait}
}

type run struct {
	reached     Position
	known       []Entry
	unsupported int
}

// follow reads the entries of a reply that go on from a position, one number at a time.
func (c *Client) follow(from Position, reply answer) (run, error) {
	read := run{reached: from}
	entryIDs := map[string]bool{from.EntryID: true}
	for _, entry := range reply.Entries {
		// At the largest number the sum wraps to a negative one.
		if read.reached.Number == math.MaxInt64 || entry.Number != read.reached.Number+1 {
			return run{}, malformed("its entries are not consecutive")
		}
		if !plain(entry.ID) || entryIDs[entry.ID] || entry.Time.IsZero() || !plain(string(entry.Kind)) {
			return run{}, malformed("an entry has no ID of its own, no time or no kind")
		}
		if (entry.ID == reply.Position.EntryID) != (entry.Number == reply.Position.Number) {
			return run{}, malformed("an entry and the signed position disagree about an ID")
		}
		entryIDs[entry.ID] = true
		read.reached.Number, read.reached.EntryID = entry.Number, entry.ID
		if !slices.Contains(c.kinds, entry.Kind) {
			read.unsupported++
			continue
		}
		id, err := RecordID(entry.Kind, entry.Parts...)
		if err != nil {
			return run{}, malformed("an entry names no record")
		}
		entry.RecordID = id
		read.known = append(read.known, entry)
	}
	return read, nil
}
