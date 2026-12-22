package native

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
)

// GapLossRecordKey is the record key of the report of a context_unknown marker: SHA-256 over
// GapLossRecordKeyTag and the marker's loss identity, its Envoy-Gap-Loss, as the identity's 32
// bytes in one length-prefixed field, in lowercase hex. Every mailbox's copy of one loss, and a
// marker a rebuild stores again, carry that identity, so the host keeps one record of the loss. It
// refuses a loss identity that is not 64 lowercase hexadecimal characters. The challenge form,
// GapChallengeRecordKey, has a tag of its own, so no challenge's key equals a loss's.
func GapLossRecordKey(loss string) (string, error) {
	if !ValidGapLossHeader(loss) {
		return "", errors.New("native: a loss identity is not 64 lowercase hex characters")
	}
	identity, _ := hex.DecodeString(loss)
	w := newDigestWriter(GapLossRecordKeyTag)
	w.raw(identity)
	return w.hexSum()
}

// GapChallengeRecordKey is the record key of a challenge's report: textDigest of
// GapChallengeRecordKeyTag over the binding's canonical encoding (EncodeContextBinding), at
// included. A library decodes the challenge strictly and keys its report by the decoded binding,
// never by the bytes as they arrived, so one challenge gives one key in either language whatever
// order its fields came in. It refuses a binding EncodeContextBinding refuses.
func GapChallengeRecordKey(b ContextBinding) (string, error) {
	raw, err := EncodeContextBinding(b)
	if err != nil {
		return "", err
	}
	return textDigest(GapChallengeRecordKeyTag, string(raw))
}

// GapDigest is the scalar gap digest of a role gap: SHA-256 over GapDigestTag, the role mailbox
// subject, the current mailbox stream identity and the covered message's current-history sequence
// (CurrentHistorySeq), in lowercase hex. The gap kind is no input, so one message reported under
// two kinds has one digest, and the receiver records it once.
func GapDigest(roleMailboxSubject, mailboxStreamID string, coveredSeq uint64) (string, error) {
	w := newDigestWriter(GapDigestTag)
	w.text(roleMailboxSubject)
	w.text(mailboxStreamID)
	w.seq(coveredSeq)
	return w.hexSum()
}

// GapRangeDigest is the range form of the gap digest, which names a retention descriptor's
// interval (from, through]: SHA-256 over GapRangeDigestTag, the role mailbox subject, the current
// mailbox stream identity, from and through, each sequence in GapDigest's encoding. It requires
// 0 <= from < through, so an empty or reversed interval is refused, and a wider interval has
// another digest. The gap kind is no input.
func GapRangeDigest(roleMailboxSubject, mailboxStreamID string, from, through uint64) (string, error) {
	if from >= through {
		return "", fmt.Errorf("native: the interval (%d, %d] is empty: from must be below through", from, through)
	}
	w := newDigestWriter(GapRangeDigestTag)
	w.text(roleMailboxSubject)
	w.text(mailboxStreamID)
	w.seq(from)
	w.seq(through)
	return w.hexSum()
}

// CoveredMessage is what the role service knows of a message a role gap covers.
type CoveredMessage struct {
	// Seq is the sequence the message was stored at.
	Seq uint64
	// Copy is CoveredCopyPresent, CoveredCopyDeleted (deleted after it was settled) or
	// CoveredCopyLost (lost by a recovery).
	Copy string
	// RecoveredThrough is the recovered stream's last sequence (restored_through), when a recovery
	// happened after the message was stored.
	RecoveredThrough *uint64
	// LostMarkerSeq is the sequence of the lost marker that stands for the message in the current
	// history.
	LostMarkerSeq *uint64
}

// CurrentHistorySeq is the sequence a role gap's scalar digest covers: the message's own sequence
// while the message is in the current stream history, otherwise the sequence of the lost marker
// that stands for it. Current history is membership, not storage: a settled copy the role service
// deleted keeps its sequence. Only a recovery that left the message outside the current history,
// so above the recovered stream's tail, gives the lost marker's sequence, which lies above that
// tail. An old sequence past a recovered stream's tail never names a gap: a present or deleted
// copy above it, and a lost copy with no marker above it, are refused.
func CurrentHistorySeq(m CoveredMessage) (uint64, error) {
	if m.Seq == 0 {
		return 0, fmt.Errorf("native: a covered message is stored at a sequence above 0")
	}
	if !slices.Contains(coveredCopyStates, m.Copy) {
		return 0, fmt.Errorf("native: unknown copy state %q", m.Copy)
	}
	pastTail := m.RecoveredThrough != nil && m.Seq > *m.RecoveredThrough
	if m.Copy != CoveredCopyLost {
		if m.LostMarkerSeq != nil {
			return 0, fmt.Errorf("native: a lost marker stands only for a message outside the current history")
		}
		if pastTail {
			return 0, fmt.Errorf("native: sequence %d is past the recovered stream's tail %d", m.Seq, *m.RecoveredThrough)
		}
		return m.Seq, nil
	}
	if !pastTail {
		return 0, fmt.Errorf("native: a lost message lies above the tail of the recovery that lost it")
	}
	if m.LostMarkerSeq == nil {
		return 0, fmt.Errorf("native: sequence %d is past the recovered tail and no lost marker stands for it", m.Seq)
	}
	if *m.LostMarkerSeq <= *m.RecoveredThrough {
		return 0, fmt.Errorf("native: a lost marker is stored in the current history, above the recovered tail")
	}
	return *m.LostMarkerSeq, nil
}
