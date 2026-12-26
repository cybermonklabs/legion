package metrics

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/id"
)

// ProcessIdentity is one lifetime of a process, as its records and its scrape name it: an id made
// when the process starts, the UTC wall-clock time it started, and the highest record sequence
// number it has issued. A process makes one at its start and hands that one to every writer of a
// record and every collector that serves the lifetime, so a restart that keeps the replica's name
// is a new lifetime whose sequence starts again. The id and the start never change. The sequence
// only rises, by one atomic step for each record, and no lock is taken, so none is held while a
// record is written.
type ProcessIdentity struct {
	lifetime string
	start    time.Time
	issued   atomic.Uint64
}

// NewProcessIdentity is a new process lifetime: a new 128-bit id (id.New), started now on the wall
// clock in UTC, with no record sequence number issued.
func NewProcessIdentity() *ProcessIdentity {
	return &ProcessIdentity{lifetime: id.New(), start: time.Now().UTC()}
}

// NewProcessIdentityOf is the lifetime the process already made, lifetime and start, as its
// eventline Log's stamp names them, so its records and its lines name one lifetime, with no record
// sequence number issued.
func NewProcessIdentityOf(lifetime string, start time.Time) *ProcessIdentity {
	return &ProcessIdentity{lifetime: lifetime, start: start.UTC()}
}

// ProcessStamp is a process lifetime's id and start with one record sequence number: a record's
// own number from Issue, or the highest issued at the moment of a Snapshot. It is a copy, so
// nothing a holder of a stamp does changes the lifetime.
type ProcessStamp struct {
	lifetime string
	start    time.Time
	sequence uint64
}

// Issue reserves the next record sequence number, the first being 1, and stamps it with the
// lifetime. The one atomic step that reserves the number also raises the highest issued to it, so
// a Snapshot taken once Issue returns, before the caller writes its record, already covers the
// record: a served number is never below the number of a record a reader can see.
func (p *ProcessIdentity) Issue() ProcessStamp {
	return ProcessStamp{lifetime: p.lifetime, start: p.start, sequence: p.issued.Add(1)}
}

// Snapshot is the lifetime with the highest record sequence number issued so far, 0 before the
// first. The id and the start never change, so a collector reads all three in a cut of its own
// with one atomic load and no lock.
func (p *ProcessIdentity) Snapshot() ProcessStamp {
	return ProcessStamp{lifetime: p.lifetime, start: p.start, sequence: p.issued.Load()}
}

// Lifetime is the id of the stamp's process lifetime, 32 hexadecimal digits.
func (s ProcessStamp) Lifetime() string { return s.lifetime }

// Start is when the stamp's process lifetime started, on the wall clock in UTC.
func (s ProcessStamp) Start() time.Time { return s.start }

// Sequence is the stamp's record sequence number.
func (s ProcessStamp) Sequence() uint64 { return s.sequence }
