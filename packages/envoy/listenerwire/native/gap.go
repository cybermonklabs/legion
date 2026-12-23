package native

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
)

func GapLossRecordKey(loss string) (string, error) {
	if !ValidGapLossHeader(loss) {
		return "", errors.New("native: a loss identity is not 64 lowercase hex characters")
	}
	identity, _ := hex.DecodeString(loss)
	w := newDigestWriter(GapLossRecordKeyTag)
	w.raw(identity)
	return w.hexSum()
}

func GapChallengeRecordKey(b ContextBinding) (string, error) {
	raw, err := EncodeContextBinding(b)
	if err != nil {
		return "", err
	}
	return textDigest(GapChallengeRecordKeyTag, string(raw))
}

func GapDigest(roleMailboxSubject, mailboxStreamID string, coveredSeq uint64) (string, error) {
	w := newDigestWriter(GapDigestTag)
	w.text(roleMailboxSubject)
	w.text(mailboxStreamID)
	w.seq(coveredSeq)
	return w.hexSum()
}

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

type CoveredMessage struct {
	Seq              uint64
	Copy             string
	RecoveredThrough *uint64
	LostMarkerSeq    *uint64
}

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
