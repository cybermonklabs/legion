// Package leasetest holds in-memory fakes of the boundaries of package rolelease: a key-value
// bucket, a stream of copies, presence, the generation object and the no-lease executor. Each
// fake enforces its store's rules, so a decision taken on a stale read, or a write without its
// condition, fails a test: compare-and-set on the revision read, expected-sequence conditions,
// atomic batches and each store's discard-new byte limit. Each fake can also serve the store's
// faults on request: stale replica reads, a not-found answer for a live key, lost answers,
// recreation and restore. The fakes start no goroutine and touch no network, so they run inside a
// testing/synctest bubble; the stored times they set come from the bubble's clock.
package leasetest

import (
	"slices"
	"sync"

	"github.com/sjawhar/envoy/rolelease"
)

// Landed is one write that landed on a fake: the store it landed on, the kinds and class that its
// description stated, the keys of a batch or the subject and message id of a publication, and the
// last sequence it stored.
type Landed struct {
	Store    string
	Kinds    []rolelease.WriteKind
	Class    rolelease.Class
	Keys     []string
	Subject  string
	MsgID    string
	Sequence uint64
}

// Journal records the writes that land on the fakes that share it, and the executor's calls, so a
// test reads data stores, markers, notices, handled progress, floors, descriptors and executor
// calls apart.
type Journal struct {
	mu     sync.Mutex
	landed []Landed
	calls  []rolelease.ExecutorAction
}

// NewJournal returns an empty journal.
func NewJournal() *Journal { return &Journal{} }

func (j *Journal) land(l Landed) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.landed = append(j.landed, l)
}

func (j *Journal) call(action rolelease.ExecutorAction) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls = append(j.calls, action)
}

// Landed returns every landed write, in the order they landed.
func (j *Journal) Landed() []Landed {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.landed)
}

// Of returns the landed writes whose description holds one of kinds.
func (j *Journal) Of(kinds ...rolelease.WriteKind) []Landed {
	var of []Landed
	for _, l := range j.Landed() {
		if slices.ContainsFunc(l.Kinds, func(k rolelease.WriteKind) bool { return slices.Contains(kinds, k) }) {
			of = append(of, l)
		}
	}
	return of
}

// DataStores returns the landed copies of sends.
func (j *Journal) DataStores() []Landed { return j.Of(rolelease.WriteSendCopy) }

// Markers returns the landed expiry and recovery-loss markers.
func (j *Journal) Markers() []Landed {
	return j.Of(rolelease.WriteExpiryMarker, rolelease.WriteLossMarker)
}

// Notices returns the landed sender notices, role wakes and role dead-letter records.
func (j *Journal) Notices() []Landed {
	return j.Of(rolelease.WriteSenderNotice, rolelease.WriteRoleWake, rolelease.WriteDeadLetter)
}

// HandledProgress returns the landed writes that move a handled position: receipts and recipient
// refusals' position moves.
func (j *Journal) HandledProgress() []Landed {
	return j.Of(rolelease.WriteReceipt, rolelease.WriteRefusalMove)
}

// Floors returns the landed expiry-floor writes.
func (j *Journal) Floors() []Landed { return j.Of(rolelease.WriteFloor) }

// Descriptors returns the landed retention-descriptor writes.
func (j *Journal) Descriptors() []Landed { return j.Of(rolelease.WriteDescriptor) }

// ExecutorCalls returns every call of the no-lease executor, answered or not.
func (j *Journal) ExecutorCalls() []rolelease.ExecutorAction {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.calls)
}
