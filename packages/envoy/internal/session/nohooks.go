//go:build !testhooks

package session

import (
	"time"

	"github.com/nats-io/nats.go"
)

type knownHooks struct{}

func (knownHooks) opening(js nats.JetStreamContext) nats.JetStreamContext { return js }

func (knownHooks) repairEnded(error) {}

type registrationWriteFault struct{}

func (*registrationWriteFault) aroundWrite(_ *Admission, _ string, write recordWrite) recordWrite {
	return write
}

type storedByWriterSeam struct{}

func (*storedByWriterSeam) afterLeaderRead(_ string, stored SessionEntry, found bool, err error) (SessionEntry, bool, error) {
	return stored, found, err
}

func (*storedByWriterSeam) aroundStoredByWriter(_ string, read storedByWriterRead) storedByWriterRead {
	return read
}

type seenRecordBound struct{}

func (seenRecordBound) aroundBudget(budget time.Duration) time.Duration { return budget }
