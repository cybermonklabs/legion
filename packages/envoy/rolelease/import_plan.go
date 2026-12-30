package rolelease

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ImportExclusion is exact old-path evidence that excludes one genuine occurrence from import.
type ImportExclusion string

// ImportWithdrawn excludes one verified withdrawn forward; ImportEnded excludes one ended kept copy.
const (
	ImportWithdrawn ImportExclusion = "withdrawn"
	ImportEnded     ImportExclusion = "ended"
)

// ImportCandidate is one scanned message with its recovered sender key and genuine send inputs.
type ImportCandidate struct {
	Evidence  ImportEvidence
	SenderKey string
	Send      SendRecord
}

// ImportPlanInput supplies complete retained records and copies for one role's import scan by
// ActivationID: Copies is one mailbox read, markers included, and Records is whole for the role
// (RoleFilters). Lease is read again for each plan and holds the activation, as Activating or as its
// pending import. Restored is a recovery's import into a lease that a restore brought back, which names no
// activation of the recovery yet: the recovery's pin shows that it stands. Fence is the place of a
// recovery's own fence, which its guard does not name. A move's is the one that its quiesced lease
// acknowledges, whatever Fence says.
type ImportPlanInput struct {
	Generation   uint64
	ActivationID string
	Lease        RoleRecord
	Restored     bool
	Fence        StreamPosition
	Candidates   []ImportCandidate
	Records      Listing
	Copies       []MailboxCopy
}

// PlannedImport is one original's import by ActivationID, under a retained record's or copy's
// publication id or else a collision-safe one. A joined loss with no Copy requires neither a group nor
// retirement, even if Original survives.
//
// Target is the stored copy that the import binds, nil where it stores its own (Copy). A stored copy is
// taken only under the import's own activation id, where a crash came between the copy and its record,
// or where a record staged in this generation names it. A loss of the bucket takes with the records the
// claim that keeps a late delete off a copy, so a copy that only an earlier generation knew is never
// taken, and nobody receives it.
//
// Predecessor is the last sequence of the copy's mailbox subject in the read that planned the import, or
// of the pass's own last store there (After). A copy that is refused for it shows a plan that is over:
// another activation may have stored this message since, so the caller plans again from a new read, of
// the lease too, and never replaces Predecessor alone. PlanImports refuses where the activation has
// ended, and the import is then over with nothing stored.
//
// Fence is the place of the activation's own fence, which the copy's anchor names.
type PlannedImport struct {
	Candidate     ImportCandidate
	ActivationID  string
	Fence         StreamPosition
	PublicationID string
	Key           string
	Predecessor   uint64
	Join          bool
	Existing      *SendRecord
	Target        *StoredCopy
	Group         *ImportGroup
}

// ImportPositionID identifies the exact retained source position when no sender key is available.
func ImportPositionID(anchor ImportAnchor) string {
	return "role-import:" + anchor.StreamID + ":" + strconv.FormatUint(anchor.Sequence, 10)
}

func importOccurrences(e ImportEvidence) (ImportFields, ImportOccurrence, []ImportOccurrence, error) {
	if !isRoleKeyToken(e.Role) || !isRecordText(e.EventID) || len(e.Occurrences) == 0 {
		return ImportFields{}, ImportOccurrence{}, nil, ErrUnusableIdentity
	}
	fields, first := e.Occurrences[0].Fields, e.Occurrences[0].ImportOccurrence
	occurrences := make([]ImportOccurrence, 0, len(e.Occurrences))
	eligible := false
	for i, o := range e.Occurrences {
		switch {
		case o.StoredAt.IsZero():
			return ImportFields{}, ImportOccurrence{}, nil, fmt.Errorf("%w: occurrence %d", ErrMissingTimeEvidence, i)
		case !isStreamID(o.StreamID) || o.Sequence == 0 || o.Sequence > MaxCounter || !isRecordText(o.Subject):
			return ImportFields{}, ImportOccurrence{}, nil, ErrUnusableIdentity
		case len(o.Identities) == 0 || slices.ContainsFunc(o.Identities, func(id string) bool { return !isRecordText(id) }):
			return ImportFields{}, ImportOccurrence{}, nil, ErrUnusableIdentity
		case o.Kind != OccurrenceOriginal && o.Kind != OccurrenceForward && o.Kind != OccurrenceTakeover:
			return ImportFields{}, ImportOccurrence{}, nil, ErrUnusableIdentity
		case o.Fields != fields:
			return ImportFields{}, ImportOccurrence{}, nil, ErrImmutableConflict
		case o.Kind != OccurrenceForward && !o.EndRead:
			return ImportFields{}, ImportOccurrence{}, nil, fmt.Errorf("%w: occurrence %d has no complete exact end read", ErrIncompleteEvidence, i)
		case o.Left == ImportWithdrawn && o.Kind != OccurrenceForward:
			return ImportFields{}, ImportOccurrence{}, nil, ErrIncompleteEvidence
		case o.Left == ImportEnded && (o.Kind == OccurrenceForward || !o.EndRead || o.EndSequence == 0 || o.EndSequence > MaxCounter):
			return ImportFields{}, ImportOccurrence{}, nil, ErrIncompleteEvidence
		case o.Left != "" && o.Left != ImportWithdrawn && o.Left != ImportEnded:
			return ImportFields{}, ImportOccurrence{}, nil, ErrIncompleteEvidence
		case !o.DeliveryRead && o.DeliverySequence != 0 || o.DeliverySequence > MaxCounter:
			return ImportFields{}, ImportOccurrence{}, nil, ErrIncompleteEvidence
		}
		eligible = eligible || o.Left == ""
		if o.StoredAt.Before(first.StoredAt) || o.StoredAt.Equal(first.StoredAt) && o.Sequence < first.Sequence {
			first = o.ImportOccurrence
		}
		occurrences = append(occurrences, o.ImportOccurrence)
	}
	if !eligible {
		return fields, first, occurrences, ErrNoImportOccurrence
	}
	return fields, first, occurrences, nil
}

func occurrenceAnchor(o ImportOccurrence, a ImportAnchor) bool {
	return o.Sequence == a.Sequence && o.StoredAt.Equal(a.StoredAt)
}

func candidateAnchor(e ImportEvidence, a *ImportAnchor) bool {
	return a != nil && slices.ContainsFunc(e.Occurrences, func(o ImportedOccurrence) bool {
		return occurrenceAnchor(o.ImportOccurrence, *a)
	})
}

func sameImportGroup(e ImportEvidence, g ImportGroup) bool {
	if len(e.Occurrences) == 0 {
		return false
	}
	f := e.Occurrences[0].Fields
	return e.Role == g.Role && e.EventID == g.EventID && f.Source == g.Source && f.SourceEventID == g.SourceEventID
}

func sameImportFields(e ImportEvidence, g ImportGroup) bool {
	f := e.Occurrences[0].Fields
	return sameImportGroup(e, g) && f.IssuedAt == g.IssuedAt && f.Payload == g.Payload && f.Summary == g.Summary
}

// ImportRecordEffective reports whether a retained SEND has authority under the role's lease.
// A retained loss is final even when it arose from a provisional stage.
func ImportRecordEffective(lease RoleRecord, send SendRecord) bool {
	if send.Decision != nil && send.Decision.Reason == NoticeLost {
		return true
	}
	if send.StagedBy != "" {
		return lease.Commits(send.StagedBy)
	}
	return !send.StageDebt
}

type importRetainedSend struct {
	key        string
	send       SendRecord
	generation uint64
	orphan     bool
}

type importRetained struct {
	records  []importRetainedSend
	groups   []ImportGroup
	excluded map[uint64]bool
}

func readImportRetained(in ImportPlanInput) (importRetained, error) {
	lease, err := keyOf(KindLease, in.Lease.Key)
	if err != nil {
		return importRetained{}, err
	}
	copied, err := ReadCopyRecords(in.Generation, lease.Role, in.Records)
	if err != nil {
		return importRetained{}, err
	}
	held, present := importRetained{excluded: map[uint64]bool{}}, map[string]bool{}
	for _, entry := range in.Records.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return importRetained{}, err
		}
		if entry.Deleted || info.Generation > in.Generation {
			continue
		}
		switch info.Kind {
		case KindAdmission:
			r, err := DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return importRetained{}, err
			}
			if info.Generation < in.Generation && (r.Send == nil || r.Send.StagedBy != "" || r.Send.StageDebt) {
				continue
			}
			present[entry.Key] = true
			if r.Send != nil {
				held.records = append(held.records, importRetainedSend{key: entry.Key, send: *r.Send, generation: info.Generation})
			}
		case KindIndex:
			if info.Generation != in.Generation || info.Role != lease.Role {
				continue
			}
			index, err := DecodeIndexEntry(entry.Key, entry.Value)
			if err != nil {
				return importRetained{}, err
			}
			held.excluded[info.Sequence] = index.Disposed
		case KindImportGroup:
			if info.Generation != in.Generation {
				continue
			}
			g, err := DecodeImportGroup(entry.Key, entry.Value)
			if err != nil {
				return importRetained{}, err
			}
			held.groups = append(held.groups, g)
		}
	}
	for _, copy := range in.Copies {
		project, ok := copyProjectOf(lease.Role, copy)
		if !ok {
			continue
		}
		switch own, err := copied.Of(copy); {
		case err != nil:
			return importRetained{}, err
		case own != nil:
			held.excluded[copy.Sequence] = true
			continue
		}
		key, send, err := readRoleCopy(in.Generation, lease.Role, project, copy)
		if err != nil {
			return importRetained{}, err
		}
		if !present[key] {
			held.records = append(held.records, importRetainedSend{key: key, send: send, generation: in.Generation, orphan: true})
		}
	}
	slices.SortStableFunc(held.records, func(a, b importRetainedSend) int {
		aEffective, bEffective := importRetainedEffective(in, a), importRetainedEffective(in, b)
		if aEffective != bEffective {
			if aEffective {
				return -1
			}
			return 1
		}
		if a.orphan != b.orphan {
			if a.orphan {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.generation, a.generation)
	})
	return held, nil
}

func importRetainedEffective(in ImportPlanInput, r importRetainedSend) bool {
	if r.orphan {
		return r.send.Anchor == nil
	}
	return ImportRecordEffective(in.Lease, r.send)
}

func importAssociated(c ImportCandidate, send SendRecord, group *ImportGroup) bool {
	if send.Role != c.Evidence.Role || send.Path == PathAction && !send.Converted {
		return false
	}
	if candidateAnchor(c.Evidence, send.Anchor) {
		return true
	}
	if original := send.OriginalCopy(); group != nil && original != nil && original.same(group.Target) {
		return true
	}
	if c.SenderKey != send.PublicationID || send.StatedSender != c.Send.StatedSender {
		return false
	}
	source, err := send.NoticeInputs()
	f := c.Evidence.Occurrences[0].Fields
	return err == nil && source.EventID == c.Evidence.EventID && source.Source == f.Source && source.SourceEventID == f.SourceEventID
}

func originalStands(lanes []ImportCandidate, send SendRecord) (bool, error) {
	for _, c := range lanes {
		_, _, _, err := importOccurrences(c.Evidence)
		if errors.Is(err, ErrNoImportOccurrence) {
			continue
		}
		if err != nil {
			return false, err
		}
		if importAssociated(c, send, nil) {
			return true, nil
		}
	}
	return false, nil
}

func importTakes(activation string, copy MailboxCopy, staged *SendRecord) bool {
	if _, stored, ok := native.ParseRoleCopyMsgID(copy.MsgID); ok && stored == activation {
		return true
	}
	return staged != nil && staged.StagedBy != "" && importNames(*staged, copy)
}

func importNames(send SendRecord, copy MailboxCopy) bool {
	original := send.OriginalCopy()
	return original != nil && importCopyAt([]MailboxCopy{copy}, *original) != nil
}

func importTarget(in ImportPlanInput, p PlannedImport, excluded map[uint64]bool) *StoredCopy {
	if p.Join {
		if original := p.Existing.OriginalCopy(); original != nil {
			return original
		}
		return p.Existing.Copy
	}
	send := p.Candidate.Send
	var target *StoredCopy
	for _, c := range in.Copies {
		project, ok := copyProjectOf(send.Role, c)
		if !ok || project != send.Project || c.PublicationID != p.PublicationID || excluded[c.Sequence] ||
			importPassed(in.Lease, project, c.Sequence) || !importTakes(in.ActivationID, c, p.Existing) {
			continue
		}
		if target == nil || p.Existing != nil && importNames(*p.Existing, c) {
			target = &StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt}
		}
	}
	return target
}

func (in ImportPlanInput) fence() StreamPosition {
	if a := in.Lease.Lease.Activating; a != nil && a.Quiesced != nil {
		return a.Quiesced.FenceAck
	}
	return in.Fence
}

// PlanImports selects retained associations before allocating sender-key collision identities. A copy with
// a record of its own (CopyRecord) reaches nobody, whatever that record says: no plan reads it, joins it or
// binds it, and an original of its message is imported as a copy of its own.
func PlanImports(in ImportPlanInput) ([]PlannedImport, error) {
	if in.Generation == 0 || !isNonce(in.ActivationID) {
		return nil, ErrInvalidRequest
	}
	activating := in.Lease.Lease.Activating
	stands := activating != nil && activating.ActivationID == in.ActivationID || in.Lease.Commits(in.ActivationID) || in.Restored && in.Lease.Authority() != nil
	if !stands {
		return nil, fmt.Errorf("%w: the import's activation %s has ended", ErrActivationMismatch, in.ActivationID)
	}
	held, err := readImportRetained(in)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		value ImportCandidate
		first ImportOccurrence
	}
	candidates := make([]candidate, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		_, first, _, err := importOccurrences(c.Evidence)
		if errors.Is(err, ErrNoImportOccurrence) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if c.Send.Role != c.Evidence.Role {
			return nil, ErrInvalidRequest
		}
		candidates = append(candidates, candidate{value: c, first: first})
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		return cmp.Or(a.first.StoredAt.Compare(b.first.StoredAt), cmp.Compare(a.first.Sequence, b.first.Sequence))
	})
	used := map[string]bool{}
	for _, r := range held.records {
		if r.send.Caller == nil {
			used[r.send.PublicationID] = true
		}
	}
	plans := make([]PlannedImport, 0, len(candidates))
	for _, c := range candidates {
		p := PlannedImport{Candidate: c.value, ActivationID: in.ActivationID, Fence: in.fence()}
		var matched *ImportGroup
		for _, g := range held.groups {
			if !sameImportGroup(c.value.Evidence, g) {
				continue
			}
			if !sameImportFields(c.value.Evidence, g) {
				return nil, ErrImmutableConflict
			}
			matched = &g
			break
		}
		for _, r := range held.records {
			if !importAssociated(c.value, r.send, matched) {
				continue
			}
			p.PublicationID, p.Key = r.send.PublicationID, r.key
			if r.orphan && r.send.Anchor != nil {
				break
			}
			send := r.send
			p.Existing, p.Join = &send, importRetainedEffective(in, r)
			if matched != nil && (matched.StagedBy == "" || in.Lease.Commits(matched.StagedBy)) {
				p.Group = matched
			}
			break
		}
		if p.PublicationID == "" {
			p.PublicationID = c.value.SenderKey
			if !isRecordText(p.PublicationID) || used[p.PublicationID] {
				p.PublicationID = ImportPositionID(ImportAnchor{StreamID: c.first.StreamID, Sequence: c.first.Sequence, StoredAt: c.first.StoredAt})
			}
			if used[p.PublicationID] {
				return nil, ErrAdmissionReuse
			}
			p.Key, err = FormatKey(KeyInfo{Kind: KindAdmission, Generation: in.Generation, IDHash: ImportedKeyHash(p.PublicationID)})
			if err != nil {
				return nil, err
			}
		}
		p.Candidate.Send.PublicationID = p.PublicationID
		subject, err := roleMailbox(p.Candidate.Send.Role, p.Candidate.Send.Project)
		if err != nil {
			return nil, err
		}
		for _, copy := range in.Copies {
			if copy.Subject == subject {
				p.Predecessor = max(p.Predecessor, copy.Sequence)
			}
		}
		if p.Join && p.Existing.Copy == nil {
			p.Group = nil
		}
		p.Target = importTarget(in, p, held.excluded)
		used[p.PublicationID] = true
		plans = append(plans, p)
	}
	return plans, nil
}

// After returns the plan as it stands once copy, an earlier plan of the same pass, was published and
// the stream gave answer. One complete mailbox read serves every plan of PlanImports: a later copy on
// the same mailbox subject follows the one that this helper stored last there. A duplicate names an
// older copy and acknowledges no store, so it ends the pass (ErrReadBehind), as a refused copy does.
func (p PlannedImport) After(copy Publish, answer Published) (PlannedImport, error) {
	subject, err := roleMailbox(p.Candidate.Send.Role, p.Candidate.Send.Project)
	if err != nil {
		return PlannedImport{}, err
	}
	if answer.Duplicate || answer.Sequence == 0 {
		return PlannedImport{}, fmt.Errorf("%w: the answer to the copy %s stored nothing", ErrReadBehind, copy.MsgID)
	}
	if copy.Subject == subject {
		p.Predecessor = max(p.Predecessor, answer.Sequence)
	}
	return p, nil
}

// Copy constructs the planned import's own copy, before its target sequence is known.
func (p PlannedImport) Copy(mailboxStreamID string) (Publish, error) {
	_, first, _, err := importOccurrences(p.Candidate.Evidence)
	if err != nil {
		return Publish{}, err
	}
	origin := p.Candidate.Evidence.OriginSubject
	if origin == "" {
		origin = first.Subject
	}
	d := ImportDecision{Anchor: ImportAnchor{StreamID: first.StreamID, Sequence: first.Sequence, StoredAt: first.StoredAt, Fence: p.Fence}, OriginSubject: origin}
	send := p.Candidate.Send
	send.PublicationID = p.PublicationID
	return d.Copy(send, p.ActivationID, mailboxStreamID, p.Predecessor)
}
