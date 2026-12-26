package rolelease

import (
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// scalarGap is a stored gap marker of one publication: the reason that its message id names, the
// sequence that an expiry marker covers, or 0 for a lost marker, which covers its own, and its
// nonce.
type scalarGap struct {
	copy   MailboxCopy
	id     NoticeReason
	covers uint64
	nonce  string
}

func (g scalarGap) stored() *StoredCopy {
	return &StoredCopy{StreamID: storedStreamID(g.copy), Sequence: g.copy.Sequence, StoredAt: g.copy.StoredAt}
}

func gapOf(c MailboxCopy, digest string) (scalarGap, bool) {
	g := scalarGap{copy: c, id: NoticeExpired}
	if c.MsgID == markerID(digest, NoticeLost) {
		g.id = NoticeLost
	}
	if !isMarker(c) || c.MsgID != markerID(digest, g.id) || headerValue(c.Headers, native.HeaderNatsMsgID) != c.MsgID ||
		headerValue(c.Headers, native.HeaderPublicationDigest) != digest || !isStreamID(storedStreamID(c)) {
		return scalarGap{}, false
	}
	nonce, err := markerNonce(c)
	if err != nil {
		return scalarGap{}, false
	}
	g.nonce = nonce
	covers := headerValue(c.Headers, native.HeaderGapSeq)
	switch headerValue(c.Headers, native.HeaderGapKind) {
	case native.GapKindLost:
		return g, covers == ""
	case native.GapKindExpired:
		g.covers, err = strconv.ParseUint(covers, 10, 64)
		return g, err == nil && g.covers > 0 && g.id == NoticeExpired
	}
	return scalarGap{}, false
}

// boundTo reports whether c is the lost marker that a recovery moved the record's copy to.
func boundTo(s SendRecord, c MailboxCopy) bool {
	digest, err := RecordDigest(s)
	if err != nil || s.Copy == nil {
		return false
	}
	g, ok := gapOf(c, digest.String())
	return ok && g.covers == 0 && g.stored().same(*s.Copy)
}

func undecidedCopy(copies []MailboxCopy, basis RecoveryBasis, role, project string, state ProjectState) bool {
	return slices.ContainsFunc(copies, func(c MailboxCopy) bool {
		p, ok := copyProjectOf(role, c)
		return ok && p == project && c.StreamID == basis.StreamID && c.Sequence <= basis.Tail && !CopyDecided(state, c.Sequence)
	})
}

func slotNames(slot *PendingSlot, s SendRecord) bool {
	if slot == nil {
		return false
	}
	idHash, c := admissionIDHash(AdmissionRecord{Send: &s}), s.Copy
	if n := slot.Notice; n != nil {
		if n.Sequence == 0 {
			return idHash == n.IDHash && c == nil && s.State != SendRefused
		}
		return idHash == n.IDHash && c != nil && c.Sequence == n.Sequence
	}
	f := slot.Refusal
	return idHash == f.IDHash && c != nil && (c.Sequence == f.Sequence && c.StreamID == f.StreamID ||
		f.Evidence.Sequence > 0 && c.Sequence == f.Evidence.Sequence && c.StreamID == f.Evidence.StreamID)
}
