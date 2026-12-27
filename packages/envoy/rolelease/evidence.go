package rolelease

import (
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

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

func (g scalarGap) marks(n PendingNotice, send *SendRecord) bool {
	at := g.copy.Sequence
	switch {
	case g.id != n.Reason:
		return false
	case g.covers != 0:
		return g.covers == n.Sequence || at == n.Sequence
	case at < n.Sequence:
		return false
	case at == n.Sequence || send == nil:
		return true
	}
	if d := send.Decision; d != nil && d.Evidence != nil && d.Evidence.same(*g.stored()) {
		return true
	}
	return !g.copy.StoredAt.Before(begun(*send, send.OriginalCopy()))
}

func (n PendingNotice) markedBy(c MailboxCopy, subject string, send *SendRecord) (scalarGap, bool) {
	if c.Subject != subject || c.StreamID != n.EvidenceStreamID {
		return scalarGap{}, false
	}
	gap, ok := gapOf(c, n.Digest)
	return gap, ok && gap.marks(n, send)
}

func (n PendingNotice) toldBy(sent SentNotice, original *StoredCopy, nonces ...string) bool {
	nonce, at := noticeNonce(sent), sent.Original
	if !isNonce(nonce) || sent.Reason != n.Reason || sent.MsgID != NoticeMsgID(n.PublicationID, nonce) || headerValue(sent.Headers, native.HeaderPublicationDigest) != n.Digest {
		return false
	}
	return slices.Contains(nonces, nonce) || original != nil && at != nil && at.StreamID == original.StreamID && at.Sequence == original.Sequence
}

func boundTo(s SendRecord, c MailboxCopy) bool {
	digest, err := RecordDigest(s)
	if err != nil || s.Copy == nil {
		return false
	}
	g, ok := gapOf(c, digest.String())
	return ok && (g.covers == 0 || s.MarkerOnly) && g.stored().same(*s.Copy)
}

func slotNames(slot *PendingSlot, s SendRecord) bool {
	if slot == nil {
		return false
	}
	digest, idHash, err := sendIdentity(s)
	if err != nil {
		return false
	}
	c := s.Copy
	if n := slot.Notice; n != nil {
		switch {
		case idHash != n.IDHash || digest != n.Digest:
			return false
		case n.Sequence == 0:
			return c == nil && s.State != SendRefused && (s.Decision == nil || s.Decision.Nonce == n.Nonce)
		}
		return c != nil && c.Sequence == n.Sequence
	}
	f := slot.Refusal
	return idHash == f.IDHash && digest == f.Digest && c != nil && (c.Sequence == f.Sequence && c.StreamID == f.StreamID ||
		f.Evidence.Sequence > 0 && c.Sequence == f.Evidence.Sequence && c.StreamID == f.Evidence.StreamID)
}
