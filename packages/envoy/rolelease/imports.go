package rolelease

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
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

// The final states of an import group; an open group has none.
const (
	ImportSettled ImportFinal = "settled"
	ImportExpired ImportFinal = "expired"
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
// no count bound.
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
}

// ImportCoverage is the coverage record of a role's import, stored at kcov.<generation>.<role>: the
// kept stream's identity, the first sequence the role's kept subject still held at the scan, and the
// scan's captured upper sequence.
type ImportCoverage struct {
	StreamID string
	First    uint64
	Upper    uint64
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

func importGroupKey(generation uint64, role, groupID string) string {
	return "kimp." + generationToken(generation) + "." + role + "." + groupID
}

func importCoverageKey(generation uint64, role string) string {
	return "kcov." + generationToken(generation) + "." + role
}

func parseImportGroupKey(key string) (uint64, string, string, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) < 4 || len(tokens) > 5 || tokens[0] != "kimp" {
		return 0, "", "", malformed(KindImportGroup, key, "the key is not kimp.<generation>.<role>.<group-id>")
	}
	generation, err := parseGenerationToken(KindImportGroup, key, tokens[1])
	if err != nil {
		return 0, "", "", err
	}
	role, groupID := strings.Join(tokens[2:len(tokens)-1], "."), tokens[len(tokens)-1]
	if !validRoleToken(role) {
		return 0, "", "", malformed(KindImportGroup, key, "%q is no role key", role)
	}
	if !isLowerHex(groupID, 64) {
		return 0, "", "", malformed(KindImportGroup, key, "%q is not a 64-character lowercase hex group id", groupID)
	}
	return generation, role, groupID, nil
}

func parseImportCoverageKey(key string) (uint64, string, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) < 3 || len(tokens) > 4 || tokens[0] != "kcov" {
		return 0, "", malformed(KindImportCoverage, key, "the key is not kcov.<generation>.<role>")
	}
	generation, err := parseGenerationToken(KindImportCoverage, key, tokens[1])
	if err != nil {
		return 0, "", err
	}
	role := strings.Join(tokens[2:], ".")
	if !validRoleToken(role) {
		return 0, "", malformed(KindImportCoverage, key, "%q is no role key", role)
	}
	return generation, role, nil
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
	_, role, groupID, err := parseImportGroupKey(key)
	if err != nil {
		return ImportGroup{}, err
	}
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
		group.Target = *copyFromWire(&c, "target", *wire.Target)
	}
	if c.present("outcome", wire.Outcome != nil) {
		group.Outcome = importOutcomeFromWire(&c, "outcome", *wire.Outcome)
	}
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
		if outcome.Final != ImportSettled && outcome.Final != ImportExpired {
			c.fail("member %q is %q, no final state", member+".final", outcome.Final)
		}
	}
	return outcome
}

// EncodeImportCoverage encodes the coverage record stored at key. It refuses a record that
// DecodeImportCoverage would refuse.
func EncodeImportCoverage(key string, coverage ImportCoverage) ([]byte, error) {
	data, err := encodeCanonical(importCoverageWire{StreamID: new(coverage.StreamID), First: new(coverage.First), Upper: new(coverage.Upper)})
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
	if _, _, err := parseImportCoverageKey(key); err != nil {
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
// lookup, or Failed when the lookup failed or could not decide.
type GroupRead struct {
	Group  *ImportGroup
	Failed bool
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

// KeepAgainJoin is the keep-again join's decision. A bound join names the group's canonical copy,
// original deadline and recorded outcome, which the send's admission record takes; it appends no
// copy and restarts no retention.
type KeepAgainJoin struct {
	Case     JoinCase
	Copy     StoredCopy
	Deadline time.Time
	Outcome  ImportOutcome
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
	_, ok := parseEventNumber(send.SourceEventID)
	return send.Caller.Kind == CallerDispatch && send.Source == KeepAgainSource && ok &&
		send.EventID == keepAgainEventPrefix+send.SourceEventID
}

// DecideKeepAgainJoin joins a Dispatch send whose publication id has no admission record to the
// committed import group of its pair, taking the first case of the join that applies.
func DecideKeepAgainJoin(send KeepAgainSend, read GroupRead) KeepAgainJoin {
	switch {
	case !IsKeepAgainSend(send):
		return KeepAgainJoin{Case: JoinNotKeepAgain}
	case read.Failed:
		return KeepAgainJoin{Case: JoinLookupUnavailable}
	case read.Group == nil:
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
	return KeepAgainJoin{Case: JoinBound, Copy: group.Target, Deadline: group.Deadline, Outcome: group.Outcome}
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
	if c.err == nil && !validRoleToken(r.Role) {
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
// outcome.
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

// DecidePairLookup answers a pair lookup from the read of the pair's group and the role's coverage
// record, nil when absent, unreadable or undecodable, taking the first case that applies: the
// group's recorded outcome, whatever the row's dedupe identity; unavailable for a row with no
// stream_id, a failed group read or no usable coverage; carried for a row inside the coverage;
// not_seen for a row outside it; unavailable for a row above the captured upper sequence.
func DecidePairLookup(r PairLookupRequest, group GroupRead, coverage *ImportCoverage) PairLookupAnswer {
	switch {
	case !group.Failed && group.Group != nil:
		outcome := group.Group.Outcome
		return PairLookupAnswer{Result: LookupCarried, Basis: BasisGroup, Outcome: &outcome}
	case r.StreamID == "" || group.Failed || coverage == nil:
		return PairLookupAnswer{Result: LookupUnavailable}
	case coverage.Covers(r.StreamID, r.CopySequence):
		return PairLookupAnswer{Result: LookupCarried, Basis: BasisCoverage}
	case r.StreamID != coverage.StreamID || r.CopySequence < coverage.First:
		return PairLookupAnswer{Result: LookupNotSeen}
	}
	return PairLookupAnswer{Result: LookupUnavailable}
}
