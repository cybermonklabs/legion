package rolelease

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// OccurrenceKind is how an import group's occurrence came to be stored.
type OccurrenceKind string

// An original occurrence is the message as first kept; forwards and takeovers add occurrences.
const (
	OccurrenceOriginal OccurrenceKind = "original"
	OccurrenceForward  OccurrenceKind = "forward"
	OccurrenceTakeover OccurrenceKind = "takeover"
)

// ImportOccurrence is one observed occurrence of an imported message: its kind, subject, stream
// identity, sequence and stored time, and its preserved original identities, a derived forward's
// included.
type ImportOccurrence struct {
	Kind       OccurrenceKind
	Subject    string
	StreamID   string
	Sequence   uint64
	StoredAt   time.Time
	Identities []string
}

// ImportFinal is an import group's retained final state.
type ImportFinal string

// The final states of an import group; an open group has none. Whatever ends the record that owns the
// group's copy in the serving generation writes them: its purge, a move that leaves it behind, or an
// import that joins it from an earlier generation. A lost one says that its loss owes no notice any
// more, since a record that still owes one stays.
//
// The group outlives every bound record that names it: once the owner is gone, nothing else answers
// for them. So no committed group is ever deleted, and every move of its role's lease carries it.
const (
	ImportSettled ImportFinal = "settled"
	ImportExpired ImportFinal = "expired"
	ImportLost    ImportFinal = "lost"
)

// ImportOutcome is an import group's recorded outcome: the recorded answer and the retained final
// state, empty while the group is open.
type ImportOutcome struct {
	Answer SelectedAnswer
	Final  ImportFinal
}

// ImportGroup is the committed import group of a role and one original event, stored at
// kimp.<generation>.<role>.<group-id>: the immutable equality fields, every observed occurrence,
// and the canonical target with its original deadline and recorded outcome. Its occurrences have
// no count bound. StagedBy is the activation that wrote the group before its commit ("" once the
// import is completed); the group has no effect until RoleRecord.Commits names it.
type ImportGroup struct {
	Role          string
	Source        string
	EventID       string
	SourceEventID string
	IssuedAt      int64
	Payload       string
	Summary       string
	Occurrences   []ImportOccurrence
	Target        StoredCopy
	Deadline      time.Time
	Outcome       ImportOutcome
	StagedBy      string
}

// ImportCoverage is the coverage record of a role's import, stored at kcov.<generation>.<role>: the
// kept stream's identity, the first sequence the role's kept subject still held at the scan, the
// scan's captured upper sequence, and StagedBy as an import group's.
type ImportCoverage struct {
	StreamID string
	First    uint64
	Upper    uint64
	StagedBy string
}

// Covers reports whether a row's copy at sequence of stream lies inside the coverage. It compares
// stream identities and sequences, never stream created times.
func (c ImportCoverage) Covers(stream string, sequence uint64) bool {
	return stream == c.StreamID && sequence >= c.First && sequence <= c.Upper
}

type importGroupWire struct {
	Role          *string            `json:"role,omitzero"`
	Source        *string            `json:"source,omitzero"`
	EventID       *string            `json:"event_id,omitzero"`
	SourceEventID *string            `json:"source_event_id,omitzero"`
	IssuedAt      *int64             `json:"issued_at,omitzero"`
	Payload       *string            `json:"payload,omitzero"`
	Summary       *string            `json:"summary,omitzero"`
	Occurrences   *[]occurrenceWire  `json:"occurrences,omitzero"`
	Target        *copyWire          `json:"target,omitzero"`
	Deadline      *string            `json:"deadline,omitzero"`
	Outcome       *importOutcomeWire `json:"outcome,omitzero"`
	StagedBy      *string            `json:"staged_by,omitzero"`
}

type occurrenceWire struct {
	Kind       *string   `json:"kind,omitzero"`
	Subject    *string   `json:"subject,omitzero"`
	StreamID   *string   `json:"stream_id,omitzero"`
	Sequence   *uint64   `json:"sequence,omitzero"`
	StoredAt   *string   `json:"stored_at,omitzero"`
	Identities *[]string `json:"identities,omitzero"`
}

type importOutcomeWire struct {
	Answer *answerWire `json:"answer,omitzero"`
	Final  *string     `json:"final,omitzero"`
}

type importCoverageWire struct {
	StreamID *string `json:"stream_id,omitzero"`
	First    *uint64 `json:"first_sequence,omitzero"`
	Upper    *uint64 `json:"upper_sequence,omitzero"`
	StagedBy *string `json:"staged_by,omitzero"`
}

func stageToWire(stagedBy string) *string {
	if stagedBy == "" {
		return nil
	}
	return &stagedBy
}

func stageFromWire(c *recordCheck, stagedBy *string) string {
	if stagedBy == nil {
		return ""
	}
	return c.hex("staged_by", stagedBy, 32)
}

// ImportGroupID is the group id of (role, source, eventID, sourceEventID): the lowercase hex
// SHA-256 of the four texts in that order, each preceded by its length in bytes as eight
// big-endian bytes.
func ImportGroupID(role, source, eventID, sourceEventID string) string {
	hash := sha256.New()
	for _, text := range []string{role, source, eventID, sourceEventID} {
		hash.Write(binary.BigEndian.AppendUint64(nil, uint64(len(text))))
		hash.Write([]byte(text))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// EncodeImportGroup encodes the group stored at key. It refuses a group that DecodeImportGroup
// would refuse.
func EncodeImportGroup(key string, group ImportGroup) ([]byte, error) {
	occurrences := make([]occurrenceWire, len(group.Occurrences))
	for i, o := range group.Occurrences {
		identities := slices.Clone(o.Identities)
		if identities == nil {
			identities = []string{}
		}
		occurrences[i] = occurrenceWire{
			Kind:       new(string(o.Kind)),
			Subject:    new(o.Subject),
			StreamID:   new(o.StreamID),
			Sequence:   new(o.Sequence),
			StoredAt:   new(formatFixedTime(o.StoredAt)),
			Identities: &identities,
		}
	}
	wire := importGroupWire{
		Role:          new(group.Role),
		Source:        new(group.Source),
		EventID:       new(group.EventID),
		SourceEventID: new(group.SourceEventID),
		IssuedAt:      new(group.IssuedAt),
		Payload:       new(group.Payload),
		Summary:       new(group.Summary),
		Occurrences:   &occurrences,
		Target:        copyToWire(&group.Target),
		Deadline:      new(formatFixedTime(group.Deadline)),
		Outcome:       importOutcomeToWire(group.Outcome),
		StagedBy:      stageToWire(group.StagedBy),
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeImportGroup(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeImportGroup strictly decodes the group stored at key. It refuses a group whose tuple hashes
// to another group id than its key's, or that names another role than its key.
func DecodeImportGroup(key string, data []byte) (ImportGroup, error) {
	info, err := keyOf(KindImportGroup, key)
	if err != nil {
		return ImportGroup{}, err
	}
	role, groupID := info.Role, info.GroupID
	var wire importGroupWire
	if err := decodeStrict(KindImportGroup, key, data, &wire); err != nil {
		return ImportGroup{}, err
	}
	c := recordCheck{kind: KindImportGroup, key: key}
	group := ImportGroup{
		Role:          c.text("role", wire.Role),
		Source:        c.text("source", wire.Source),
		EventID:       c.text("event_id", wire.EventID),
		SourceEventID: c.text("source_event_id", wire.SourceEventID),
		Deadline:      c.time("deadline", wire.Deadline),
	}
	if c.present("issued_at", wire.IssuedAt != nil) {
		group.IssuedAt = *wire.IssuedAt
		if group.IssuedAt < -int64(MaxCounter) || group.IssuedAt > int64(MaxCounter) {
			c.fail("member \"issued_at\" is %d, outside -(2^53-1) to 2^53-1", group.IssuedAt)
		}
	}
	if c.present("payload", wire.Payload != nil) && c.present("summary", wire.Summary != nil) {
		group.Payload, group.Summary = *wire.Payload, *wire.Summary
	}
	if c.present("target", wire.Target != nil) {
		group.Target = *copyFromWire(&c, "target", *wire.Target, keepAbsent)
	}
	if c.present("outcome", wire.Outcome != nil) {
		group.Outcome = importOutcomeFromWire(&c, "outcome", *wire.Outcome)
		if group.Outcome.Answer.Outcome == OutcomeRefused && group.Outcome.Final == "" {
			c.fail("a group that is refused as lost holds no final state")
		}
	}
	group.StagedBy = stageFromWire(&c, wire.StagedBy)
	if c.present("occurrences", wire.Occurrences != nil) {
		if len(*wire.Occurrences) == 0 {
			c.fail("member \"occurrences\" is empty")
		}
		for i, w := range *wire.Occurrences {
			member := "occurrences." + strconv.Itoa(i)
			o := ImportOccurrence{
				Kind:     OccurrenceKind(c.text(member+".kind", w.Kind)),
				Subject:  c.text(member+".subject", w.Subject),
				StreamID: c.stream(member+".stream_id", w.StreamID),
				Sequence: c.counter(member+".sequence", w.Sequence, 1),
				StoredAt: c.time(member+".stored_at", w.StoredAt),
			}
			if !slices.Contains([]OccurrenceKind{OccurrenceOriginal, OccurrenceForward, OccurrenceTakeover}, o.Kind) {
				c.fail("member %q is %q, no occurrence kind", member+".kind", o.Kind)
			}
			if c.present(member+".identities", w.Identities != nil) {
				if len(*w.Identities) == 0 {
					c.fail("member %q is empty", member+".identities")
				}
				for _, identity := range *w.Identities {
					c.text(member+".identities", &identity)
				}
				o.Identities = *w.Identities
			}
			group.Occurrences = append(group.Occurrences, o)
		}
	}
	switch {
	case c.err != nil:
	case group.Role != role:
		c.fail("member \"role\" is %q, and the key's role %q", group.Role, role)
	case ImportGroupID(group.Role, group.Source, group.EventID, group.SourceEventID) != groupID:
		c.fail("the group's (role, source, event id, source event id) hashes to another group id than the key's")
	}
	if c.err != nil {
		return ImportGroup{}, c.err
	}
	return group, nil
}

func importOutcomeToWire(outcome ImportOutcome) *importOutcomeWire {
	wire := &importOutcomeWire{Answer: answerToWire(&outcome.Answer)}
	if outcome.Final != "" {
		wire.Final = new(string(outcome.Final))
	}
	return wire
}

func importOutcomeFromWire(c *recordCheck, member string, w importOutcomeWire) ImportOutcome {
	var outcome ImportOutcome
	if c.present(member+".answer", w.Answer != nil) {
		outcome.Answer = *answerFromWire(c, member+".answer", *w.Answer)
	}
	if w.Final != nil {
		outcome.Final = ImportFinal(c.text(member+".final", w.Final))
		if outcome.Final != ImportSettled && outcome.Final != ImportExpired && outcome.Final != ImportLost {
			c.fail("member %q is %q, no final state", member+".final", outcome.Final)
		}
	}
	switch refused := outcome.Answer.Outcome == OutcomeRefused; {
	case refused && outcome.Answer.Reason != ReasonLost:
		c.fail("member %q is refused with the reason %q, and a send that owns a copy is refused only as lost", member+".answer", outcome.Answer.Reason)
	case outcome.Final != "" && refused != (outcome.Final == ImportLost):
		c.fail("member %q is %q beside the answer %q, and a lost group alone is refused", member+".final", outcome.Final, outcome.Answer.Outcome)
	}
	return outcome
}

// EncodeImportCoverage encodes the coverage record stored at key. It refuses a record that
// DecodeImportCoverage would refuse.
func EncodeImportCoverage(key string, coverage ImportCoverage) ([]byte, error) {
	data, err := encodeCanonical(importCoverageWire{StreamID: new(coverage.StreamID), First: new(coverage.First), Upper: new(coverage.Upper), StagedBy: stageToWire(coverage.StagedBy)})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeImportCoverage(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeImportCoverage strictly decodes the coverage record stored at key.
func DecodeImportCoverage(key string, data []byte) (ImportCoverage, error) {
	if _, err := keyOf(KindImportCoverage, key); err != nil {
		return ImportCoverage{}, err
	}
	var wire importCoverageWire
	if err := decodeStrict(KindImportCoverage, key, data, &wire); err != nil {
		return ImportCoverage{}, err
	}
	c := recordCheck{kind: KindImportCoverage, key: key}
	coverage := ImportCoverage{
		StreamID: c.stream("stream_id", wire.StreamID),
		First:    c.counter("first_sequence", wire.First, 1),
		Upper:    c.counter("upper_sequence", wire.Upper, 0),
		StagedBy: stageFromWire(&c, wire.StagedBy),
	}
	if c.err == nil && coverage.First > coverage.Upper+1 {
		c.fail("the first held sequence %d lies above the captured upper sequence %d and the next", coverage.First, coverage.Upper)
	}
	if c.err != nil {
		return ImportCoverage{}, c.err
	}
	return coverage, nil
}

// KeepAgainSource is the envelope source of a Dispatch send that the keep-again join takes.
const KeepAgainSource = "dispatch"

const keepAgainEventPrefix = "dispatch-"

// KeepAgainSend is the send that the keep-again join takes: its verified sending caller, role,
// envelope equality fields and incoming original dedupe identity.
type KeepAgainSend struct {
	Caller        SendingCaller
	Role          string
	Source        string
	EventID       string
	SourceEventID string
	IssuedAt      int64
	Payload       string
	Summary       string
	DedupeKey     string
}

// GroupRead is a lookup of the import group of one pair: the group, or none after a complete
// lookup, or Failed when the lookup failed or could not decide. Lease is the role's lease, read
// before it. Owner is what ReadGroupOwner gave for the group, with its notice, and only a pair
// lookup's answer needs it.
type GroupRead struct {
	Group  *ImportGroup
	Failed bool
	Lease  RoleRecord
	Owner  OwnerRead
}

// JoinCase names the case of the keep-again join that applies to a send.
type JoinCase string

// JoinNotKeepAgain is a send that is not a keep-again send of Dispatch's verified caller, which
// takes the ordinary decision; JoinLookupUnavailable a group lookup that failed or could not
// decide; JoinBound a matching group; JoinMismatch a group that differs or in which no occurrence
// holds the dedupe identity; JoinNoGroup a complete lookup that found no group, after which the
// ordinary canonical decision applies.
const (
	JoinNotKeepAgain      JoinCase = "not_keep_again"
	JoinLookupUnavailable JoinCase = "lookup_unavailable"
	JoinBound             JoinCase = "bound"
	JoinMismatch          JoinCase = "mismatch"
	JoinNoGroup           JoinCase = "no_group"
)

// KeepAgainJoin is the keep-again join's decision. A bound join names the group's canonical copy and
// original deadline; it appends no copy and restarts no retention, and AdmitJoined records it. It
// names no outcome, because the group's recorded one can be older than a loss (SendLookup.Owner).
// Group is the key that JoinKeepAgain read, and Read what it held.
type KeepAgainJoin struct {
	Case     JoinCase
	Copy     StoredCopy
	Deadline time.Time
	Group    string
	Read     Entry
}

// Unavailable reports whether the send answers unavailable and records nothing.
func (j KeepAgainJoin) Unavailable() bool {
	return j.Case == JoinLookupUnavailable || j.Case == JoinMismatch
}

// Ordinary reports whether the ordinary canonical SEND decision applies to the send.
func (j KeepAgainJoin) Ordinary() bool { return j.Case == JoinNotKeepAgain || j.Case == JoinNoGroup }

// IsKeepAgainSend reports whether send is a keep-again send: from Dispatch's verified caller, with
// source dispatch, EventID dispatch-N and SourceEventID the canonical decimal N of a positive int64.
func IsKeepAgainSend(send KeepAgainSend) bool {
	return send.Caller.Kind == CallerDispatch && isKeepAgainPair(send.Source, send.EventID, send.SourceEventID)
}

func isKeepAgainPair(source, eventID, sourceEventID string) bool {
	_, ok := parseEventNumber(sourceEventID)
	return source == KeepAgainSource && ok && eventID == keepAgainEventPrefix+sourceEventID
}

// DecideKeepAgainJoin joins a Dispatch send whose publication id has no admission record to the
// committed import group of its pair, taking the first case of the join that applies. While an undecided
// mark stands no lookup decides, since the role can still get another lease than the one read.
func DecideKeepAgainJoin(send KeepAgainSend, read GroupRead) KeepAgainJoin {
	switch {
	case !IsKeepAgainSend(send):
		return KeepAgainJoin{Case: JoinNotKeepAgain}
	case read.Failed || read.Lease.Lease.Undecided != nil:
		return KeepAgainJoin{Case: JoinLookupUnavailable}
	case read.Group == nil || read.Group.StagedBy != "" && !read.Lease.Commits(read.Group.StagedBy):
		return KeepAgainJoin{Case: JoinNoGroup}
	}
	group := read.Group
	same := group.Role == send.Role && group.Source == send.Source && group.EventID == send.EventID &&
		group.SourceEventID == send.SourceEventID && group.IssuedAt == send.IssuedAt &&
		group.Payload == send.Payload && group.Summary == send.Summary
	held := slices.ContainsFunc(group.Occurrences, func(o ImportOccurrence) bool {
		return slices.Contains(o.Identities, send.DedupeKey)
	})
	if !same || !held {
		return KeepAgainJoin{Case: JoinMismatch}
	}
	return KeepAgainJoin{Case: JoinBound, Copy: group.Target, Deadline: group.Deadline}
}

// JoinKeepAgain takes the keep-again join of a send that lookup shows new, and returns lookup with
// the decision, and for a bound join with the Owner that the group answers from. It reads the group
// of the send's pair after the lease that lookup followed, by the rule of FindAdmission: a group that
// counts as absent on an older reading is ErrReadBehind. A lookup that followed an undecided role's lease
// shows no send new.
func JoinKeepAgain(ctx context.Context, bucket Bucket, lookup SendLookup, send KeepAgainSend) (SendLookup, error) {
	if lookup.Step != LookupNew || lookup.Lease.Lease.Undecided != nil {
		return SendLookup{}, fmt.Errorf("%w: it found %q, and the role is undecided: %t", ErrLookupUnbound, lookup.Step, lookup.Lease.Lease.Undecided != nil)
	}
	if !IsKeepAgainSend(send) {
		lookup.Join = &KeepAgainJoin{Case: JoinNotKeepAgain}
		return lookup, nil
	}
	info, err := keyOf(KindAdmission, lookup.Key)
	if err != nil {
		return SendLookup{}, err
	}
	key, err := keepAgainGroupKey(info.Generation, send.Role, send.EventID, send.SourceEventID)
	if err != nil {
		return SendLookup{}, err
	}
	read, held, err := leaderRead(ctx, bucket, key)
	if err != nil {
		return SendLookup{}, err
	}
	group := GroupRead{Lease: lookup.Lease}
	if held {
		decoded, err := DecodeImportGroup(key, read.Value)
		if err != nil {
			return SendLookup{}, err
		}
		group.Group = &decoded
	}
	join := DecideKeepAgainJoin(send, group)
	if join.Case == JoinNoGroup {
		if err := reflects(read, lookup.Lease.Revision); err != nil {
			return SendLookup{}, err
		}
	}
	join.Group, join.Read = key, read
	if join.Case == JoinBound {
		if lookup.Owner, err = ReadGroupOwner(ctx, bucket, lookup.Lease, *group.Group); err != nil {
			return SendLookup{}, err
		}
	}
	lookup.Join = &join
	return lookup, nil
}

func keepAgainGroupKey(generation uint64, role, eventID, sourceEventID string) (string, error) {
	return FormatKey(KeyInfo{Kind: KindImportGroup, Generation: generation, Role: role, GroupID: ImportGroupID(role, KeepAgainSource, eventID, sourceEventID)})
}

func parseEventNumber(text string) (int64, bool) {
	if text == "" || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil && strconv.FormatInt(n, 10) == text
}

// PairLookupRequest is the pair lookup of a pending Dispatch row: its role, its dedupe identity,
// its event_id, a positive int64, its stream_id, empty when the row has none, and its
// copy_sequence.
type PairLookupRequest struct {
	Role         string
	DedupeKey    string
	EventID      int64
	StreamID     string
	CopySequence uint64
}

// GroupID is the group id of the request's pair: its role, source dispatch, EventID dispatch-N and
// SourceEventID N.
func (r PairLookupRequest) GroupID() string {
	n := strconv.FormatInt(r.EventID, 10)
	return ImportGroupID(r.Role, KeepAgainSource, keepAgainEventPrefix+n, n)
}

// PairLookupResult is a pair lookup's answer.
type PairLookupResult string

// The answers of a pair lookup.
const (
	LookupCarried     PairLookupResult = "carried"
	LookupNotSeen     PairLookupResult = "not_seen"
	LookupUnavailable PairLookupResult = "unavailable"
)

// PairLookupBasis is what a carried answer rests on.
type PairLookupBasis string

// A carried answer rests on the pair's import group, with its recorded outcome, or on the role's
// coverage record.
const (
	BasisGroup    PairLookupBasis = "group"
	BasisCoverage PairLookupBasis = "coverage"
)

// PairLookupAnswer is the answer of a pair lookup: carried with basis group and the group's
// recorded outcome, carried with basis coverage, not_seen, or unavailable.
type PairLookupAnswer struct {
	Result  PairLookupResult
	Basis   PairLookupBasis
	Outcome *ImportOutcome
}

type pairLookupRequestWire struct {
	Role         *string `json:"role,omitzero"`
	DedupeKey    *string `json:"dedupe_key,omitzero"`
	EventID      *string `json:"event_id,omitzero"`
	StreamID     *string `json:"stream_id,omitzero"`
	CopySequence *uint64 `json:"copy_sequence,omitzero"`
}

type pairLookupAnswerWire struct {
	Answer  *string            `json:"answer,omitzero"`
	Basis   *string            `json:"basis,omitzero"`
	Outcome *importOutcomeWire `json:"outcome,omitzero"`
}

// EncodePairLookupRequest encodes a pair lookup request. It refuses a request that
// DecodePairLookupRequest would refuse.
func EncodePairLookupRequest(r PairLookupRequest) ([]byte, error) {
	wire := pairLookupRequestWire{
		Role:         new(r.Role),
		DedupeKey:    new(r.DedupeKey),
		EventID:      new(strconv.FormatInt(r.EventID, 10)),
		CopySequence: new(r.CopySequence),
	}
	if r.StreamID != "" {
		wire.StreamID = new(r.StreamID)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodePairLookupRequest(data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodePairLookupRequest strictly decodes a pair lookup request: event_id is a positive int64 in
// canonical decimal text, and a present stream_id is 32 lowercase hex characters.
func DecodePairLookupRequest(data []byte) (PairLookupRequest, error) {
	var wire pairLookupRequestWire
	if err := decodeStrict(KindImportGroup, "", data, &wire); err != nil {
		return PairLookupRequest{}, err
	}
	c := recordCheck{kind: KindImportGroup}
	r := PairLookupRequest{
		Role:         c.text("role", wire.Role),
		DedupeKey:    c.text("dedupe_key", wire.DedupeKey),
		CopySequence: c.counter("copy_sequence", wire.CopySequence, 0),
	}
	if c.present("event_id", wire.EventID != nil) {
		n, ok := parseEventNumber(*wire.EventID)
		if !ok {
			c.fail("member \"event_id\" is %q, not a positive int64 in canonical decimal text", *wire.EventID)
		}
		r.EventID = n
	}
	if wire.StreamID != nil {
		r.StreamID = c.stream("stream_id", wire.StreamID)
	}
	if c.err == nil && !isRoleKeyToken(r.Role) {
		c.fail("member \"role\" is %q, no role key", r.Role)
	}
	if c.err != nil {
		return PairLookupRequest{}, c.err
	}
	return r, nil
}

// EncodePairLookupAnswer encodes a pair lookup answer. It refuses an answer that
// DecodePairLookupAnswer would refuse.
func EncodePairLookupAnswer(a PairLookupAnswer) ([]byte, error) {
	wire := pairLookupAnswerWire{Answer: new(string(a.Result))}
	if a.Basis != "" {
		wire.Basis = new(string(a.Basis))
	}
	if a.Outcome != nil {
		wire.Outcome = importOutcomeToWire(*a.Outcome)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodePairLookupAnswer(data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodePairLookupAnswer strictly decodes a pair lookup answer. It refuses any form but the four,
// any other basis, a recorded outcome with basis coverage, and basis group without its recorded
// outcome. The final state lost is a stored group's alone: here the answer refused with the reason
// lost says it.
func DecodePairLookupAnswer(data []byte) (PairLookupAnswer, error) {
	var wire pairLookupAnswerWire
	if err := decodeStrict(KindImportGroup, "", data, &wire); err != nil {
		return PairLookupAnswer{}, err
	}
	c := recordCheck{kind: KindImportGroup}
	a := PairLookupAnswer{Result: PairLookupResult(c.text("answer", wire.Answer))}
	if wire.Basis != nil {
		a.Basis = PairLookupBasis(c.text("basis", wire.Basis))
	}
	if wire.Outcome != nil {
		outcome := importOutcomeFromWire(&c, "outcome", *wire.Outcome)
		a.Outcome = &outcome
	}
	switch {
	case c.err != nil:
	case a.Result == LookupCarried && a.Basis == BasisGroup:
		if a.Outcome == nil {
			c.fail("a carried answer on basis group holds the group's recorded outcome")
		} else if a.Outcome.Final == ImportLost {
			c.fail("member \"outcome.final\" is %q, no final state of a pair lookup answer", ImportLost)
		}
	case a.Result == LookupCarried && a.Basis == BasisCoverage:
		if a.Outcome != nil {
			c.fail("a carried answer on basis coverage holds no recorded outcome")
		}
	case a.Result == LookupCarried:
		c.fail("member \"basis\" is %q, not group or coverage", a.Basis)
	case a.Result == LookupNotSeen || a.Result == LookupUnavailable:
		if a.Basis != "" || a.Outcome != nil {
			c.fail("a %s answer holds no basis and no outcome", a.Result)
		}
	default:
		c.fail("member \"answer\" is %q, no pair lookup answer", a.Result)
	}
	if c.err != nil {
		return PairLookupAnswer{}, c.err
	}
	return a, nil
}

// DecidePairLookup answers a pair lookup from the read of the pair's group with its owner and the
// role's coverage record, nil when absent, unreadable or undecodable, taking the first case that
// applies: unavailable while an undecided mark stands; what the group's owner answers now, whatever the
// row's dedupe identity, and unavailable
// while it gives no answer; unavailable for a row with no stream_id, a failed group read or no usable
// coverage; carried for a row inside the coverage; not_seen for a row outside it; unavailable for a
// row above the captured upper sequence.
func DecidePairLookup(r PairLookupRequest, group GroupRead, coverage *ImportCoverage) PairLookupAnswer {
	if group.Lease.Lease.Undecided != nil {
		return PairLookupAnswer{Result: LookupUnavailable}
	}
	if group.Group != nil && group.Group.StagedBy != "" && !group.Lease.Commits(group.Group.StagedBy) {
		group.Group = nil
	}
	if coverage != nil && coverage.StagedBy != "" && !group.Lease.Commits(coverage.StagedBy) {
		coverage = nil
	}
	switch {
	case !group.Failed && group.Group != nil:
		return group.answer()
	case r.StreamID == "" || group.Failed || coverage == nil:
		return PairLookupAnswer{Result: LookupUnavailable}
	case coverage.Covers(r.StreamID, r.CopySequence):
		return PairLookupAnswer{Result: LookupCarried, Basis: BasisCoverage}
	case r.StreamID != coverage.StreamID || r.CopySequence < coverage.First:
		return PairLookupAnswer{Result: LookupNotSeen}
	}
	return PairLookupAnswer{Result: LookupUnavailable}
}

func (g GroupRead) answer() PairLookupAnswer {
	s, _ := g.Owner.situation(g.Lease)
	if s.Condition == ConditionPending {
		return PairLookupAnswer{Result: LookupUnavailable}
	}
	outcome := ImportOutcome{Answer: SelectedAnswer{Outcome: Outcome(s.Condition), Reason: s.Reason, Holder: s.Holder}}
	switch owner := g.Owner.Send; {
	case s.Condition == ConditionRefused:
	case owner == nil:
		outcome.Final = g.Owner.Group.Outcome.Final
	case owner.State == SendSettled:
		outcome.Final = owner.finalOutcome().Final
	}
	return PairLookupAnswer{Result: LookupCarried, Basis: BasisGroup, Outcome: &outcome}
}
