package rolelease

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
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

// ImportPlanInput supplies complete retained records and copies for one role's import scan.
// Proved permits a retained imported wrapper without its admission to establish a canonical copy.
type ImportPlanInput struct {
	Generation uint64
	Lease      RoleRecord
	Proved     bool
	Candidates []ImportCandidate
	Records    Listing
	Copies     []MailboxCopy
}

// PlannedImport preserves a retained target's identity or assigns a collision-safe publication id.
// A joined loss with no Copy requires neither a group nor retirement, even if Original survives.
type PlannedImport struct {
	Candidate     ImportCandidate
	PublicationID string
	Key           string
	Join          bool
	Existing      *SendRecord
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

func importRetained(in ImportPlanInput) ([]importRetainedSend, []ImportGroup, error) {
	var records []importRetainedSend
	var groups []ImportGroup
	present := map[string]bool{}
	for _, entry := range in.Records.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return nil, nil, err
		}
		if entry.Deleted || info.Generation > in.Generation {
			continue
		}
		switch info.Kind {
		case KindAdmission:
			r, err := DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return nil, nil, err
			}
			if info.Generation < in.Generation && (r.Send == nil || r.Send.StagedBy != "" || r.Send.StageDebt) {
				continue
			}
			present[entry.Key] = true
			if r.Send != nil {
				records = append(records, importRetainedSend{key: entry.Key, send: *r.Send, generation: info.Generation})
			}
		case KindImportGroup:
			if info.Generation != in.Generation {
				continue
			}
			g, err := DecodeImportGroup(entry.Key, entry.Value)
			if err != nil {
				return nil, nil, err
			}
			groups = append(groups, g)
		}
	}
	for _, copy := range in.Copies {
		if isMarker(copy) {
			continue
		}
		_, wrapper, err := DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return nil, nil, err
		}
		if _, ok := copyProjectOf(wrapper.Role, copy); !ok {
			continue
		}
		r := recovery{in: RecoveryInput{Role: wrapper.Role, Basis: RecoveryBasis{Generation: in.Generation}}}
		key, send, err := r.orphanRecord(wrapper.Project, copy)
		if err != nil {
			return nil, nil, err
		}
		if !present[key] {
			records = append(records, importRetainedSend{key: key, send: send, generation: in.Generation, orphan: true})
		}
	}
	slices.SortStableFunc(records, func(a, b importRetainedSend) int {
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
	return records, groups, nil
}

func importRetainedEffective(in ImportPlanInput, r importRetainedSend) bool {
	if r.orphan {
		return r.send.Anchor == nil || in.Proved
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

// PlanImports selects retained associations before allocating sender-key collision identities.
func PlanImports(in ImportPlanInput) ([]PlannedImport, error) {
	if in.Generation == 0 {
		return nil, ErrInvalidRequest
	}
	records, groups, err := importRetained(in)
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
	for _, r := range records {
		if r.send.Caller == nil {
			used[r.send.PublicationID] = true
		}
	}
	plans := make([]PlannedImport, 0, len(candidates))
	for _, c := range candidates {
		p := PlannedImport{Candidate: c.value}
		var matched *ImportGroup
		for _, g := range groups {
			if !sameImportGroup(c.value.Evidence, g) {
				continue
			}
			if !sameImportFields(c.value.Evidence, g) {
				return nil, ErrImmutableConflict
			}
			matched = &g
			break
		}
		for _, r := range records {
			if !importAssociated(c.value, r.send, matched) {
				continue
			}
			send := r.send
			p.PublicationID, p.Key, p.Existing = send.PublicationID, r.key, &send
			p.Join = importRetainedEffective(in, r)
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
		if p.Join && p.Existing.Copy == nil {
			p.Group = nil
		}
		used[p.PublicationID] = true
		plans = append(plans, p)
	}
	return plans, nil
}

// Copy constructs a planned import before its target sequence is known.
func (p PlannedImport) Copy(mailboxStreamID string, predecessor uint64) (Publish, error) {
	_, first, _, err := importOccurrences(p.Candidate.Evidence)
	if err != nil {
		return Publish{}, err
	}
	origin := p.Candidate.Evidence.OriginSubject
	if origin == "" {
		origin = first.Subject
	}
	d := ImportDecision{Anchor: ImportAnchor{StreamID: first.StreamID, Sequence: first.Sequence, StoredAt: first.StoredAt}, OriginSubject: origin}
	send := p.Candidate.Send
	send.PublicationID = p.PublicationID
	return d.Copy(send, mailboxStreamID, predecessor)
}
