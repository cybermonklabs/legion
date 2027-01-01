package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Transfer is a session's record of its last move between the two paths. A record in
// TransferUnknown holds its session alone. Delete permits the listener to delete the session's old
// consumer. From then on the move goes only forward, so Delete stands at TransferStepDelete and at no
// other step, in a move to SideNative alone, and beside no request to SideLegacy.
type Transfer struct {
	State      TransferState
	SessionID  string
	TransferID string
	To         Side
	OpenedAt   time.Time
	Run        string
	Log        string
	Step       TransferStep
	StepSince  time.Time
	Request    *TransferRequest
	PathLink   string
	Delete     bool
	Change     *TransferChange
	Kept       bool
}

// TransferRequest is a change of path that the sign-in service has been asked for and has not
// answered: to To, in place of the path whose link is After, which is the record's PathLink. A move
// asks for the side that it leaves only after it has changed the path itself.
type TransferRequest struct {
	To    Side
	After string
}

// TransferChange is a change of path that the sign-in service recorded for the move TransferID.
type TransferChange struct {
	TransferID string
	Place      uint64
	Link       string
	At         time.Time
	Side       Side
	Start      *TransferStart
}

// TransferStart is where the native path starts to serve the session, and the topics it serves. Seq
// is the last number of the log that the old path settled, so the native path serves from the number
// after it. Reason is empty where the place is known, and otherwise Seq is the number before the
// first message that the log still keeps. Lost is the mail that ended unread before the change and that
// the old path had not told the session of.
type TransferStart struct {
	Seq    uint64
	Source StartSource
	Log    string
	Reason FloorUnknownReason
	Topics []string
	Lost   []TransferLoss
}

// TransferLoss is such mail of one set of access facts. Since is when the oldest of it was stored, and
// OpenStart says that older mail can be missing too. AccessFacts are the facts by which a reader judges
// whether the session may know of the loss. They are not decoded here, so that a fact that a build does
// not know leaves the record readable. A loss without them names no mail, and any session may know of it.
type TransferLoss struct {
	Since       time.Time
	OpenStart   bool
	AccessFacts json.RawMessage
}

type transferRequestWire struct {
	To    Side   `json:"to"`
	After string `json:"after"`
}

type transferStartWire struct {
	Start        uint64             `json:"start"`
	Source       StartSource        `json:"source"`
	Log          string             `json:"log"`
	FloorUnknown bool               `json:"floor_unknown"`
	Reason       FloorUnknownReason `json:"reason,omitempty"`
	Topics       []string           `json:"topics"`
	Lost         []transferLossWire `json:"lost,omitempty"`
}

type transferLossWire struct {
	Since       string          `json:"since"`
	OpenStart   bool            `json:"open_start,omitempty"`
	AccessFacts json.RawMessage `json:"access_facts,omitempty"`
}

type transferChangeWire struct {
	Transfer string `json:"transfer"`
	Place    uint64 `json:"place"`
	Link     string `json:"link"`
	At       string `json:"at"`
	Side     Side   `json:"side"`
	*transferStartWire
}

type transferWire struct {
	V         int                  `json:"v"`
	State     TransferState        `json:"state"`
	Session   string               `json:"session"`
	Transfer  string               `json:"transfer,omitempty"`
	To        Side                 `json:"to,omitempty"`
	OpenedAt  string               `json:"opened_at,omitempty"`
	Run       string               `json:"run,omitempty"`
	Log       string               `json:"log,omitempty"`
	Step      TransferStep         `json:"step,omitempty"`
	StepSince string               `json:"step_since,omitempty"`
	Request   *transferRequestWire `json:"request,omitempty"`
	PathLink  string               `json:"path_link,omitempty"`
	Delete    bool                 `json:"delete,omitempty"`
	Change    *transferChangeWire  `json:"change,omitempty"`
	Kept      bool                 `json:"kept,omitempty"`
}

func TransferKey(sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return sid, nil
}

// ValidTransferID reports whether id is a move's id: 32 lower-case hexadecimal characters.
func ValidTransferID(id string) bool {
	return isRandomID(id)
}

// ValidLink reports whether link is the id of a session's stored path: 64 lower-case hexadecimal
// characters.
func ValidLink(link string) bool {
	return isDigestHex(link)
}

func timeIfSet(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return canonicalTime(t)
}

// EncodeTransfer is the text of t, or an error where DecodeTransfer would not read t back from it.
func EncodeTransfer(t Transfer) ([]byte, error) {
	if !slices.Contains(transferStates, t.State) {
		return nil, fmt.Errorf("native: transfer: %q is no transfer state", t.State)
	}
	wire := transferWire{
		V:         TransferVersion,
		State:     t.State,
		Session:   t.SessionID,
		Transfer:  t.TransferID,
		To:        t.To,
		OpenedAt:  timeIfSet(t.OpenedAt),
		Run:       t.Run,
		Log:       t.Log,
		Step:      t.Step,
		StepSince: timeIfSet(t.StepSince),
		PathLink:  t.PathLink,
		Delete:    t.Delete,
		Kept:      t.Kept,
	}
	if t.Request != nil {
		wire.Request = &transferRequestWire{To: t.Request.To, After: t.Request.After}
	}
	var topics []string
	if c := t.Change; c != nil {
		wire.Change = &transferChangeWire{Transfer: c.TransferID, Place: c.Place, Link: c.Link, At: canonicalTime(c.At), Side: c.Side}
		if s := c.Start; s != nil {
			topics = append([]string{}, s.Topics...)
			wire.Change.transferStartWire = &transferStartWire{Start: s.Seq, Source: s.Source, Log: s.Log, FloorUnknown: s.Reason != "", Reason: s.Reason, Topics: topics}
			for _, loss := range s.Lost {
				wire.Change.Lost = append(wire.Change.Lost, transferLossWire{canonicalTime(loss.Since), loss.OpenStart, loss.AccessFacts})
			}
		}
	}
	raw, err := encodeRecord(wire, topics...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeTransfer(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeTransfer reads a session's record. A state this build does not know reads as
// TransferUnknown, so its reader treats the session as one whose side nobody can tell.
func DecodeTransfer(raw []byte) (Transfer, error) {
	r := readRecord("transfer", raw, TransferMaxBytes)
	r.version(TransferVersion)
	var state TransferState
	r.decode("state", &state, "a string")
	var t Transfer
	switch state {
	case TransferOpen, TransferClosed:
		t = decodeKnownTransfer(r, state)
	case TransferUnknown:
		r.keys([]string{"v", "state", "session"})
		fallthrough
	default:
		t = Transfer{State: TransferUnknown, SessionID: r.session("session")}
	}
	if err := r.failed(); err != nil {
		return Transfer{}, err
	}
	return t, nil
}

const linkForm = "a digest of 64 lowercase hexadecimal characters"

func decodeKnownTransfer(r *recordReader, state TransferState) Transfer {
	open := state == TransferOpen
	required := []string{"v", "state", "session", "transfer", "to", "opened_at", "run", "log"}
	optional := []string{"change", "kept"}
	if open {
		required = append(required, "step", "step_since", "path_link")
		optional = append(optional, "request", "delete")
	}
	r.keys(required, optional...)
	t := Transfer{
		State:      state,
		Delete:     r.flag("delete"),
		Kept:       r.flag("kept"),
		SessionID:  r.session("session"),
		TransferID: r.matching("transfer", isRandomID, "a transfer id"),
		To:         oneOf(r, "to", sides),
		OpenedAt:   r.time("opened_at"),
		Run:        r.matching("run", isRandomID, "a run id"),
		Log:        r.streamIdentity("log"),
	}
	isOwn := func(c *TransferChange) bool { return c.TransferID == t.TransferID }
	if r.has("change") {
		t.Change = decodeTransferChange(r.object("change", r.fields["change"]), func(c *TransferChange) bool {
			return c.Side == SideNative && (!open || t.Delete || !isOwn(c))
		})
	}
	changedToNative := t.Change != nil && t.Change.Side == SideNative && isOwn(t.Change)
	if t.Delete && !changedToNative {
		r.fail("delete without this move's own change to native")
	}
	if t.Delete && t.To != SideNative {
		r.fail("delete in a move to the old side")
	}
	if t.Kept && t.Change != nil && t.Change.Start != nil {
		r.fail("kept beside a start place")
	}
	if open {
		t.Step = oneOf(r, "step", transferSteps)
		if (t.Step == TransferStepLogins || t.Step == TransferStepRead) && !changedToNative {
			r.fail("the step %s without this move's own change to native", t.Step)
		}
		t.StepSince = r.time("step_since")
		if r.has("request") {
			request := r.object("request", r.fields["request"])
			request.keys([]string{"to", "after"})
			t.Request = &TransferRequest{To: oneOf(request, "to", sides), After: request.matching("after", ValidLink, linkForm)}
		}
		t.PathLink = r.matching("path_link", ValidLink, linkForm)
		if t.Delete != (t.Step == TransferStepDelete) {
			r.fail("delete and the step delete come together")
		}
		if t.Delete && t.Request != nil && t.Request.To == SideLegacy {
			r.fail("delete beside a request to the old side")
		}
		if t.Request != nil && t.Request.After != t.PathLink {
			r.fail("the request names another path than path_link")
		}
		if t.Request != nil && t.Request.To != t.To && (t.Change == nil || !isOwn(t.Change)) {
			r.fail("a request for the other side before this move's own change")
		}
	}
	return t
}

var (
	transferChangeFields = []string{"transfer", "place", "link", "at", "side"}
	transferStartFields  = []string{"start", "source", "log", "floor_unknown", "topics"}
	transferStartMore    = []string{"reason", "lost"}
)

func decodeTransferChange(r *recordReader, startIsDue func(*TransferChange) bool) *TransferChange {
	r.required(transferChangeFields...)
	c := &TransferChange{
		TransferID: r.matching("transfer", isRandomID, "a transfer id"),
		Place:      r.integerWithin("place", 1, JSONSequenceMax),
		Link:       r.matching("link", ValidLink, linkForm),
		At:         r.time("at"),
		Side:       oneOf(r, "side", sides),
	}
	if startIsDue(c) {
		r.keys(slices.Concat(transferChangeFields, transferStartFields), transferStartMore...)
		c.Start = decodeTransferStart(r)
		return c
	}
	for _, key := range slices.Concat(transferStartFields, transferStartMore) {
		if r.has(key) {
			r.fail("a change with no start place yet carries %s", key)
		}
	}
	r.keys(transferChangeFields)
	return c
}

func decodeTransferStart(r *recordReader) *TransferStart {
	s := &TransferStart{Source: oneOf(r, "source", startSources)}
	floorUnknown := r.boolean("floor_unknown")
	if floorUnknown != r.has("reason") {
		r.fail("floor_unknown and reason come together")
	}
	if floorUnknown != (s.Source == StartSourceNone) {
		r.fail("floor_unknown is %t beside the source %s", floorUnknown, s.Source)
	}
	s.Seq = r.integer("start", JSONSequenceMax)
	s.Log = r.streamIdentity("log")
	if floorUnknown {
		s.Reason = oneOf(r, "reason", floorUnknownReasons)
	}
	s.Topics = decodeTransferTopics(r)
	if r.has("lost") {
		s.Lost = decodeTransferLost(r)
	}
	return s
}

func decodeTransferLost(r *recordReader) []TransferLoss {
	values := r.array("lost")
	if len(values) == 0 {
		r.fail("lost is empty, which its absence says")
	}
	lost := make([]TransferLoss, len(values))
	for i, value := range values {
		each := r.object(fmt.Sprintf("lost[%d]", i), value)
		each.keys([]string{"since"}, "open_start", "access_facts")
		lost[i] = TransferLoss{Since: each.time("since"), OpenStart: each.flag("open_start")}
		if each.has("access_facts") {
			if lost[i].AccessFacts = each.fields["access_facts"]; lost[i].AccessFacts[0] != '{' {
				each.fail("access_facts is not an object")
			}
		}
	}
	return lost
}

func decodeTransferTopics(r *recordReader) []string {
	values := r.array("topics")
	topics := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for i, value := range values {
		var topic string
		if isJSONNull(value) || json.Unmarshal(value, &topic) != nil || !ValidFollowedSubject(topic) {
			r.fail("topics[%d] is not a followed subject", i)
			return nil
		}
		if _, named := seen[topic]; named {
			r.fail("topics[%d] is named twice", i)
			return nil
		}
		seen[topic] = struct{}{}
		topics = append(topics, topic)
	}
	if ListedTopicsSize(topics) > ListedTopicsMaxBytes {
		r.fail("topics of more than %d bytes", ListedTopicsMaxBytes)
	}
	return topics
}

func (r *recordReader) flag(key string) bool {
	if !r.has(key) {
		return false
	}
	if !r.boolean(key) {
		r.fail("%s is false, which its absence says", key)
	}
	return true
}

func oneOf[Word ~string](r *recordReader, key string, words []Word) Word {
	var value Word
	if r.decode(key, &value, "a string") && !slices.Contains(words, value) {
		r.fail("%s %q is none of %v", key, value, words)
	}
	return value
}
