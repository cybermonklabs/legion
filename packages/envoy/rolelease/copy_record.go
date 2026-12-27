package rolelease

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// NotificationStream is the stream of the kept lanes, of the role fences and of the sender notices.
const NotificationStream = "ENVOY_NOTIFICATIONS"

// CopyState is the state of a copy's own record.
type CopyState string

// The states of a copy's record. Unread is a copy that no build could read by its deadline. Pending is one
// that is readable, or whose send record says who is owed, and whose sender is not told yet. Told is one
// that owes nothing more.
const (
	CopyUnread  CopyState = "unread"
	CopyPending CopyState = "pending"
	CopyTold    CopyState = "told"
)

// CopyRecord is a role copy's own record at copy.<generation>.<role>.<sequence>, for a copy that no
// position, floor or descriptor of the role may decide. It binds the mailbox stream's present identity,
// MailboxCopy.StreamID and not the one stored with the copy, the copy's sequence and its stored time: a
// copy that differs in one of them is another copy. Nonce is the one of the notice's id. It stays through
// every state, so a sender that is told again is told under the same id. EndedBy says what ended the debt
// and is set exactly in the state told. Whatever its state, the record grants nothing, proves nothing and
// keeps the copy from everybody.
type CopyRecord struct {
	State    CopyState
	StreamID string
	Sequence uint64
	StoredAt time.Time
	Nonce    string
	EndedBy  *DebtEnd
}

// DebtEnd names the message that ended a copy's debt. On NotificationStream it is the sender's notice, or
// the occurrence that answers in its place. On native.MailboxStream it is the copy's own marker, where
// nobody can be told.
type DebtEnd struct {
	Stream   string
	StreamID string
	Sequence uint64
}

type copyRecordWire struct {
	State    *string      `json:"state,omitzero"`
	StreamID *string      `json:"stream_id,omitzero"`
	Sequence *uint64      `json:"sequence,omitzero"`
	StoredAt *string      `json:"stored_at,omitzero"`
	Nonce    *string      `json:"nonce,omitzero"`
	EndedBy  *debtEndWire `json:"ended_by,omitzero"`
}

type debtEndWire struct {
	Stream   *string `json:"stream,omitzero"`
	StreamID *string `json:"stream_id,omitzero"`
	Sequence *uint64 `json:"sequence,omitzero"`
}

// EncodeCopyRecord encodes the record stored at key. It refuses a record that DecodeCopyRecord would
// refuse.
func EncodeCopyRecord(key string, record CopyRecord) ([]byte, error) {
	wire := copyRecordWire{
		State: new(string(record.State)), StreamID: new(record.StreamID), Sequence: new(record.Sequence),
		StoredAt: new(formatFixedTime(record.StoredAt)), Nonce: new(record.Nonce),
	}
	if e := record.EndedBy; e != nil {
		wire.EndedBy = &debtEndWire{Stream: new(e.Stream), StreamID: new(e.StreamID), Sequence: new(e.Sequence)}
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeCopyRecord(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeCopyRecord strictly decodes the record stored at key, whose sequence is its own.
func DecodeCopyRecord(key string, data []byte) (CopyRecord, error) {
	info, err := keyOf(KindCopyRecord, key)
	if err != nil {
		return CopyRecord{}, err
	}
	var wire copyRecordWire
	if err := decodeStrict(KindCopyRecord, key, data, &wire); err != nil {
		return CopyRecord{}, err
	}
	c := recordCheck{kind: KindCopyRecord, key: key}
	record := CopyRecord{
		State:    CopyState(c.text("state", wire.State)),
		StreamID: c.stream("stream_id", wire.StreamID),
		Sequence: c.counter("sequence", wire.Sequence, 1),
		StoredAt: c.time("stored_at", wire.StoredAt),
		Nonce:    c.hex("nonce", wire.Nonce, 32),
	}
	if e := wire.EndedBy; e != nil {
		record.EndedBy = &DebtEnd{
			Stream:   c.text("ended_by.stream", e.Stream),
			StreamID: c.stream("ended_by.stream_id", e.StreamID),
			Sequence: c.counter("ended_by.sequence", e.Sequence, 1),
		}
	}
	record.check(&c, info)
	if c.err != nil {
		return CopyRecord{}, c.err
	}
	return record, nil
}

func (r CopyRecord) check(c *recordCheck, key KeyInfo) {
	switch {
	case c.err != nil:
		return
	case r.State != CopyUnread && r.State != CopyPending && r.State != CopyTold:
		c.fail("member \"state\" is %q, none of %q, %q and %q", r.State, CopyUnread, CopyPending, CopyTold)
	case r.Sequence != key.Sequence:
		c.fail("member \"sequence\" is %d, and the key's sequence %d", r.Sequence, key.Sequence)
	case (r.EndedBy != nil) != (r.State == CopyTold):
		c.fail("member \"ended_by\" is set %t on a record that says %q; a told record alone has it", r.EndedBy != nil, r.State)
	case r.EndedBy == nil:
		return
	}
	switch e := r.EndedBy; {
	case e == nil, e.Stream == NotificationStream:
	case e.Stream != native.MailboxStream:
		c.fail("member \"ended_by.stream\" is %q, neither %s nor %s", e.Stream, NotificationStream, native.MailboxStream)
	case e.StreamID != r.StreamID || e.Sequence <= r.Sequence:
		c.fail("the record of the copy at %d names the marker at %d of stream %s; a copy's marker lies above it in its own stream", r.Sequence, e.Sequence, e.StreamID)
	}
}

func (r CopyRecord) kind() WriteKind {
	if r.State == CopyUnread {
		return WriteUnreadCopy
	}
	return WriteCopyRecord
}

// HeldCopyRecord is a copy's record as a listing held it.
type HeldCopyRecord struct {
	CopyRecord
	Key      string
	Revision uint64
}

// CopyRecords are the records of every copy of Role in Generation that has one, as one whole listing held
// them at Through. The zero value was never read: it answers no question, so that a caller which forgot
// the read does not take each copy for one without a record.
type CopyRecords struct {
	Generation uint64
	Role       string
	Through    uint64
	records    map[uint64]HeldCopyRecord
}

// ReadCopyRecords reads the copy records of role in generation from a whole listing that was asked for the
// role's own (RoleFilters) or for the generation's (CopyRecordFilter). A record that does not decode
// refuses the read, since it would else leave its copy to the role's positions.
func ReadCopyRecords(generation uint64, role string, listing Listing) (CopyRecords, error) {
	if generation == 0 || generation > MaxGeneration || !isRoleKeyToken(role) {
		return CopyRecords{}, fmt.Errorf("%w: role %q in generation %d", ErrInvalidRequest, role, generation)
	}
	filter := copyRecordFilter(generation, role)
	if all := CopyRecordFilter(generation); slices.Contains(listing.Filters, all) {
		filter = all
	}
	if err := listing.whole(filter); err != nil {
		return CopyRecords{}, err
	}
	out := CopyRecords{Generation: generation, Role: role, Through: listing.LastSequence, records: map[uint64]HeldCopyRecord{}}
	for _, e := range listing.Entries {
		info, err := ParseKey(e.Key)
		switch {
		case err != nil:
			return CopyRecords{}, err
		case e.Deleted || info.Kind != KindCopyRecord || info.Generation != generation || info.Role != role:
			continue
		}
		record, err := DecodeCopyRecord(e.Key, e.Value)
		if err != nil {
			return CopyRecords{}, err
		}
		out.records[info.Sequence] = HeldCopyRecord{CopyRecord: record, Key: e.Key, Revision: e.Revision}
	}
	return out, nil
}

func (r CopyRecords) read() error {
	if r.records == nil {
		return fmt.Errorf("%w: the copy records of the role were not read", ErrIncompleteEvidence)
	}
	return nil
}

// Of returns the record of c, or nil where none binds this copy: a record of its sequence with another
// stream identity or stored time is another copy's. It refuses records that were never read and a copy on
// another role's subject.
func (r CopyRecords) Of(c MailboxCopy) (*HeldCopyRecord, error) {
	if err := r.read(); err != nil {
		return nil, err
	}
	project, ok := CopyProject(c)
	if subject, err := roleMailbox(r.Role, project); !ok || err != nil || subject != c.Subject {
		return nil, fmt.Errorf("%w: the copy at %d lies on %s, and the records are of role %s", ErrInvalidRequest, c.Sequence, c.Subject, r.Role)
	}
	held, ok := r.records[c.Sequence]
	if !ok || held.StreamID != c.StreamID || !held.StoredAt.Equal(c.StoredAt) {
		return nil, nil
	}
	return &held, nil
}

// All returns every record in the order of the copies' sequences.
func (r CopyRecords) All() ([]HeldCopyRecord, error) {
	if err := r.read(); err != nil {
		return nil, err
	}
	return slices.SortedFunc(maps.Values(r.records), func(a, b HeldCopyRecord) int { return cmp.Compare(a.Sequence, b.Sequence) }), nil
}

// CopyRecordWrite describes the write of next, the record of a copy of the records' role: a create where
// its key holds none, and an update at the revision read otherwise. Its kind follows the state, so only the
// write of an unread record is refused at a full store.
func CopyRecordWrite(records CopyRecords, next CopyRecord) (KeyOp, WriteKind, error) {
	if err := records.read(); err != nil {
		return KeyOp{}, "", err
	}
	key, err := FormatKey(KeyInfo{Kind: KindCopyRecord, Generation: records.Generation, Role: records.Role, Sequence: next.Sequence})
	if err != nil {
		return KeyOp{}, "", err
	}
	value, err := EncodeCopyRecord(key, next)
	if err != nil {
		return KeyOp{}, "", err
	}
	if held, ok := records.records[next.Sequence]; ok {
		return UpdateOp(key, value, held.Revision), next.kind(), nil
	}
	return CreateOp(key, value), next.kind(), nil
}

func readRoleCopy(generation uint64, role, project string, c MailboxCopy) (string, SendRecord, error) {
	envelope, wrapper, err := DecodeStoredRoleCopy(c.Body)
	if err != nil {
		return "", SendRecord{}, err
	}
	switch {
	case wrapper.Role != role || wrapper.Project != project:
		return "", SendRecord{}, fmt.Errorf("the wrapper names role %q and project %q, and the copy lies on %s", wrapper.Role, wrapper.Project, c.Subject)
	case wrapper.PublicationID != c.PublicationID:
		return "", SendRecord{}, fmt.Errorf("the wrapper names publication %q, and the copy carries %q", wrapper.PublicationID, c.PublicationID)
	case !isStreamID(storedStreamID(c)):
		return "", SendRecord{}, fmt.Errorf("the copy's stored stream identity %q is not 32 lowercase hex characters", storedStreamID(c))
	}
	origin, originProject := headerValue(c.Headers, native.HeaderOriginSubject), headerValue(c.Headers, native.HeaderOriginProject)
	if (project == contracts.NoProject && originProject != "") || (project != contracts.NoProject && originProject != project) {
		return "", SendRecord{}, fmt.Errorf("the copy's origin project %q is not the wrapper's %q", originProject, project)
	}
	stated := native.StatedSender(envelope)
	digest, err := native.ComputePublicationDigest(stated, native.MsgIDPublicationID(wrapper.PublicationID), origin)
	if err != nil {
		return "", SendRecord{}, err
	}
	if !c.isRoleCopy(digest, wrapper.Anchor != nil) {
		return "", SendRecord{}, fmt.Errorf("the copy's id %q and digest are not those of the wrapper's publication from %q", c.MsgID, origin)
	}
	record := SendRecord{
		State: SendStored, PublicationID: wrapper.PublicationID, StatedSender: stated, SenderKind: wrapper.SenderKind,
		Route: wrapper.Route, Caller: wrapper.Caller, Role: wrapper.Role, Project: wrapper.Project, Path: PathCanonical,
		OriginSubject: origin, Copy: &StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt},
		CreatedAt: c.StoredAt, ReadUnknown: true, Anchor: wrapper.Anchor, Answer: &wrapper.Answer,
	}
	source, err := noticeSourceOf(envelope)
	if err != nil {
		return "", SendRecord{}, err
	}
	record.Source = &source
	if wrapper.SenderKind == CallerDaemon {
		var fields struct {
			Summary   string `json:"payload_summary"`
			Payload   string `json:"payload"`
			DedupeKey string `json:"dedupe_key"`
		}
		if err := json.Unmarshal(envelope, &fields); err != nil {
			return "", SendRecord{}, fmt.Errorf("the daemon's canonical envelope does not decode: %w", err)
		}
		record.Notice = &DaemonNotice{Topic: wrapper.DaemonTopic, Summary: fields.Summary, Payload: fields.Payload, DedupeKey: fields.DedupeKey}
	}
	key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: generation, IDHash: admissionIDHash(AdmissionRecord{Send: &record})})
	return key, record, err
}
