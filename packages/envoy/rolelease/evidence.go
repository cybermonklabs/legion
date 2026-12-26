package rolelease

import (
	"errors"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func checkMarker(c MailboxCopy) error {
	if !isMarker(c) || headerValue(c.Headers, native.HeaderNatsMsgID) != c.MsgID || !isStreamID(storedStreamID(c)) {
		return &RecoveryRefusal{Sequence: c.Sequence, Err: errors.New("the record under a gap marker's id is no gap marker of a stream under that id")}
	}
	_, err := markerNonce(c)
	return err
}

func evidenceOf(s SendRecord, c MailboxCopy, reasons ...NoticeReason) bool {
	subject, err := roleMailbox(s.Role, s.Project)
	if err != nil || s.Copy == nil || c.Subject != subject || checkMarker(c) != nil {
		return false
	}
	digest, err := RecordDigest(s)
	if err != nil || headerValue(c.Headers, native.HeaderPublicationDigest) != digest.String() {
		return false
	}
	at := slices.IndexFunc(reasons, func(reason NoticeReason) bool { return c.MsgID == MarkerMsgID(digest, reason) })
	switch {
	case at < 0:
		return false
	case isLostMarker(c):
		return c.Sequence == s.Copy.Sequence && storedStreamID(c) == s.Copy.StreamID && c.StoredAt.Equal(s.Copy.StoredAt)
	}
	return reasons[at] == NoticeExpired && headerValue(c.Headers, native.HeaderGapKind) == native.GapKindExpired &&
		headerValue(c.Headers, native.HeaderGapSeq) == strconv.FormatUint(s.Copy.Sequence, 10)
}

func slotNames(slot *PendingSlot, s SendRecord) bool {
	c := s.Copy
	switch {
	case slot == nil:
		return false
	case slot.Notice != nil:
		n := slot.Notice
		return s.PublicationID == n.PublicationID && (n.Sequence == 0 && c == nil || n.Sequence > 0 && c != nil && c.Sequence == n.Sequence)
	}
	f := slot.Refusal
	return s.PublicationID == f.PublicationID && c != nil &&
		(c.Sequence == f.Sequence && c.StreamID == f.StreamID || f.Evidence.Sequence > 0 && c.Sequence == f.Evidence.Sequence && c.StreamID == f.Evidence.StreamID)
}
