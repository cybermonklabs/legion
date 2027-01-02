package kvwatch

import (
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type Op uint8

const (
	OpPut Op = iota
	OpDelete
	OpPurge
)

type Entry struct {
	Key      string
	Value    []byte
	Revision uint64
	Created  time.Time
	Op       Op
}

func LegacyEntry(entry nats.KeyValueEntry) Entry {
	op := OpPut
	switch entry.Operation() {
	case nats.KeyValueDelete:
		op = OpDelete
	case nats.KeyValuePurge:
		op = OpPurge
	}
	return Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision(), Created: entry.Created(), Op: op}
}

func JetStreamEntry(entry jetstream.KeyValueEntry) Entry {
	op := OpPut
	switch entry.Operation() {
	case jetstream.KeyValueDelete:
		op = OpDelete
	case jetstream.KeyValuePurge:
		op = OpPurge
	}
	return Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision(), Created: entry.Created(), Op: op}
}
