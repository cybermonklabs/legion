package native

import (
	"encoding/hex"
	"errors"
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
