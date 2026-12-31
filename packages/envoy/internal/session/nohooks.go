//go:build !testhooks

package session

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type knownHooks struct{}

func (knownHooks) opening(js nats.JetStreamContext) nats.JetStreamContext { return js }

func (knownHooks) repairEnded(error) {}

type registrationWriteFault struct{}

func (*registrationWriteFault) met(context.Context, *Admission, string, []byte) error { return nil }

type storedByWriterSeam struct{}

func (*storedByWriterSeam) readForClear(ctx context.Context, kv bus.KeyValue, sessionID string) (SessionEntry, uint64, bool, error) {
	stored, read, found, err := readEntryFromLeader(ctx, kv, sessionID)
	return stored, read.Revision, found, err
}

func (*storedByWriterSeam) storedByWriter(ctx context.Context, r *SessionRegistry, sessionID string) (SessionEntry, bool, error) {
	return r.readStoredByWriter(ctx, sessionID)
}

func (*storedByWriterSeam) storedListedByWriter(ctx context.Context, r *SessionRegistry, sessionID string) (SessionEntry, bool, error) {
	return r.readStoredListedByWriter(ctx, sessionID)
}
