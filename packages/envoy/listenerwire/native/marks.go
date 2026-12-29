package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MarkEndedTTL is how long an end stays in the store of marks: the Nats-TTL of its write.
const MarkEndedTTL = MarkEndedTTLSeconds * time.Second

// Mark is the value of mark.<owner>.<session>: whether the agent is suspended, under an id that no
// other mark ever has. At is when it was suspended, or when its mark ended; a mark that its owner
// writes again after a loss of the store keeps the time of the suspend. Host is the label of the
// machine under which Dispatch groups the session. The codec refuses a Title longer than
// MarkTitleMaxBytes, so the owner cuts one at a whole character. Reason is set for an end alone.
type Mark struct {
	State  string
	ID     string
	At     time.Time
	Host   string
	Title  string
	Reason string
}

// Complete is the value of complete.<owner>: the identity of the store of marks in which every
// mark of the owner is right. IsOwnerGone says that an operator wrote it for an owner that never comes back: the answers
// to its marks go too, unless a mark stands or cannot be read. An owner that comes back writes the key without it.
type Complete struct {
	Store       string
	IsOwnerGone bool
}

// MailCopy names one copy: its number, and a digest of the stores under which the answer holds, in 32
// lowercase hexadecimal characters: the mailbox, the log and the store of session records. Fan-out
// alone reads Stores.
type MailCopy struct {
	Copy   uint64
	Stores string
}

// Answer is the value of mail.<owner>.<session> and roles.<owner>.<session>: what a service says of
// the mark with ID. UpTo is the copy up to which fan-out's AnswerStateNone holds, nil in the role
// service's; Since is set for AnswerStateWaits and Reason for AnswerStateRefused alone.
type Answer struct {
	ID     string
	State  string
	UpTo   *MailCopy
	Since  time.Time
	Reason string
}

// Projects is the value of projects.<owner>.<session>: the project keys of the session's list,
// each once and in bytewise order, beside the mark with ID.
type Projects struct {
	ID       string
	Projects []string
}

// MarkKeyName is the parts of a mark's key. Kind is MarkKindMark, MarkKindMail, MarkKindProjects,
// MarkKindRoles or MarkKindComplete, and Session is empty for the last alone.
type MarkKeyName struct {
	Kind    string
	Owner   string
	Session string
}

// ParseMarkKey reads one of the five keys, and answers false for every other text.
func ParseMarkKey(key string) (MarkKeyName, bool) {
	kind, rest, _ := strings.Cut(key, ".")
	owner, session, hasSession := strings.Cut(rest, ".")
	if !markOwnerPattern.MatchString(owner) {
		return MarkKeyName{}, false
	}
	switch {
	case kind == MarkKindComplete && !hasSession:
		return MarkKeyName{Kind: kind, Owner: owner}, true
	case slices.Contains(markSessionKeyKinds, kind) && ValidNativeSessionID(session):
		return MarkKeyName{Kind: kind, Owner: owner, Session: session}, true
	}
	return MarkKeyName{}, false
}

func markKeyOf(tokens ...string) (string, error) {
	key := strings.Join(tokens, ".")
	if _, ok := ParseMarkKey(key); !ok {
		return "", fmt.Errorf("native: %q is no key of a mark", key)
	}
	return key, nil
}

// MarkKey is the key of the owner's mark on session, in MarksBucket.
func MarkKey(owner, session string) (string, error) { return markKeyOf(MarkKindMark, owner, session) }

// CompleteKey is the key of the owner's Complete, in MarksBucket.
func CompleteKey(owner string) (string, error) { return markKeyOf(MarkKindComplete, owner) }

// MailKey is the key of fan-out's Answer, in FanoutBucket.
func MailKey(owner, session string) (string, error) { return markKeyOf(MarkKindMail, owner, session) }

// ProjectsKey is the key of the session's Projects, in FanoutBucket.
func ProjectsKey(owner, session string) (string, error) {
	return markKeyOf(MarkKindProjects, owner, session)
}

// RolesKey is the key of the role service's Answer, in that service's store.
func RolesKey(owner, session string) (string, error) { return markKeyOf(MarkKindRoles, owner, session) }

func (r *recordReader) randomID() string { return r.matching("id", isRandomID, "a random id") }

// DecodeMark decodes the value of a mark.
func DecodeMark(raw []byte) (Mark, error) {
	r := readRecord("mark", raw, MarkMaxBytes)
	m := Mark{State: r.word("state", markStates)}
	fields := []string{"state", "id", "at", "host", "title"}
	if m.State == MarkStateEnded {
		fields = append(fields, "reason")
	}
	r.keys(fields)
	m.ID, m.At = r.randomID(), r.time("at")
	m.Host, m.Title = r.text("host", MarkHostMaxBytes, false), r.text("title", MarkTitleMaxBytes, false)
	if m.State == MarkStateEnded {
		m.Reason = r.word("reason", markEndReasons)
	}
	if err := r.failed(); err != nil {
		return Mark{}, err
	}
	return m, nil
}

// EncodeMark encodes the value of a mark, and refuses one that DecodeMark would refuse.
func EncodeMark(m Mark) ([]byte, error) {
	if m.State != MarkStateEnded && m.Reason != "" {
		return nil, fmt.Errorf("native: mark: a reason beside state %q", m.State)
	}
	out := appendJSONString([]byte(`{"state":`), m.State)
	out = appendJSONString(append(out, `,"id":`...), m.ID)
	out = appendJSONString(append(out, `,"at":`...), canonicalTime(m.At))
	out = appendJSONString(append(out, `,"host":`...), m.Host)
	out = appendJSONString(append(out, `,"title":`...), m.Title)
	if m.State == MarkStateEnded {
		out = appendJSONString(append(out, `,"reason":`...), m.Reason)
	}
	return checked(append(out, '}'), DecodeMark)
}

// DecodeComplete decodes the value of complete.<owner>.
func DecodeComplete(raw []byte) (Complete, error) {
	r := readRecord("complete", raw, CompleteMaxBytes)
	r.keys([]string{"store"}, "owner_gone")
	c := Complete{Store: r.streamIdentity("store")}
	if r.has("owner_gone") {
		if c.IsOwnerGone = r.boolean("owner_gone"); !c.IsOwnerGone {
			r.fail("owner_gone is false: leave it out")
		}
	}
	if err := r.failed(); err != nil {
		return Complete{}, err
	}
	return c, nil
}

// EncodeComplete encodes the value of complete.<owner>.
func EncodeComplete(c Complete) ([]byte, error) {
	out := appendJSONString([]byte(`{"store":`), c.Store)
	if c.IsOwnerGone {
		out = append(out, `,"owner_gone":true`...)
	}
	return checked(append(out, '}'), DecodeComplete)
}

// DecodeAnswer decodes the answer of fan-out or of the role service to a mark.
func DecodeAnswer(raw []byte) (Answer, error) {
	r := readRecord("answer", raw, AnswerMaxBytes)
	a := Answer{State: r.word("state", answerStates)}
	switch a.State {
	case AnswerStateNone:
		r.keys([]string{"id", "state"}, "up_to")
		if r.has("up_to") {
			upTo := r.object("up_to", r.fields["up_to"])
			upTo.keys([]string{"copy", "stores"})
			a.UpTo = &MailCopy{Copy: upTo.integer("copy", JSONSequenceMax), Stores: upTo.matching("stores", isRandomID, "a digest")}
		}
	case AnswerStateWaits:
		r.keys([]string{"id", "state", "since"})
		a.Since = r.time("since")
	case AnswerStateRefused:
		r.keys([]string{"id", "state", "reason"})
		a.Reason = r.word("reason", answerRefusalReasons)
	}
	a.ID = r.randomID()
	if err := r.failed(); err != nil {
		return Answer{}, err
	}
	return a, nil
}

// EncodeAnswer encodes an answer, and refuses a field that its state does not have.
func EncodeAnswer(a Answer) ([]byte, error) {
	switch {
	case a.UpTo != nil && a.State != AnswerStateNone,
		!a.Since.IsZero() && a.State != AnswerStateWaits,
		a.Reason != "" && a.State != AnswerStateRefused:
		return nil, fmt.Errorf("native: answer: a field beside state %q that it does not have", a.State)
	}
	out := appendJSONString([]byte(`{"id":`), a.ID)
	out = appendJSONString(append(out, `,"state":`...), a.State)
	switch a.State {
	case AnswerStateNone:
		if a.UpTo != nil {
			out = strconv.AppendUint(append(out, `,"up_to":{"copy":`...), a.UpTo.Copy, 10)
			out = append(appendJSONString(append(out, `,"stores":`...), a.UpTo.Stores), '}')
		}
	case AnswerStateWaits:
		out = appendJSONString(append(out, `,"since":`...), canonicalTime(a.Since))
	case AnswerStateRefused:
		out = appendJSONString(append(out, `,"reason":`...), a.Reason)
	}
	return checked(append(out, '}'), DecodeAnswer)
}

// DecodeProjects decodes the value of projects.<owner>.<session>.
func DecodeProjects(raw []byte) (Projects, error) {
	r := readRecord("projects", raw, ProjectsMaxBytes)
	r.keys([]string{"id", "projects"})
	p := Projects{ID: r.randomID()}
	keys := r.array("projects")
	if len(keys) > MarkProjectsMax {
		r.fail("projects lists more than %d keys", MarkProjectsMax)
	}
	p.Projects = make([]string, 0, len(keys))
	for i, raw := range keys {
		var key string
		switch {
		case json.Unmarshal(raw, &key) != nil || !projectKeyPattern.MatchString(key):
			r.fail("projects holds what is not a project key")
		case i > 0 && key <= p.Projects[i-1]:
			r.fail("projects is not sorted, or names a project two times")
		}
		p.Projects = append(p.Projects, key)
	}
	if err := r.failed(); err != nil {
		return Projects{}, err
	}
	return p, nil
}

// EncodeProjects encodes the projects of a session's list, in bytewise order.
func EncodeProjects(p Projects) ([]byte, error) {
	out := append(appendJSONString([]byte(`{"id":`), p.ID), `,"projects":[`...)
	for i, key := range slices.Sorted(slices.Values(p.Projects)) {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendJSONString(out, key)
	}
	return checked(append(out, "]}"...), DecodeProjects)
}
