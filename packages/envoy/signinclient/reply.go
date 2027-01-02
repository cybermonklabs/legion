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
	// ErrUnverified means that the reply is not the authority's signed answer to this request. Signed text that is not
	// one JSON object with each field once counts as this too, because it does not say which request it answers.
	ErrUnverified = errors.New("signinclient: the reply is not verified")
	// ErrMalformed means that the authority signed an answer to this request that breaks the format or contradicts
	// itself, such as changes that end before the position asked. The format is stricter than encoding/json: exact field
	// names, no field that is missing, unknown or null, none that is repeated in a position or an entry, and no damaged
	// text. The service stops and alerts, unless a later request has superseded the reply.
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
	// ReasonConflict means that the authority's history does not contain the position asked, or the highest one.
	ReasonConflict Reason = "conflict"
)

// RestartError is a verified answer: the service cannot go on from the position that it asked from, or the authority's
// list does not contain the highest position that the service saved. A gap needs a new snapshot. The other two reasons
// can mean that the authority was restored, so the service stops and alerts.
//
// Latest is where the authority was when it signed the answer. After a gap, save it as verified, never as applied: the
// service asks next from the Position of the snapshot that it applied.
type RestartError struct {
	Reason Reason
	Latest Position
	Wait   time.Duration
}

func (e *RestartError) Error() string {
	return fmt.Sprintf("signinclient: the authority cannot go on from this position (%s)", e.Reason)
}

// UnsupportedKindError is a verified answer with Count entries of kinds that are not in Config.Kinds. Kinds names each
// of those kinds once, in the order of their first entries. It holds kinds that the service does not apply, and kinds
// that this package does not know, which can be long. An alert can name them, cut short, because they contain no part
// and no ID of a record.
//
// The service applies the ends in Known, but the answer confirms no position. Latest is the signed position: save it as
// verified, never as applied. From Snapshot the error gives no next page, so the ends on later pages stay unknown.
type UnsupportedKindError struct {
	Count  int
	Kinds  []Kind
	Latest Position
	Known  []Entry
	Wait   time.Duration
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

func (c *Client) open(signed []byte, challenge string, body []byte) (answer, error) {
	if len(signed) > MaxReplyBytes {
		return answer{}, unverified("it is too long")
	}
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
	claims, whole := members(content)
	var signedChallenge, signedRequest, signedSource string
	digest := sha256.Sum256(body)
	if err != nil || !whole || !scan(claims["challenge"], &signedChallenge) || signedChallenge != challenge ||
		!scan(claims["request"], &signedRequest) || signedRequest != encoding.EncodeToString(digest[:]) {
		return answer{}, unverified("it does not answer this request")
	}
	if !scan(claims["source"], &signedSource) || signedSource != c.source {
		return answer{}, unverified("it comes from another source")
	}
	var position json.RawMessage
	var entries []json.RawMessage
	var wait int64
	var reply answer
	if !fill(claims, map[string]any{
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

func object(text []byte, into map[string]any, optional ...string) bool {
	fields, whole := members(text)
	return whole && fill(fields, into, optional...)
}

func members(text []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		name, _ := token.(string)
		_, repeated := fields[name]
		var value json.RawMessage
		if err != nil || repeated || decoder.Decode(&value) != nil {
			return nil, false
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	_, err := decoder.Token()
	return fields, errors.Is(err, io.EOF)
}

func fill(fields map[string]json.RawMessage, into map[string]any, optional ...string) bool {
	for name, value := range fields {
		target, known := into[name]
		if !known || !scan(value, target) {
			return false
		}
	}
	for name := range into {
		if _, named := fields[name]; !named && !slices.Contains(optional, name) {
			return false
		}
	}
	return true
}

func scan(value json.RawMessage, into any) bool {
	if string(value) == "null" || json.Unmarshal(value, into) != nil {
		return false
	}
	text, ok := into.(*string)
	return !ok || !strings.ContainsRune(*text, unicode.ReplacementChar)
}

func (a answer) restart(asked, highest Position) error {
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
	if Reason(a.Outcome) == ReasonGap {
		if err := a.holds(highest); err != nil {
			return err
		}
	}
	return &RestartError{Reason: Reason(a.Outcome), Latest: a.Position, Wait: a.wait}
}

func (a answer) holds(highest Position) error {
	if highest == (Position{}) {
		return nil
	}
	if a.Position.History != highest.History {
		return &RestartError{Reason: ReasonHistory, Latest: a.Position, Wait: a.wait}
	}
	if !a.Position.reaches(highest) || slices.ContainsFunc(a.Entries, func(entry Entry) bool {
		return (entry.Number == highest.Number) != (entry.ID == highest.EntryID)
	}) {
		return &RestartError{Reason: ReasonConflict, Latest: a.Position, Wait: a.wait}
	}
	return nil
}

func (a answer) check(read run, highest Position) error {
	if err := a.holds(highest); err != nil {
		return err
	}
	if read.unsupported == 0 {
		return nil
	}
	return &UnsupportedKindError{
		Count:  read.unsupported,
		Kinds:  read.kinds,
		Latest: a.Position,
		Known:  read.known,
		Wait:   a.wait,
	}
}

type run struct {
	reached     Position
	known       []Entry
	unsupported int
	kinds       []Kind
}

func (c *Client) follow(from Position, reply answer) (run, error) {
	read := run{reached: from}
	entryIDs := map[string]bool{from.EntryID: true}
	for _, entry := range reply.Entries {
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
		id, err := RecordID(entry.Kind, entry.Parts...)
		if err != nil && entry.Kind.parts() > 0 {
			return run{}, malformed("an entry names no record")
		}
		if !slices.Contains(c.kinds, entry.Kind) {
			read.unsupported++
			if !slices.Contains(read.kinds, entry.Kind) {
				read.kinds = append(read.kinds, entry.Kind)
			}
			continue
		}
		entry.RecordID = id
		read.known = append(read.known, entry)
	}
	return read, nil
}
