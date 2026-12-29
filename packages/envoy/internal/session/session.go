package session

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

var ErrNoSessionRecord = errors.New("no session record")

func (e SessionEntry) ConsumerRelaysStored(captured bool, storedSeq uint64) bool {
	return captured && e.ConsumerHoldsStored(storedSeq)
}

func Resolve(item contracts.Envelope, sessionID string, entry *SessionEntry, storedSeq uint64, captured bool) error {
	if entry == nil {
		return fmt.Errorf("%w for session %s", ErrNoSessionRecord, sessionID)
	}
	if entry.ConsumerRelaysStored(captured, storedSeq) {
		return nil
	}
	return fmt.Errorf("%w for session %s", ErrNoSessionRecord, sessionID)
}
