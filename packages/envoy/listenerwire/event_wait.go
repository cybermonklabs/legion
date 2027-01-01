package listenerwire

import (
	"encoding/json"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// EventWaitPath is the listener's wait for the first envelope of GitHub's lane on a subject whose
// payload matches every named field, read from the notification stream from a start time.
const EventWaitPath = "/v1/github/events/wait"

// EventWaitMaxPayload bounds the envelope a waiting client reads.
const EventWaitMaxPayload = CheckWaitMaxPayload

// EventWaitLookback is how long before its request a wait's start time may lie.
const EventWaitLookback = 24 * time.Hour

// EventWaitMaxTimeout is the longest wait the listener takes.
const EventWaitMaxTimeout = 24 * time.Hour

const (
	eventWaitSubjectPrefix = "notifications.github."
	eventWaitMaxSubject    = 512
	eventWaitMaxFields     = 16
	eventWaitMaxPath       = 256
	eventWaitMaxValue      = 4096
)

// EventWait names a subject pattern of GitHub's lane, the payload fields an envelope must match, the
// stream time to read from and the wait's bounds.
type EventWait struct {
	Subject  string
	Match    []EventField
	Contains []EventField
	Since    time.Time
	Timeout  time.Duration
	Deadline time.Time
}

// EventField is a dotted path of keys in an envelope's payload object and the text it is matched
// against.
type EventField struct {
	Path  string
	Value string
}

// ParseEventField reads PATH=VALUE, split at the first equals sign.
func ParseEventField(text string) (EventField, bool) {
	path, value, ok := strings.Cut(text, "=")
	return EventField{Path: path, Value: value}, ok
}

func (f EventField) String() string { return f.Path + "=" + f.Value }

// Problem says why the listener cannot answer the wait, or returns "" for a wait it can.
func (w EventWait) Problem() string {
	switch {
	case !eventWaitSubject(w.Subject):
		return "subject must be a NATS subject under notifications.github. of at most 512 bytes, with * or > only as whole tokens and > only last"
	case !eventWaitCISubject(w.Subject):
		return "a subject of the ci kind names a CI event and its action, as ci.check_run.completed, or ends in ci.>: Envoy's own ci lanes carry no GitHub event"
	case len(w.Match)+len(w.Contains) > eventWaitMaxFields:
		return "a wait names at most 16 match and contains fields in all"
	case !eventWaitFields(w.Match, false) || !eventWaitFields(w.Contains, true):
		return "each match and contains is FIELD=VALUE, FIELD a dotted path of payload keys of at most 256 bytes and VALUE at most 4096 bytes; a contains needs a text"
	case w.Since.IsZero():
		return "since is required, as an RFC 3339 time"
	case w.Timeout <= 0 || w.Timeout > EventWaitMaxTimeout:
		return "timeout must be positive and at most 24h"
	}
	return ""
}

func eventWaitSubject(subject string) bool {
	return len(subject) <= eventWaitMaxSubject && strings.HasPrefix(subject, eventWaitSubjectPrefix) && native.ValidFollowedSubject(subject)
}

// eventWaitCISubject reports whether subject, one of GitHub's lane, can name a CI copy where its kind is ci: the kind is
// followed by an event and at least one more token, or by > alone. Envoy's one-token lanes of the kind, ci.repair and
// ci.receipt, carry Dispatch's and Envoy's own envelopes, which no wait matches.
func eventWaitCISubject(subject string) bool {
	tokens := strings.Split(strings.TrimPrefix(subject, eventWaitSubjectPrefix), ".")
	if len(tokens) < 3 || tokens[2] != "ci" {
		return true
	}
	return len(tokens) >= 5 || (len(tokens) == 4 && tokens[3] == ">")
}

func eventWaitFields(fields []EventField, text bool) bool {
	for _, field := range fields {
		if len(field.Path) > eventWaitMaxPath || len(field.Value) > eventWaitMaxValue || (text && field.Value == "") ||
			slices.Contains(strings.Split(field.Path, "."), "") {
			return false
		}
	}
	return true
}

// Query renders the request parameters.
func (w EventWait) Query() url.Values {
	query := url.Values{"subject": {w.Subject}, "since": {w.Since.Format(time.RFC3339Nano)}, "timeout": {w.Timeout.String()}}
	for _, field := range w.Match {
		query.Add("match", field.String())
	}
	for _, field := range w.Contains {
		query.Add("contains", field.String())
	}
	if !w.Deadline.IsZero() {
		query.Set("deadline", w.Deadline.Format(time.RFC3339Nano))
	}
	return query
}

// EventWaitQuery reads the query parameters of a wait request. A part it cannot read leaves a wait
// that Problem refuses.
func EventWaitQuery(values url.Values) EventWait {
	timeout, _ := time.ParseDuration(values.Get("timeout"))
	w := EventWait{Subject: values.Get("subject"), Timeout: timeout}
	w.Match = eventWaitQueryFields(values["match"])
	w.Contains = eventWaitQueryFields(values["contains"])
	if since, err := time.Parse(time.RFC3339Nano, values.Get("since")); err == nil {
		w.Since = since
	}
	if values.Has("deadline") {
		deadline, err := time.Parse(time.RFC3339Nano, values.Get("deadline"))
		if err != nil || deadline.IsZero() {
			w.Timeout = 0
		}
		w.Deadline = deadline
	}
	return w
}

func eventWaitQueryFields(texts []string) []EventField {
	var fields []EventField
	for _, text := range texts {
		field, ok := ParseEventField(text)
		if !ok {
			field = EventField{}
		}
		fields = append(fields, field)
	}
	return fields
}

// Matches reports whether envelope is one GitHub's lane published on a subject of the pattern, and
// whether its payload, a JSON object, holds every named field: for Match, a string equal to the
// value, or a number or boolean whose JSON text is the value; for Contains, a string that holds the
// value.
func (w EventWait) Matches(envelope Envelope) bool {
	if envelope.Source != "github" || !SubjectMatches(w.Subject, envelope.Topic) {
		return false
	}
	if len(w.Match)+len(w.Contains) == 0 {
		return true
	}
	decoder := json.NewDecoder(strings.NewReader(envelope.Payload))
	decoder.UseNumber()
	var payload map[string]any
	if decoder.Decode(&payload) != nil || payload == nil {
		return false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return false
	}
	for _, field := range w.Match {
		if text, ok := eventFieldText(payload, field.Path); !ok || text != field.Value {
			return false
		}
	}
	for _, field := range w.Contains {
		value := eventFieldValue(payload, field.Path)
		if text, ok := value.(string); !ok || !strings.Contains(text, field.Value) {
			return false
		}
	}
	return true
}

func eventFieldValue(payload map[string]any, path string) any {
	var value any = payload
	for key := range strings.SplitSeq(path, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = object[key]
	}
	return value
}

func eventFieldText(payload map[string]any, path string) (string, bool) {
	value := eventFieldValue(payload, path)
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

// SubjectMatches reports whether subject, a subject without wildcards, is one of pattern, a NATS filter subject: each *
// stands for one token, and a last > for one or more.
func SubjectMatches(pattern, subject string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" {
			return i == len(want)-1 && len(got) > i
		}
		if i >= len(got) || (token != "*" && token != got[i]) {
			return false
		}
	}
	return len(want) == len(got)
}
