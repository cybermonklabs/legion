package native

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MarkPosition is a position in a stream: its identity and a sequence, at least 1.
type MarkPosition struct {
	StreamID string
	Seq      uint64
}

// MarkTerm is a writer's term: the owner key's counter with envoy_fanout's stream identity, so a
// counter repeated after a restore of envoy_fanout is told apart.
type MarkTerm struct {
	Counter  uint64
	StreamID string
}

// Visibility is who may see a mark: Projects, 0 to MarkProjectsMax project keys each once and in
// bytewise order, where Known, and unknown otherwise.
type Visibility struct {
	Known    bool
	Projects []string
}

// MarkSource is a mark as its owner publishes it on MarkSubject(Owner, Session): Owner and Session
// from its subject, the rest its body. Host and Title are nil where absent; an empty one is kept.
type MarkSource struct {
	Owner             string
	Session           string
	PublicationID     string
	Actor             string
	N                 uint64
	BindingGeneration uint64
	Host              *string
	Title             *string
}

// ErrBadPublicationID refuses a mark whose publication_id is not 32 lowercase hexadecimal
// characters, which fan-out answers refused: bad_publication_id. It keeps the subject's owner and
// session and, in Mark, the body's other fields.
type ErrBadPublicationID struct {
	Owner   string
	Session string
	Mark    MarkSource
}

func (e *ErrBadPublicationID) Error() string {
	return fmt.Sprintf("native: mark of %s on session %s: publication_id is not 32 lowercase hexadecimal characters", e.Owner, e.Session)
}

// MarkEnded is a record's ended state: the end's case and N, the position where it applied, when,
// and the snapshot of the context records' bucket that names the contexts that application saw.
type MarkEnded struct {
	Case     string
	N        uint64
	Applied  MarkPosition
	At       time.Time
	Snapshot MarkPosition
}

// MarkPriorEnd is an earlier end a record keeps beside a newer mark, At the time it first applied.
type MarkPriorEnd struct {
	Owner             string
	BindingGeneration uint64
	Case              string
	N                 uint64
	Snapshot          MarkPosition
	At                time.Time
}

// MarkRecord is the value of mark.<sid>. Ended is nil while the mark stands; StoredVisibility is
// nil for a record that holds none, which Visibility answers as unknown.
type MarkRecord struct {
	Owner             string
	Actor             string
	BindingGeneration uint64
	N                 uint64
	PublicationID     string
	Lane              string
	Source            MarkPosition
	MarkedAt          time.Time
	Host              *string
	Title             *string
	StoredVisibility  *Visibility
	Ended             *MarkEnded
	PriorEnds         []MarkPriorEnd
	Version           uint64
	Term              MarkTerm
}

// Visibility is the record's visibility, unknown where it holds none.
func (r MarkRecord) Visibility() Visibility {
	if r.StoredVisibility == nil {
		return Visibility{}
	}
	return *r.StoredVisibility
}

// MarkTombstone is a deleted record's copy, and a create's prior, with Case the end case of the
// record it replaces, which a late mark of its binding at or below its N is answered ended by.
type MarkTombstone struct {
	Owner             string
	Actor             string
	BindingGeneration uint64
	Case              string
	N                 uint64
	DeletedAt         time.Time
	Version           uint64
	Term              MarkTerm
}

// MarkPending is a written-back mark: every field a record written ended from it at revision 0
// needs.
type MarkPending struct {
	Owner             string
	Actor             string
	BindingGeneration uint64
	N                 uint64
	PublicationID     string
	Lane              string
	Source            MarkPosition
	MarkedAt          time.Time
}

// MarkCopy is the value of markcopy.<sid>, of one of three forms: a record's copy (Record, with
// Restored, the repair's marks identity, Prior and Pending each where set), a tombstone (Tombstone,
// with Pending where set), or Pending alone with its Version and Term.
type MarkCopy struct {
	Record    *MarkRecord
	Tombstone *MarkTombstone
	Restored  string
	Prior     *MarkTombstone
	Pending   *MarkPending
	Version   uint64
	Term      MarkTerm
}

// MarkEnd is the value of an end key, end.<owner>.<sid> or its .op form.
type MarkEnd struct {
	Kind              string
	N                 uint64
	Actor             string
	BindingGeneration uint64
}

// EndKey names an end key: an owner's, or with Operator the operator's .op key.
type EndKey struct {
	Owner    string
	Session  string
	Operator bool
}

// EndAnswered is the value of answered.<owner>.<sid> and its .op form.
type EndAnswered struct {
	AnsweredAt   time.Time
	EndSeq       uint64
	EndsStreamID string
}

// LaneMessage is a message on an owner lane, of exactly one kind.
type LaneMessage struct {
	MarkAnswer    *MarkAnswer
	EndAnswer     *EndAnswer
	MarkedMail    *MarkedMail
	MarksRestored *MarksRestored
	NoneWaits     *RoleNoneWaits
	Wake          *RoleWake
}

// MarkEcho is a mark answer's echo of its mark: PublicationID is empty only for a mark refused
// bad_publication_id.
type MarkEcho struct {
	Key               string
	BindingGeneration uint64
	N                 uint64
	PublicationID     string
}

// MarkAppliedContext is a context of an applied mark: the mailbox sequence of its last copy below
// P, 0 for none, and the handled position the answer read.
type MarkAppliedContext struct {
	Context    string
	LastBelowP uint64
	Handled    uint64
}

// MarkApplied is a mark's applied answer.
type MarkApplied struct {
	P        uint64
	Contexts []MarkAppliedContext
}

// MarkRefused is a mark's refusal.
type MarkRefused struct {
	Reason string
}

// MarkStale is a stale answer: the standing record's N.
type MarkStale struct {
	StandingN uint64
}

// MarkEndReport is an end's case and N.
type MarkEndReport struct {
	Case string
	N    uint64
}

// MarkAnswer answers a mark: its echo and exactly one outcome.
type MarkAnswer struct {
	Session string
	Echo    MarkEcho
	Applied *MarkApplied
	Refused *MarkRefused
	Stale   *MarkStale
	Ended   *MarkEndReport
}

// EndEcho is an end answer's echo of its end: Key is empty for an end (c) or (m), which has none.
type EndEcho struct {
	Key               string
	BindingGeneration uint64
	N                 uint64
	Case              string
}

// EndStanding reports a standing record and its N.
type EndStanding struct {
	N uint64
}

// EndRemoved reports a tombstone's binding generation and N.
type EndRemoved struct {
	BindingGeneration uint64
	N                 uint64
}

// EndAnswer answers an end: its echo and exactly one report of the record's state, Absent where the
// session has no record and no copy of any kind.
type EndAnswer struct {
	Session  string
	Echo     EndEcho
	Standing *EndStanding
	Ended    *MarkEndReport
	Removed  *EndRemoved
	Absent   bool
	Stale    *MarkStale
}

// MarkedMail is a wake: the session and its oldest waiting time, and nothing else.
type MarkedMail struct {
	Session         string
	OldestWaitingAt time.Time
}

// RoleNoneWaits is a role-service answer naming its mark and acknowledged lease-bucket fence order.
type RoleNoneWaits struct {
	Session string
	N       uint64
	Order   uint64
}

// RoleWake is a role-service wake that names only its session and oldest waiting time.
type RoleWake struct {
	Session         string
	OldestWaitingAt time.Time
}

// MarksRestored is a restore wake: the bucket and its new identity.
type MarksRestored struct {
	Bucket   string
	StreamID string
}

// MarkIdentities are both stores' identities on one side of a change, each empty where its record
// was missing.
type MarkIdentities struct {
	Marks  string
	Fanout string
}

// MarkHeld is the value of markheld.<sid>: which store's identity changed (a MarkHeldChange word,
// MarkHeldChangeNone where the session is held under unchanged identities), FanoutRecord where the
// change is envoy_fanout's (required alone, optional with both), and both identities on each side.
type MarkHeld struct {
	Changed      string
	FanoutRecord string
	Before       MarkIdentities
	After        MarkIdentities
}

// Held is the value of held.<sid>: the empty marker, zero bytes. A session is held while a message
// stands on its held.<sid> subject, whatever that message's body or KV-Operation header: a key-value
// delete marker there counts as held until the settle or the minute sweep deletes it by sequence.
type Held struct{}

// IdentityRecord is the value of marks-identity and each ends-identity.
type IdentityRecord struct {
	StreamID string
}

// FanoutIdentityRecord is the value of fanout-identity: envoy_fanout's identity, and MarksStreamID,
// the identity of envoy_session_marks under which partition 0 wrote it, empty where it names none.
// A present MarksStreamID that names the current identity of envoy_session_marks counts that store
// as unchanged while marks-identity is present, whatever that key says; a missing marks-identity
// still counts as a change of both stores.
type FanoutIdentityRecord struct {
	StreamID      string
	MarksStreamID string
}

// MarksReconciled is the value of marks-reconciled; MarksStreamID is empty where it names none.
type MarksReconciled struct {
	MarksStreamID  string
	FanoutStreamID string
	Generation     uint64
}

// ReconcileGen is the value of reconcile-gen.
type ReconcileGen struct {
	Generation uint64
	Ended      bool
}

// FanoutFence is the value of fanout-fence, which no reader takes.
type FanoutFence struct {
	Partition uint64
	PutAt     time.Time
}

// WakeKeyValue is the value of wake-key: its random bytes, then one byte, 1 where the first wake is
// owed and 0 where not, since a JSON object naming first_wake_owed would not fit the key's 64-byte
// bound.
type WakeKeyValue struct {
	Key           [WakeKeyBytes]byte
	FirstWakeOwed bool
}

// MarksRepairPartition is the value of marks-repair.<partition>; Untouched is nil until the
// window closes.
type MarksRepairPartition struct {
	MarksStreamID string
	WindowStart   time.Time
	Restored      uint64
	Untouched     *uint64
}

// MarksRepair is the value of marks-repair.
type MarksRepair struct {
	MarksStreamID string
	Restored      uint64
	Untouched     uint64
	ClosedAt      time.Time
}

// MoveBackRequest is the move back's retire: {"op":"retire","sid":...,"run_id":...}.
type MoveBackRequest struct {
	Session string
	RunID   string
}

// MoveBackReply is the move back's reply: Retire, a MoveBackRetire word, or Error, and not both.
type MoveBackReply struct {
	Retire string
	Error  string
}

func readMark(what string, raw []byte, maxBytes int) *recordReader {
	if len(raw) <= maxBytes && utf8.Valid(raw) && !json.Valid(raw) {
		r := &recordReader{what: what, err: new(error)}
		r.fail("not one JSON value")
		return r
	}
	return readRecord(what, raw, maxBytes)
}

func readOnlyMark(what string, raw []byte) *recordReader {
	r := readRecord(what, raw, 0)
	r.ignoreUnknown = true
	return r
}

func (r *recordReader) untouched(restored uint64) uint64 {
	untouched := r.integer("untouched", JSONSequenceMax)
	if r.failed() == nil && untouched > restored {
		r.fail("untouched is above restored")
	}
	return untouched
}

func (r *recordReader) sub(key string) *recordReader {
	return r.object(key, r.fields[key])
}

func (r *recordReader) form(what string, forms ...string) string {
	var present []string
	for _, form := range forms {
		if r.has(form) {
			present = append(present, form)
		}
	}
	switch len(present) {
	case 1:
		return present[0]
	case 0:
		r.fail("%s of no form", what)
	default:
		r.fail("%s of more than one form", what)
	}
	return ""
}

func (r *recordReader) positive(key string) uint64 {
	return r.integerWithin(key, 1, JSONSequenceMax)
}

func (r *recordReader) owner() string {
	return r.matching("owner", markOwnerPattern.MatchString, "an owner token")
}

func (r *recordReader) actor() string {
	return r.matching("actor", markActorPattern.MatchString, "an actor UID")
}

func (r *recordReader) publicationID() string {
	return r.matching("publication_id", isRandomID, "32 lowercase hexadecimal characters")
}

func (r *recordReader) display(key string, max int) *string {
	var value string
	if !r.decode(key, &value, "a string") {
		return nil
	}
	if len(value) > max {
		r.fail("%s is longer than %d bytes", key, max)
	}
	return &value
}

func (r *recordReader) lane(owner string) string {
	var value string
	if r.decode("lane", &value, "a string") && value != OwnerWakePrefix+owner {
		r.fail("lane is not the owner's lane")
	}
	return value
}

func (r *recordReader) markPosition(key string) MarkPosition {
	p := r.sub(key)
	p.keys([]string{"stream_id", "seq"})
	return MarkPosition{StreamID: p.streamIdentity("stream_id"), Seq: p.positive("seq")}
}

func (r *recordReader) markTerm() MarkTerm {
	t := r.sub("term")
	t.keys([]string{"counter", "stream_id"})
	return MarkTerm{Counter: t.positive("counter"), StreamID: t.streamIdentity("stream_id")}
}

func (r *recordReader) visibility() *Visibility {
	v := r.sub("visibility")
	switch v.form("a visibility", "projects", "unknown") {
	case "unknown":
		v.keys([]string{"unknown"})
		v.sub("unknown").keys(nil)
		return &Visibility{}
	case "projects":
		v.keys([]string{"projects"})
		list := v.array("projects")
		if len(list) > MarkProjectsMax {
			v.fail("projects holds more than %d keys", MarkProjectsMax)
		}
		projects := make([]string, 0, len(list))
		last := ""
		for _, raw := range list {
			var key string
			switch {
			case json.Unmarshal(raw, &key) != nil || !projectKeyPattern.MatchString(key):
				v.fail("projects holds %s, which fails PROJECT_KEY_PATTERN", raw)
			case key == last:
				v.fail("projects holds %s twice", key)
			case key < last:
				v.fail("projects holds %s out of bytewise order", key)
			}
			last = key
			projects = append(projects, key)
		}
		return &Visibility{Known: true, Projects: projects}
	}
	return nil
}

func (r *recordReader) markEnded() *MarkEnded {
	s := r.sub("state")
	if s.form("a state", "standing", "ended") != "ended" {
		s.keys([]string{"standing"})
		s.sub("standing").keys(nil)
		return nil
	}
	s.keys([]string{"ended"})
	e := s.sub("ended")
	e.keys([]string{"case", "n", "applied", "at", "snapshot"})
	return &MarkEnded{Case: e.word("case", markEndCases), N: e.positive("n"), Applied: e.markPosition("applied"), At: e.time("at"), Snapshot: e.markPosition("snapshot")}
}

func (r *recordReader) priorEnds() []MarkPriorEnd {
	list := r.array("prior_ends")
	switch {
	case r.failed() != nil:
		return nil
	case len(list) == 0:
		r.fail("prior_ends is empty, which a record with no earlier end omits")
	case len(list) > MarkPriorEndsMax:
		r.fail("prior_ends holds more than %d earlier ends", MarkPriorEndsMax)
	}
	ends := make([]MarkPriorEnd, 0, len(list))
	for i, raw := range list {
		p := r.object("earlier end "+strconv.Itoa(i), raw)
		p.keys([]string{"owner", "binding_generation", "case", "n", "snapshot", "at"})
		ends = append(ends, MarkPriorEnd{Owner: p.owner(), BindingGeneration: p.integer("binding_generation", JSONSequenceMax), Case: p.word("case", markEndCases), N: p.positive("n"), Snapshot: p.markPosition("snapshot"), At: p.time("at")})
	}
	return ends
}

func (r *recordReader) markRecord() MarkRecord {
	r.keys([]string{"owner", "actor", "binding_generation", "n", "publication_id", "lane", "source", "marked_at", "state", "version", "term"}, "host", "title", "visibility", "prior_ends")
	rec := MarkRecord{Owner: r.owner(), Actor: r.actor(), BindingGeneration: r.integer("binding_generation", JSONSequenceMax), N: r.positive("n"), PublicationID: r.publicationID()}
	rec.Lane = r.lane(rec.Owner)
	rec.Source = r.markPosition("source")
	rec.MarkedAt = r.time("marked_at")
	if r.has("host") {
		rec.Host = r.display("host", MarkHostMaxBytes)
	}
	if r.has("title") {
		rec.Title = r.display("title", MarkTitleMaxBytes)
	}
	if r.has("visibility") {
		rec.StoredVisibility = r.visibility()
	}
	rec.Ended = r.markEnded()
	if r.has("prior_ends") {
		rec.PriorEnds = r.priorEnds()
	}
	rec.Version = r.positive("version")
	rec.Term = r.markTerm()
	if r.failed() == nil && rec.Ended != nil && rec.Ended.N != rec.N {
		r.fail("state.ended.n is not the record's n")
	}
	return rec
}

func (r *recordReader) markTombstone() MarkTombstone {
	r.keys([]string{"owner", "actor", "binding_generation", "case", "n", "deleted_at", "version", "term"})
	return MarkTombstone{Owner: r.owner(), Actor: r.actor(), BindingGeneration: r.integer("binding_generation", JSONSequenceMax), Case: r.word("case", markEndCases), N: r.positive("n"), DeletedAt: r.time("deleted_at"), Version: r.positive("version"), Term: r.markTerm()}
}

func (r *recordReader) markPending() MarkPending {
	r.keys([]string{"owner", "actor", "binding_generation", "n", "publication_id", "lane", "source", "marked_at"})
	p := MarkPending{Owner: r.owner(), Actor: r.actor(), BindingGeneration: r.integer("binding_generation", JSONSequenceMax), N: r.positive("n"), PublicationID: r.publicationID()}
	p.Lane = r.lane(p.Owner)
	p.Source = r.markPosition("source")
	p.MarkedAt = r.time("marked_at")
	return p
}

type markObject struct {
	out []byte
}

func newMarkObject() *markObject {
	return &markObject{out: []byte{'{'}}
}

func (o *markObject) key(name string) *markObject {
	if len(o.out) > 1 {
		o.out = append(o.out, ',')
	}
	o.out = append(appendJSONString(o.out, name), ':')
	return o
}

func (o *markObject) text(name, value string) *markObject {
	o.key(name).out = appendJSONString(o.out, value)
	return o
}

func (o *markObject) number(name string, value uint64) *markObject {
	o.key(name).out = strconv.AppendUint(o.out, value, 10)
	return o
}

func (o *markObject) boolean(name string, value bool) *markObject {
	o.key(name).out = strconv.AppendBool(o.out, value)
	return o
}

func (o *markObject) time(name string, value time.Time) *markObject {
	return o.text(name, canonicalTime(value))
}

func (o *markObject) raw(name string, value []byte) *markObject {
	o.key(name).out = append(o.out, value...)
	return o
}

func (o *markObject) bytes() []byte {
	return append(o.out, '}')
}

func markList[T any](items []T, write func(T) []byte) []byte {
	out := []byte{'['}
	for i, item := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, write(item)...)
	}
	return append(out, ']')
}

func checked[T any](out []byte, decode func([]byte) (T, error)) ([]byte, error) {
	if _, err := decode(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p MarkPosition) json() []byte {
	return newMarkObject().text("stream_id", p.StreamID).number("seq", p.Seq).bytes()
}

func (t MarkTerm) json() []byte {
	return newMarkObject().number("counter", t.Counter).text("stream_id", t.StreamID).bytes()
}

func (v Visibility) json() []byte {
	o := newMarkObject()
	if !v.Known {
		o.raw("unknown", []byte("{}"))
	}
	if v.Known || len(v.Projects) > 0 {
		o.raw("projects", markList(v.Projects, func(key string) []byte { return appendJSONString(nil, key) }))
	}
	return o.bytes()
}

func (r MarkRecord) json() []byte {
	o := newMarkObject().text("owner", r.Owner).text("actor", r.Actor).number("binding_generation", r.BindingGeneration).number("n", r.N).text("publication_id", r.PublicationID).text("lane", r.Lane).raw("source", r.Source.json()).time("marked_at", r.MarkedAt)
	if r.Host != nil {
		o.text("host", *r.Host)
	}
	if r.Title != nil {
		o.text("title", *r.Title)
	}
	if r.StoredVisibility != nil {
		o.raw("visibility", r.StoredVisibility.json())
	}
	state := newMarkObject()
	if e := r.Ended; e == nil {
		state.raw("standing", []byte("{}"))
	} else {
		state.raw("ended", newMarkObject().text("case", e.Case).number("n", e.N).raw("applied", e.Applied.json()).time("at", e.At).raw("snapshot", e.Snapshot.json()).bytes())
	}
	o.raw("state", state.bytes())
	if len(r.PriorEnds) > 0 {
		o.raw("prior_ends", markList(r.PriorEnds, func(p MarkPriorEnd) []byte {
			return newMarkObject().text("owner", p.Owner).number("binding_generation", p.BindingGeneration).text("case", p.Case).number("n", p.N).raw("snapshot", p.Snapshot.json()).time("at", p.At).bytes()
		}))
	}
	return o.number("version", r.Version).raw("term", r.Term.json()).bytes()
}

func (t MarkTombstone) json() []byte {
	return newMarkObject().text("owner", t.Owner).text("actor", t.Actor).number("binding_generation", t.BindingGeneration).text("case", t.Case).number("n", t.N).time("deleted_at", t.DeletedAt).number("version", t.Version).raw("term", t.Term.json()).bytes()
}

func (p MarkPending) json() []byte {
	return newMarkObject().text("owner", p.Owner).text("actor", p.Actor).number("binding_generation", p.BindingGeneration).number("n", p.N).text("publication_id", p.PublicationID).text("lane", p.Lane).raw("source", p.Source.json()).time("marked_at", p.MarkedAt).bytes()
}

// MarkSubject is the subject of a mark of owner on session sid, the owner form.
func MarkSubject(owner, sid string) (string, error) {
	subject := MarkOwnerPrefix + owner + "." + sid
	if _, _, err := ParseMarkSubject(subject); err != nil {
		return "", err
	}
	return subject, nil
}

// ParseMarkSubject takes the owner and session of a mark's subject,
// notifications.envoy.mark.owner.<owner>.<sid>, and refuses the project form and every other shape.
func ParseMarkSubject(subject string) (owner, sid string, err error) {
	rest, ok := strings.CutPrefix(subject, MarkOwnerPrefix)
	parts := strings.Split(rest, ".")
	if !ok || len(parts) != 2 || !markOwnerPattern.MatchString(parts[0]) || !ValidNativeSessionID(parts[1]) {
		return "", "", fmt.Errorf("native: %q is no owner-form mark subject", subject)
	}
	return parts[0], parts[1], nil
}

// MarkEndKey is the end key of owner on session sid, the operator's where operator.
func MarkEndKey(owner, sid string, operator bool) (string, error) {
	key := EndKeyPrefix + owner + "." + sid
	if operator {
		key += EndOperatorSuffix
	}
	if k, err := ParseEndKey(key); err != nil || k.Owner != owner || k.Session != sid {
		return "", fmt.Errorf("native: no end key names owner %q and session %q", owner, sid)
	}
	return key, nil
}

// ParseEndKey takes an owner's end key, end.<owner>.<sid>, or an operator's, end.<owner>.<sid>.op,
// and refuses every other shape.
func ParseEndKey(key string) (EndKey, error) {
	rest, ok := strings.CutPrefix(key, EndKeyPrefix)
	parts := strings.Split(rest, ".")
	operator := len(parts) == 3 && "."+parts[2] == EndOperatorSuffix
	if !ok || (len(parts) != 2 && !operator) || !markOwnerPattern.MatchString(parts[0]) || !ValidNativeSessionID(parts[1]) {
		return EndKey{}, fmt.Errorf("native: %q is not an end key", key)
	}
	return EndKey{Owner: parts[0], Session: parts[1], Operator: operator}, nil
}

// LaneMsgID is the Nats-Msg-Id of a message that fan-out stores on an owner lane, under kind, one
// of fan-out's LaneKind words: envoy-fanout:<kind>:<part>, where part is the lowercase hexadecimal
// HMAC-SHA256, keyed by key, the bytes of wake-key, of the JSON array of kind and inputs, each
// number in its decimal text. A wake's inputs are the session, the lane, P and the lowest
// unhandled record, and for a presence-lapse wake the presence key's last revision, under
// LaneKindMarkedMail; a re-store's the session, the lane, P and the re-wake interval's index, under
// LaneKindMarkedMailRewake; a restore wake's the owner lane, the bucket and its new identity; a
// mark's answer's the session, the lane, N and the publication id; and an end's answer's the
// session, the lane, N and the case, then, where the end has a key, that key's subject and sequence
// and envoy_session_ends' stream identity, and where it has none (an end (c) or (m)), the ended
// mark's binding generation, since N need not rise across bindings.
func LaneMsgID(key []byte, kind string, inputs ...string) string {
	return laneMsgID(key, FanoutMsgIDPrefix, kind, kind, inputs...)
}

func laneMsgID(key []byte, prefix, idKind, inputKind string, inputs ...string) string {
	message := appendJSONString([]byte{'['}, inputKind)
	for _, input := range inputs {
		message = appendJSONString(append(message, ','), input)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(append(message, ']'))
	return prefix + idKind + ":" + hex.EncodeToString(mac.Sum(nil))
}

func roleLaneInputs(key []byte, session, lane string, n uint64) error {
	if len(key) != WakeKeyBytes {
		return errors.New("native: role lane id: invalid wake-key length")
	}
	if !ValidNativeSessionID(session) {
		return errors.New("native: role lane id: invalid session")
	}
	owner, ok := strings.CutPrefix(lane, OwnerWakePrefix)
	if !ok || !markOwnerPattern.MatchString(owner) {
		return errors.New("native: role lane id: invalid owner lane")
	}
	if n == 0 || n > JSONSequenceMax {
		return errors.New("native: role lane id: invalid n")
	}
	return nil
}

// RoleNoneWaitsMsgID identifies a role-service answer under its acknowledged lease-stream fence.
func RoleNoneWaitsMsgID(key []byte, session, lane string, n, order uint64, leaseStreamID string) (string, error) {
	if err := roleLaneInputs(key, session, lane, n); err != nil {
		return "", err
	}
	if order == 0 || order > JSONSequenceMax {
		return "", errors.New("native: role lane id: invalid order")
	}
	if !ValidStreamID(leaseStreamID) {
		return "", errors.New("native: role lane id: invalid lease stream identity")
	}
	return laneMsgID(key, RoleLaneMsgIDPrefix, LaneKindNonewaits, LaneKindNonewaits, session, lane, strconv.FormatUint(n, 10), strconv.FormatUint(order, 10), leaseStreamID), nil
}

// RoleWakeMsgID identifies a first role wake by its oldest waiting publication's digest.
func RoleWakeMsgID(key []byte, session, lane string, n uint64, oldestPublicationDigest string) (string, error) {
	if err := roleLaneInputs(key, session, lane, n); err != nil {
		return "", err
	}
	if !isDigestHex(oldestPublicationDigest) {
		return "", errors.New("native: role lane id: invalid publication digest")
	}
	return laneMsgID(key, RoleLaneMsgIDPrefix, LaneKindWake, LaneKindWake, session, lane, strconv.FormatUint(n, 10), oldestPublicationDigest), nil
}

// RoleUnmatchedWakeMsgID identifies the first wake of a suspended session whose mark and record do
// not match.
func RoleUnmatchedWakeMsgID(key []byte, session, lane string, n uint64) (string, error) {
	if err := roleLaneInputs(key, session, lane, n); err != nil {
		return "", err
	}
	return laneMsgID(key, RoleLaneMsgIDPrefix, LaneKindWake, "unmatched", session, lane, strconv.FormatUint(n, 10)), nil
}

// RoleRestoreWakeMsgID identifies a re-store at intervalIndex, floor(Unix seconds / interval).
func RoleRestoreWakeMsgID(key []byte, session, lane string, n, intervalIndex uint64) (string, error) {
	if err := roleLaneInputs(key, session, lane, n); err != nil {
		return "", err
	}
	if intervalIndex > JSONSequenceMax {
		return "", errors.New("native: role lane id: invalid interval index")
	}
	return laneMsgID(key, RoleLaneMsgIDPrefix, LaneKindWake, "restore", session, lane, strconv.FormatUint(n, 10), strconv.FormatUint(intervalIndex, 10)), nil
}

// ParseLaneMsgID takes the kind and the part of a fan-out or role-service owner-lane message id.
func ParseLaneMsgID(id string) (kind, part string, err error) {
	rest, ok := strings.CutPrefix(id, FanoutMsgIDPrefix)
	kinds := laneMsgIDKinds
	if !ok {
		rest, ok = strings.CutPrefix(id, RoleLaneMsgIDPrefix)
		kinds = roleLaneMsgIDKinds
	}
	kind, part, cut := strings.Cut(rest, ":")
	if !ok || !cut || !slices.Contains(kinds, kind) || !isDigestHex(part) {
		return "", "", fmt.Errorf("native: %q is not a lane message id", id)
	}
	return kind, part, nil
}

// DecodeMarkSource decodes a mark: its owner and session from subject, the rest from body. A
// publication_id that is not 32 lowercase hexadecimal characters, in a body whose other fields
// decode, is refused with *ErrBadPublicationID.
func DecodeMarkSource(subject string, body []byte) (MarkSource, error) {
	owner, sid, err := ParseMarkSubject(subject)
	if err != nil {
		return MarkSource{}, err
	}
	r := readMark("mark", body, MarkSourceMaxBytes)
	r.keys([]string{"v", "kind", "publication_id", "actor", "n", "binding_generation"}, "host", "title")
	r.version(MarkWireVersion)
	r.word("kind", []string{"mark"})
	m := MarkSource{Owner: owner, Session: sid, Actor: r.actor(), N: r.positive("n"), BindingGeneration: r.integer("binding_generation", JSONSequenceMax)}
	if r.has("host") {
		m.Host = r.display("host", MarkHostMaxBytes)
	}
	if r.has("title") {
		m.Title = r.display("title", MarkTitleMaxBytes)
	}
	if err := r.failed(); err != nil {
		return MarkSource{}, err
	}
	var id string
	if raw := r.fields["publication_id"]; isJSONNull(raw) || json.Unmarshal(raw, &id) != nil || !isRandomID(id) {
		return MarkSource{}, &ErrBadPublicationID{Owner: owner, Session: sid, Mark: m}
	}
	m.PublicationID = id
	return m, nil
}

// EncodeMarkSource encodes a mark's body, whose subject is MarkSubject(m.Owner, m.Session).
func EncodeMarkSource(m MarkSource) ([]byte, error) {
	subject, err := MarkSubject(m.Owner, m.Session)
	if err != nil {
		return nil, err
	}
	o := newMarkObject().number("v", MarkWireVersion).text("kind", "mark").text("publication_id", m.PublicationID).text("actor", m.Actor).number("n", m.N).number("binding_generation", m.BindingGeneration)
	if m.Host != nil {
		o.text("host", *m.Host)
	}
	if m.Title != nil {
		o.text("title", *m.Title)
	}
	return checked(o.bytes(), func(body []byte) (MarkSource, error) { return DecodeMarkSource(subject, body) })
}

// DecodeMarkRecord decodes the value of mark.<sid> for a program that writes it back. It refuses
// an unknown key at any depth, which that write would drop.
func DecodeMarkRecord(raw []byte) (MarkRecord, error) {
	return decodeMarkRecord(readMark("mark record", raw, MarkRecordMaxBytes))
}

// ReadMarkRecord decodes the value of mark.<sid> for a program that never writes it. It ignores an
// unknown key at any depth and holds the value to no size, so a writer of a newer release can add a
// key.
func ReadMarkRecord(raw []byte) (MarkRecord, error) {
	return decodeMarkRecord(readOnlyMark("mark record", raw))
}

func decodeMarkRecord(r *recordReader) (MarkRecord, error) {
	rec := r.markRecord()
	if err := r.failed(); err != nil {
		return MarkRecord{}, err
	}
	return rec, nil
}

// EncodeMarkRecord encodes the value of mark.<sid>.
func EncodeMarkRecord(rec MarkRecord) ([]byte, error) {
	return checked(rec.json(), DecodeMarkRecord)
}

// DecodeMarkCopy decodes the value of markcopy.<sid>.
func DecodeMarkCopy(raw []byte) (MarkCopy, error) {
	r := readMark("mark copy", raw, MarkCopyMaxBytes)
	var c MarkCopy
	pending := func() {
		if r.has("pending") {
			p := r.sub("pending").markPending()
			c.Pending = &p
		}
	}
	switch {
	case r.has("record") && r.has("tombstone"):
		r.fail("a copy of more than one form")
	case r.has("record"):
		r.keys([]string{"record"}, "restored", "prior", "pending")
		rec := r.sub("record").markRecord()
		c.Record = &rec
		if r.has("restored") {
			restored := r.sub("restored")
			restored.keys([]string{"id"})
			c.Restored = restored.streamIdentity("id")
		}
		if r.has("prior") {
			prior := r.sub("prior").markTombstone()
			c.Prior = &prior
			if r.failed() == nil && rec.Version <= prior.Version {
				r.fail("version is not above its prior's")
			}
		}
		pending()
	case r.has("tombstone"):
		r.keys([]string{"tombstone"}, "pending")
		tombstone := r.sub("tombstone").markTombstone()
		c.Tombstone = &tombstone
		pending()
	case r.has("pending"):
		r.keys([]string{"pending", "version", "term"})
		pending()
		c.Version = r.positive("version")
		c.Term = r.markTerm()
	default:
		r.fail("a copy of no form")
	}
	if err := r.failed(); err != nil {
		return MarkCopy{}, err
	}
	return c, nil
}

// EncodeMarkCopy encodes the value of markcopy.<sid>.
func EncodeMarkCopy(c MarkCopy) ([]byte, error) {
	o := newMarkObject()
	if c.Record != nil {
		o.raw("record", c.Record.json())
	}
	if c.Tombstone != nil {
		o.raw("tombstone", c.Tombstone.json())
	}
	if c.Restored != "" {
		o.raw("restored", newMarkObject().text("id", c.Restored).bytes())
	}
	if c.Prior != nil {
		o.raw("prior", c.Prior.json())
	}
	if c.Pending != nil {
		o.raw("pending", c.Pending.json())
	}
	if (c.Record == nil && c.Tombstone == nil) || c.Version != 0 || c.Term != (MarkTerm{}) {
		o.number("version", c.Version).raw("term", c.Term.json())
	}
	return checked(o.bytes(), DecodeMarkCopy)
}

// DecodeMarkEnd decodes the value of an end key.
func DecodeMarkEnd(raw []byte) (MarkEnd, error) {
	r := readMark("end key", raw, MarkEndMaxBytes)
	r.keys([]string{"v", "kind", "n", "actor", "binding_generation"})
	r.version(MarkWireVersion)
	end := MarkEnd{Kind: r.word("kind", markKeyedEndCases), N: r.positive("n"), Actor: r.actor(), BindingGeneration: r.integer("binding_generation", JSONSequenceMax)}
	if err := r.failed(); err != nil {
		return MarkEnd{}, err
	}
	return end, nil
}

// EncodeMarkEnd encodes the value of an end key.
func EncodeMarkEnd(end MarkEnd) ([]byte, error) {
	return checked(newMarkObject().number("v", MarkWireVersion).text("kind", end.Kind).number("n", end.N).text("actor", end.Actor).number("binding_generation", end.BindingGeneration).bytes(), DecodeMarkEnd)
}

// DecodeEndAnswered decodes the value of an answered key.
func DecodeEndAnswered(raw []byte) (EndAnswered, error) {
	r := readMark("answered key", raw, EndAnsweredMaxBytes)
	r.keys([]string{"v", "answered_at", "end_seq", "ends_stream_id"})
	r.version(MarkWireVersion)
	a := EndAnswered{AnsweredAt: r.time("answered_at"), EndSeq: r.positive("end_seq"), EndsStreamID: r.streamIdentity("ends_stream_id")}
	if err := r.failed(); err != nil {
		return EndAnswered{}, err
	}
	return a, nil
}

// EncodeEndAnswered encodes the value of an answered key.
func EncodeEndAnswered(a EndAnswered) ([]byte, error) {
	return checked(newMarkObject().number("v", MarkWireVersion).time("answered_at", a.AnsweredAt).number("end_seq", a.EndSeq).text("ends_stream_id", a.EndsStreamID).bytes(), DecodeEndAnswered)
}

func (r *recordReader) markAnswer() MarkAnswer {
	var a MarkAnswer
	outcome := r.form("a mark answer's outcome", "applied", "refused", "stale", "ended")
	r.keys([]string{"session", "echo", outcome})
	a.Session = r.session("session")
	o := r.sub(outcome)
	switch outcome {
	case "applied":
		o.keys([]string{"p", "contexts"})
		a.Applied = &MarkApplied{P: o.positive("p"), Contexts: o.appliedContexts()}
	case "refused":
		o.keys([]string{"reason"})
		a.Refused = &MarkRefused{Reason: o.word("reason", markRefusalReasons)}
	case "stale":
		o.keys([]string{"standing_n"})
		a.Stale = &MarkStale{StandingN: o.positive("standing_n")}
	case "ended":
		o.keys([]string{"case", "n"})
		a.Ended = &MarkEndReport{Case: o.word("case", markEndCases), N: o.positive("n")}
	}
	badPublicationID := a.Refused != nil && a.Refused.Reason == MarkRefusalBadPublicationID
	e := r.sub("echo")
	if badPublicationID {
		e.keys([]string{"key", "binding_generation", "n"})
	} else {
		e.keys([]string{"key", "binding_generation", "n", "publication_id"})
	}
	if e.decode("key", &a.Echo.Key, "a mark subject") {
		if _, sid, err := ParseMarkSubject(a.Echo.Key); err != nil {
			e.fail("key %q is no owner-form mark subject", a.Echo.Key)
		} else if sid != a.Session {
			e.fail("key names another session")
		}
	}
	a.Echo.BindingGeneration = e.integer("binding_generation", JSONSequenceMax)
	a.Echo.N = e.positive("n")
	if !badPublicationID {
		a.Echo.PublicationID = e.publicationID()
	}
	return a
}

func (r *recordReader) appliedContexts() []MarkAppliedContext {
	list := r.array("contexts")
	if len(list) > SessionContextsMaxIDs {
		r.fail("contexts holds more than %d contexts", SessionContextsMaxIDs)
	}
	contexts := make([]MarkAppliedContext, 0, len(list))
	last := ""
	for i, raw := range list {
		c := r.object("context "+strconv.Itoa(i), raw)
		c.keys([]string{"context", "last_below_p", "handled"})
		context := c.matching("context", ValidContextID, "a context id")
		switch {
		case c.failed() != nil:
		case context == last:
			c.fail("contexts holds %s twice", context)
		case context < last:
			c.fail("contexts holds %s out of bytewise order", context)
		}
		last = context
		contexts = append(contexts, MarkAppliedContext{Context: context, LastBelowP: c.integer("last_below_p", JSONSequenceMax), Handled: c.integer("handled", JSONSequenceMax)})
	}
	return contexts
}

func (r *recordReader) endAnswer() EndAnswer {
	var a EndAnswer
	report := r.form("an end answer's report", "standing", "ended", "removed", "absent", "stale")
	r.keys([]string{"session", "echo", report})
	a.Session = r.session("session")
	e := r.sub("echo")
	e.keys([]string{"binding_generation", "n", "case"}, "key")
	cases := markUnkeyedEndCases
	if e.has("key") {
		cases = markKeyedEndCases
		if e.decode("key", &a.Echo.Key, "an end key") {
			if key, err := ParseEndKey(a.Echo.Key); err != nil {
				e.fail("key %q is not an end key", a.Echo.Key)
			} else if key.Session != a.Session {
				e.fail("key names another session")
			}
		}
	}
	a.Echo.BindingGeneration = e.integer("binding_generation", JSONSequenceMax)
	a.Echo.N = e.positive("n")
	a.Echo.Case = e.word("case", cases)
	o := r.sub(report)
	switch report {
	case "standing":
		o.keys([]string{"n"})
		a.Standing = &EndStanding{N: o.positive("n")}
	case "ended":
		o.keys([]string{"case", "n"})
		a.Ended = &MarkEndReport{Case: o.word("case", markEndCases), N: o.positive("n")}
	case "removed":
		o.keys([]string{"binding_generation", "n"})
		a.Removed = &EndRemoved{BindingGeneration: o.integer("binding_generation", JSONSequenceMax), N: o.positive("n")}
	case "absent":
		o.keys(nil)
		a.Absent = true
	case "stale":
		o.keys([]string{"standing_n"})
		a.Stale = &MarkStale{StandingN: o.positive("standing_n")}
	}
	if !e.has("key") && r.failed() == nil && (a.Ended == nil || a.Ended.Case != a.Echo.Case || a.Ended.N != a.Echo.N) {
		r.fail("an end with no key is answered ended by its own case and N")
	}
	return a
}

// DecodeLaneMessage decodes a message on an owner lane.
func DecodeLaneMessage(raw []byte) (LaneMessage, error) {
	r := readMark("lane message", raw, LaneMessageMaxBytes)
	var m LaneMessage
	kind := r.form("a lane message", laneMessageKinds...)
	r.keys([]string{"v", kind})
	r.version(MarkWireVersion)
	b := r.sub(kind)
	switch kind {
	case LaneKindMarkAnswer:
		answer := b.markAnswer()
		m.MarkAnswer = &answer
	case LaneKindEndAnswer:
		answer := b.endAnswer()
		m.EndAnswer = &answer
	case LaneKindNonewaits:
		b.keys([]string{"session", "n", "order"})
		m.NoneWaits = &RoleNoneWaits{Session: b.session("session"), N: b.positive("n"), Order: b.positive("order")}
	case LaneKindWake:
		b.keys([]string{"session", "oldest_waiting_at"})
		m.Wake = &RoleWake{Session: b.session("session"), OldestWaitingAt: b.time("oldest_waiting_at")}
	case LaneKindMarkedMail:
		b.keys([]string{"session", "oldest_waiting_at"})
		m.MarkedMail = &MarkedMail{Session: b.session("session"), OldestWaitingAt: b.time("oldest_waiting_at")}
	case LaneKindMarksRestored:
		b.keys([]string{"bucket", "stream_id"})
		m.MarksRestored = &MarksRestored{Bucket: b.word("bucket", markRestoredBuckets), StreamID: b.streamIdentity("stream_id")}
	}
	if err := r.failed(); err != nil {
		return LaneMessage{}, err
	}
	return m, nil
}

func (a MarkAnswer) json() []byte {
	echo := newMarkObject().text("key", a.Echo.Key).number("binding_generation", a.Echo.BindingGeneration).number("n", a.Echo.N)
	if a.Echo.PublicationID != "" {
		echo.text("publication_id", a.Echo.PublicationID)
	}
	o := newMarkObject().text("session", a.Session).raw("echo", echo.bytes())
	if a.Applied != nil {
		o.raw("applied", newMarkObject().number("p", a.Applied.P).raw("contexts", markList(a.Applied.Contexts, func(c MarkAppliedContext) []byte {
			return newMarkObject().text("context", c.Context).number("last_below_p", c.LastBelowP).number("handled", c.Handled).bytes()
		})).bytes())
	}
	if a.Refused != nil {
		o.raw("refused", newMarkObject().text("reason", a.Refused.Reason).bytes())
	}
	if a.Stale != nil {
		o.raw("stale", a.Stale.json())
	}
	if a.Ended != nil {
		o.raw("ended", a.Ended.json())
	}
	return o.bytes()
}

func (s MarkStale) json() []byte {
	return newMarkObject().number("standing_n", s.StandingN).bytes()
}

func (e MarkEndReport) json() []byte {
	return newMarkObject().text("case", e.Case).number("n", e.N).bytes()
}

func (a EndAnswer) json() []byte {
	echo := newMarkObject()
	if a.Echo.Key != "" {
		echo.text("key", a.Echo.Key)
	}
	echo.number("binding_generation", a.Echo.BindingGeneration).number("n", a.Echo.N).text("case", a.Echo.Case)
	o := newMarkObject().text("session", a.Session).raw("echo", echo.bytes())
	if a.Standing != nil {
		o.raw("standing", newMarkObject().number("n", a.Standing.N).bytes())
	}
	if a.Ended != nil {
		o.raw("ended", a.Ended.json())
	}
	if a.Removed != nil {
		o.raw("removed", newMarkObject().number("binding_generation", a.Removed.BindingGeneration).number("n", a.Removed.N).bytes())
	}
	if a.Absent {
		o.raw("absent", []byte("{}"))
	}
	if a.Stale != nil {
		o.raw("stale", a.Stale.json())
	}
	return o.bytes()
}

// EncodeLaneMessage encodes a message on an owner lane.
func EncodeLaneMessage(m LaneMessage) ([]byte, error) {
	o := newMarkObject().number("v", MarkWireVersion)
	if m.MarkAnswer != nil {
		o.raw(LaneKindMarkAnswer, m.MarkAnswer.json())
	}
	if m.EndAnswer != nil {
		o.raw(LaneKindEndAnswer, m.EndAnswer.json())
	}
	if m.MarkedMail != nil {
		o.raw(LaneKindMarkedMail, newMarkObject().text("session", m.MarkedMail.Session).time("oldest_waiting_at", m.MarkedMail.OldestWaitingAt).bytes())
	}
	if m.MarksRestored != nil {
		o.raw(LaneKindMarksRestored, newMarkObject().text("bucket", m.MarksRestored.Bucket).text("stream_id", m.MarksRestored.StreamID).bytes())
	}
	if m.NoneWaits != nil {
		o.raw(LaneKindNonewaits, newMarkObject().text("session", m.NoneWaits.Session).number("n", m.NoneWaits.N).number("order", m.NoneWaits.Order).bytes())
	}
	if m.Wake != nil {
		o.raw(LaneKindWake, newMarkObject().text("session", m.Wake.Session).time("oldest_waiting_at", m.Wake.OldestWaitingAt).bytes())
	}
	return checked(o.bytes(), DecodeLaneMessage)
}

func (r *recordReader) markIdentities(key string, required bool) MarkIdentities {
	names := []string{"marks_stream_id", "fanout_stream_id"}
	s := r.sub(key)
	if required {
		s.keys(names)
	} else {
		s.keys(nil, names...)
	}
	var ids MarkIdentities
	if s.has("marks_stream_id") {
		ids.Marks = s.streamIdentity("marks_stream_id")
	}
	if s.has("fanout_stream_id") {
		ids.Fanout = s.streamIdentity("fanout_stream_id")
	}
	return ids
}

func (ids MarkIdentities) json() []byte {
	o := newMarkObject()
	if ids.Marks != "" {
		o.text("marks_stream_id", ids.Marks)
	}
	if ids.Fanout != "" {
		o.text("fanout_stream_id", ids.Fanout)
	}
	return o.bytes()
}

// DecodeMarkHeld decodes the value of markheld.<sid>.
func DecodeMarkHeld(raw []byte) (MarkHeld, error) {
	r := readMark("markheld key", raw, MarkHeldMaxBytes)
	r.keys([]string{"changed", "before", "after"})
	c := r.sub("changed")
	h := MarkHeld{Changed: c.form("a change", markHeldChanges...)}
	c.keys([]string{h.Changed})
	b := c.sub(h.Changed)
	switch h.Changed {
	case MarkHeldChangeMarks, MarkHeldChangeNone:
		b.keys(nil)
	case MarkHeldChangeFanout:
		b.keys([]string{"fanout_record"})
		h.FanoutRecord = b.word("fanout_record", markFanoutRecords)
	case MarkHeldChangeBoth:
		b.keys(nil, "fanout_record")
		if b.has("fanout_record") {
			h.FanoutRecord = b.word("fanout_record", markFanoutRecords)
		}
	}
	h.Before = r.markIdentities("before", false)
	h.After = r.markIdentities("after", true)
	marks := h.Before.Marks != h.After.Marks
	fanout := h.Before.Fanout != h.After.Fanout
	changesMarks := h.Changed == MarkHeldChangeMarks || h.Changed == MarkHeldChangeBoth
	changesFanout := h.Changed == MarkHeldChangeFanout || h.Changed == MarkHeldChangeBoth
	if r.failed() == nil && (marks != changesMarks || fanout != changesFanout) {
		r.fail("the identities disagree with the change")
	}
	if err := r.failed(); err != nil {
		return MarkHeld{}, err
	}
	return h, nil
}

// EncodeMarkHeld encodes the value of markheld.<sid>.
func EncodeMarkHeld(h MarkHeld) ([]byte, error) {
	change := newMarkObject()
	if h.FanoutRecord != "" {
		change.text("fanout_record", h.FanoutRecord)
	}
	changed := newMarkObject().raw(h.Changed, change.bytes()).bytes()
	return checked(newMarkObject().raw("changed", changed).raw("before", h.Before.json()).raw("after", h.After.json()).bytes(), DecodeMarkHeld)
}

// DecodeHeld decodes the value of held.<sid>, which is the empty marker alone.
func DecodeHeld(raw []byte) (Held, error) {
	if len(raw) != 0 {
		return Held{}, errors.New("native: held key: not the empty marker")
	}
	return Held{}, nil
}

// EncodeHeld encodes the value of held.<sid>: zero bytes.
func EncodeHeld(Held) ([]byte, error) {
	return []byte{}, nil
}

// DecodeIdentityRecord decodes the value of an identity record.
func DecodeIdentityRecord(raw []byte) (IdentityRecord, error) {
	r := readMark("identity record", raw, IdentityRecordMaxBytes)
	r.keys([]string{"stream_id"})
	rec := IdentityRecord{StreamID: r.streamIdentity("stream_id")}
	if err := r.failed(); err != nil {
		return IdentityRecord{}, err
	}
	return rec, nil
}

// EncodeIdentityRecord encodes the value of an identity record.
func EncodeIdentityRecord(rec IdentityRecord) ([]byte, error) {
	return checked(newMarkObject().text("stream_id", rec.StreamID).bytes(), DecodeIdentityRecord)
}

// DecodeFanoutIdentityRecord decodes the value of fanout-identity.
func DecodeFanoutIdentityRecord(raw []byte) (FanoutIdentityRecord, error) {
	r := readMark("fanout identity record", raw, FanoutIdentityRecordMaxBytes)
	r.keys([]string{"stream_id"}, "marks_stream_id")
	rec := FanoutIdentityRecord{StreamID: r.streamIdentity("stream_id")}
	if r.has("marks_stream_id") {
		rec.MarksStreamID = r.streamIdentity("marks_stream_id")
	}
	if err := r.failed(); err != nil {
		return FanoutIdentityRecord{}, err
	}
	return rec, nil
}

// EncodeFanoutIdentityRecord encodes the value of fanout-identity.
func EncodeFanoutIdentityRecord(rec FanoutIdentityRecord) ([]byte, error) {
	o := newMarkObject().text("stream_id", rec.StreamID)
	if rec.MarksStreamID != "" {
		o.text("marks_stream_id", rec.MarksStreamID)
	}
	return checked(o.bytes(), DecodeFanoutIdentityRecord)
}

// DecodeMarksReconciled decodes the value of marks-reconciled as DecodeMarkRecord does a mark's.
func DecodeMarksReconciled(raw []byte) (MarksReconciled, error) {
	return decodeMarksReconciled(readMark("marks-reconciled", raw, MarksReconciledMaxBytes))
}

// ReadMarksReconciled decodes the value of marks-reconciled as ReadMarkRecord does a mark's.
func ReadMarksReconciled(raw []byte) (MarksReconciled, error) {
	return decodeMarksReconciled(readOnlyMark("marks-reconciled", raw))
}

func decodeMarksReconciled(r *recordReader) (MarksReconciled, error) {
	r.keys([]string{"fanout_stream_id", "generation"}, "marks_stream_id")
	var m MarksReconciled
	if r.has("marks_stream_id") {
		m.MarksStreamID = r.streamIdentity("marks_stream_id")
	}
	m.FanoutStreamID = r.streamIdentity("fanout_stream_id")
	m.Generation = r.integer("generation", JSONSequenceMax)
	if err := r.failed(); err != nil {
		return MarksReconciled{}, err
	}
	return m, nil
}

// EncodeMarksReconciled encodes the value of marks-reconciled.
func EncodeMarksReconciled(m MarksReconciled) ([]byte, error) {
	o := newMarkObject()
	if m.MarksStreamID != "" {
		o.text("marks_stream_id", m.MarksStreamID)
	}
	return checked(o.text("fanout_stream_id", m.FanoutStreamID).number("generation", m.Generation).bytes(), DecodeMarksReconciled)
}

// DecodeReconcileGen decodes the value of reconcile-gen as DecodeMarkRecord does a mark's.
func DecodeReconcileGen(raw []byte) (ReconcileGen, error) {
	return decodeReconcileGen(readMark("reconcile-gen", raw, ReconcileGenMaxBytes))
}

// ReadReconcileGen decodes the value of reconcile-gen as ReadMarkRecord does a mark's.
func ReadReconcileGen(raw []byte) (ReconcileGen, error) {
	return decodeReconcileGen(readOnlyMark("reconcile-gen", raw))
}

func decodeReconcileGen(r *recordReader) (ReconcileGen, error) {
	r.keys([]string{"generation", "ended"})
	g := ReconcileGen{Generation: r.integer("generation", JSONSequenceMax), Ended: r.boolean("ended")}
	if err := r.failed(); err != nil {
		return ReconcileGen{}, err
	}
	return g, nil
}

// EncodeReconcileGen encodes the value of reconcile-gen.
func EncodeReconcileGen(g ReconcileGen) ([]byte, error) {
	return checked(newMarkObject().number("generation", g.Generation).boolean("ended", g.Ended).bytes(), DecodeReconcileGen)
}

// DecodeFanoutFence decodes the value of fanout-fence.
func DecodeFanoutFence(raw []byte) (FanoutFence, error) {
	r := readMark("fanout-fence", raw, FanoutFenceMaxBytes)
	r.keys([]string{"partition", "put_at"})
	f := FanoutFence{Partition: r.integer("partition", JSONSequenceMax), PutAt: r.time("put_at")}
	if err := r.failed(); err != nil {
		return FanoutFence{}, err
	}
	return f, nil
}

// EncodeFanoutFence encodes the value of fanout-fence.
func EncodeFanoutFence(f FanoutFence) ([]byte, error) {
	return checked(newMarkObject().number("partition", f.Partition).time("put_at", f.PutAt).bytes(), DecodeFanoutFence)
}

// DecodeWakeKeyValue decodes the value of wake-key.
func DecodeWakeKeyValue(raw []byte) (WakeKeyValue, error) {
	var v WakeKeyValue
	if len(raw) != WakeKeyValueMaxBytes {
		return v, fmt.Errorf("native: wake-key: %d bytes, not %d", len(raw), WakeKeyValueMaxBytes)
	}
	switch flag := raw[WakeKeyBytes]; flag {
	case 0, 1:
		v.FirstWakeOwed = flag == 1
	default:
		return v, fmt.Errorf("native: wake-key: a flag of %d, not 0 or 1", flag)
	}
	copy(v.Key[:], raw)
	return v, nil
}

// EncodeWakeKeyValue encodes the value of wake-key.
func EncodeWakeKeyValue(v WakeKeyValue) ([]byte, error) {
	flag := byte(0)
	if v.FirstWakeOwed {
		flag = 1
	}
	return append(v.Key[:], flag), nil
}

// DecodeMarksRepairPartition decodes the value of marks-repair.<partition>.
func DecodeMarksRepairPartition(raw []byte) (MarksRepairPartition, error) {
	r := readMark("marks-repair partition", raw, MarksRepairPartitionMaxBytes)
	r.keys([]string{"marks_stream_id", "window_start", "restored"}, "untouched")
	p := MarksRepairPartition{MarksStreamID: r.streamIdentity("marks_stream_id"), WindowStart: r.time("window_start"), Restored: r.integer("restored", JSONSequenceMax)}
	if r.has("untouched") {
		untouched := r.untouched(p.Restored)
		p.Untouched = &untouched
	}
	if err := r.failed(); err != nil {
		return MarksRepairPartition{}, err
	}
	return p, nil
}

// EncodeMarksRepairPartition encodes the value of marks-repair.<partition>.
func EncodeMarksRepairPartition(p MarksRepairPartition) ([]byte, error) {
	o := newMarkObject().text("marks_stream_id", p.MarksStreamID).time("window_start", p.WindowStart).number("restored", p.Restored)
	if p.Untouched != nil {
		o.number("untouched", *p.Untouched)
	}
	return checked(o.bytes(), DecodeMarksRepairPartition)
}

// DecodeMarksRepair decodes the value of marks-repair.
func DecodeMarksRepair(raw []byte) (MarksRepair, error) {
	r := readMark("marks-repair", raw, MarksRepairMaxBytes)
	r.keys([]string{"marks_stream_id", "restored", "untouched", "closed_at"})
	m := MarksRepair{MarksStreamID: r.streamIdentity("marks_stream_id"), Restored: r.integer("restored", JSONSequenceMax)}
	m.Untouched = r.untouched(m.Restored)
	m.ClosedAt = r.time("closed_at")
	if err := r.failed(); err != nil {
		return MarksRepair{}, err
	}
	return m, nil
}

// EncodeMarksRepair encodes the value of marks-repair.
func EncodeMarksRepair(m MarksRepair) ([]byte, error) {
	return checked(newMarkObject().text("marks_stream_id", m.MarksStreamID).number("restored", m.Restored).number("untouched", m.Untouched).time("closed_at", m.ClosedAt).bytes(), DecodeMarksRepair)
}

// DecodeMoveBackRequest decodes a move back request, refusing every op but retire.
func DecodeMoveBackRequest(raw []byte) (MoveBackRequest, error) {
	r := readMark("move back request", raw, MoveBackRequestMaxBytes)
	r.keys([]string{"op", "sid", "run_id"})
	r.word("op", moveBackOps)
	req := MoveBackRequest{Session: r.session("sid"), RunID: r.matching("run_id", moveBackRunIDPattern.MatchString, "a run id")}
	if err := r.failed(); err != nil {
		return MoveBackRequest{}, err
	}
	return req, nil
}

// EncodeMoveBackRequest encodes a move back's retire.
func EncodeMoveBackRequest(req MoveBackRequest) ([]byte, error) {
	return checked(newMarkObject().text("op", MoveBackOpRetire).text("sid", req.Session).text("run_id", req.RunID).bytes(), DecodeMoveBackRequest)
}

// DecodeMoveBackReply decodes a move back reply.
func DecodeMoveBackReply(raw []byte) (MoveBackReply, error) {
	r := readMark("move back reply", raw, MoveBackReplyMaxBytes)
	var reply MoveBackReply
	switch form := r.form("a reply", "retire", "error"); form {
	case "retire":
		r.keys([]string{form})
		reply.Retire = r.word("retire", moveBackRetireResults)
	case "error":
		r.keys([]string{form})
		if e := r.display("error", MoveBackErrorMaxBytes); e != nil {
			if *e == "" {
				r.fail("error is empty")
			}
			reply.Error = *e
		}
	}
	if err := r.failed(); err != nil {
		return MoveBackReply{}, err
	}
	return reply, nil
}

// EncodeMoveBackReply encodes a move back reply.
func EncodeMoveBackReply(reply MoveBackReply) ([]byte, error) {
	o := newMarkObject()
	if reply.Retire != "" {
		o.text("retire", reply.Retire)
	}
	if reply.Error != "" {
		o.text("error", reply.Error)
	}
	return checked(o.bytes(), DecodeMoveBackReply)
}
