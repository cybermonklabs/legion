package service

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// MarksOptions are the mark rows' part of Options: the marks-on object's reader, the test seams and
// the spec's times of the mark work, each zero for the spec's value.
type MarksOptions struct {
	// Object reads the stack's marks-on object; nil builds the reader of the settings'
	// ENVOY_MARKS_ON_OBJECT (marksobject.New), as the program does.
	Object *marksobject.Reader
	// TestHooks, which only a test sets, are each partition's test seams of its mark work.
	TestHooks *MarksTestHooks
	// RewakeInterval is the re-wake interval, protocol.RewakeInterval.
	RewakeInterval time.Duration
	// EndKeyKeep is how long an end key stays after fan-out's answer, scan.DefaultEndKeyKeep,
	// EndedStreamAge how long a record ended by (c) or (m) stays after its end's write,
	// scan.DefaultEndedStreamAge, and TombstoneKeep how long a tombstone stays after its record's
	// deletion, scan.DefaultTombstoneKeep.
	EndKeyKeep, EndedStreamAge, TombstoneKeep time.Duration
	// UnreadablePurgeAfter is how long partition 0 holds an unreadable identity record of
	// envoy_fanout or wake-key before it purges it, scan.DefaultUnreadablePurgeAfter.
	UnreadablePurgeAfter time.Duration
	// RestoredRecordWindow is the restored-record window, topology.RestoredRecordWindow, and
	// RepairReportPoll partition 0's poll of the partitions' repair counts, topology.RepairReportPoll.
	RestoredRecordWindow, RepairReportPoll time.Duration
}

// RetireEndFunc is the retire-end hook's form (RegisterRetireEnd).
type RetireEndFunc func(ctx context.Context, sid string) (bool, error)

// MarksTestHooks are a test's seams of each partition's mark work: the end reader's, the marks
// store's writes', and a wrap of the retire-end hook the service registers.
type MarksTestHooks struct {
	Ends   store.EndReaderHooks
	Writes store.MarkWriteHooks
	// WrapRetireEnd takes the service's retire-end hook and answers the one the service registers.
	WrapRetireEnd func(next RetireEndFunc) RetireEndFunc
}

// check refuses a negative time.
func (m *MarksOptions) check() error {
	for _, t := range []struct {
		name  string
		value time.Duration
	}{
		{"RewakeInterval", m.RewakeInterval},
		{"EndKeyKeep", m.EndKeyKeep},
		{"EndedStreamAge", m.EndedStreamAge},
		{"TombstoneKeep", m.TombstoneKeep},
		{"UnreadablePurgeAfter", m.UnreadablePurgeAfter},
		{"RestoredRecordWindow", m.RestoredRecordWindow},
		{"RepairReportPoll", m.RepairReportPoll},
	} {
		if t.value < 0 {
			return fmt.Errorf("service: Options.Marks.%s is %s: want zero for the spec's value or a positive duration", t.name, t.value)
		}
	}
	return nil
}

// objectReadEvery is how often the service reads the marks-on object, whose reader reads storage
// at most once each marksobject.AbsentEvery while it found the object absent and once each re-wake
// interval once found, so only a read that failed is read again this soon.
const objectReadEvery = 5 * time.Second

// marks is the service's mark wiring: the options, the marks-on object's reader, whether the
// service built it, and each partition the arm took, by number, as each partition's marks loop
// binds it (scan.MarksLoopConfig.Bind).
type marks struct {
	opts       MarksOptions
	settings   Values
	clock      clock.Clock
	object     *marksobject.Reader
	ownsObject bool

	mu         sync.Mutex
	partitions map[uint32]*scan.Partition
}

// newMarks is the mark wiring of opts: o.Marks' reader, or the reader of the settings' marks-on
// object paced on o's clock and re-wake interval.
func newMarks(o Options) (*marks, error) {
	m := &marks{opts: *o.Marks, settings: o.Settings, clock: cmp.Or[clock.Clock](o.Clock, clock.Real()), object: o.Marks.Object, partitions: map[uint32]*scan.Partition{}}
	if m.object == nil {
		object, err := marksobject.New(o.Settings.MarksOnObject)
		if err != nil {
			return nil, fmt.Errorf("service: %s: %w", MarksOnObjectSetting, err)
		}
		object.Pace(m.clock, m.opts.RewakeInterval)
		m.object, m.ownsObject = object, true
	}
	return m, nil
}

// loopConfig is each partition's marks loop configuration: the settings' ENVOY_FANOUT_MARKS and
// owner lanes, the marks-on object, the times and test seams, and each partition's own session
// hold and pending seam (bind).
func (m *marks) loopConfig() *scan.MarksLoopConfig {
	cfg := &scan.MarksLoopConfig{
		Setting:              m.settings.Marks,
		OwnerLanes:           m.settings.OwnerLanes,
		Bind:                 m.bind,
		RewakeInterval:       m.opts.RewakeInterval,
		EndKeyKeep:           m.opts.EndKeyKeep,
		EndedStreamAge:       m.opts.EndedStreamAge,
		TombstoneKeep:        m.opts.TombstoneKeep,
		MarksOnObject:        m.object,
		UnreadablePurgeAfter: m.opts.UnreadablePurgeAfter,
		RestoredRecordWindow: m.opts.RestoredRecordWindow,
		RepairReportPoll:     m.opts.RepairReportPoll,
	}
	if h := m.opts.TestHooks; h != nil {
		cfg.EndReaderHooks, cfg.StoreHooks = h.Ends, h.Writes
	}
	return cfg
}

// bind takes partition p of number partition before its acquisition's first step, replacing the
// partition of that number the arm took before, and answers p's own session hold and pending seam.
func (m *marks) bind(partition uint32, p *scan.Partition) (scan.HoldPositions, scan.PendingSeam) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.partitions[partition] = p
	return p, p
}

// partitionOf is the partition the arm last took of session sid's partition number, nil for none.
func (m *marks) partitionOf(sid string) *scan.Partition {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.partitions[native.FanoutPartition(sid, m.settings.Partitions)]
}

// retireEnd is the retire-end hook: the body on session sid's partition (scan.Partition.RetireEnd),
// which the partition's retire step calls on that partition's goroutine.
func (m *marks) retireEnd(ctx context.Context, sid string) (bool, error) {
	p := m.partitionOf(sid)
	if p == nil {
		return false, fmt.Errorf("service: no partition of session %s is bound", sid)
	}
	return p.RetireEnd(ctx, sid)
}

// batchBoundReached is the batch-bound hook: part (2)'s call at the bound, on session sid's
// partition's goroutine, which settles that partition's in-flight mark of sid with no answer.
func (m *marks) batchBoundReached(sid string) {
	if p := m.partitionOf(sid); p != nil {
		p.BatchBoundReached(sid)
	}
}

// ownedPartitions is each partition of owned, the partitions the arm runs now, with its number.
func (m *marks) ownedPartitions(owned []uint32) ([]uint32, []*scan.Partition) {
	m.mu.Lock()
	defer m.mu.Unlock()
	numbers := make([]uint32, 0, len(owned))
	ps := make([]*scan.Partition, 0, len(owned))
	for _, n := range owned {
		if p := m.partitions[n]; p != nil {
			numbers, ps = append(numbers, n), append(ps, p)
		}
	}
	return numbers, ps
}

// ownedStats is each partition's MarkStats of owned, the partitions the arm runs now, by number.
func (m *marks) ownedStats(owned []uint32) []partitionStats {
	numbers, ps := m.ownedPartitions(owned)
	stats := make([]partitionStats, len(ps))
	for i, p := range ps {
		stats[i] = partitionStats{partition: numbers[i], MarkStats: p.MarkStats()}
	}
	return stats
}

// partitionStats is one partition's MarkStats.
type partitionStats struct {
	partition uint32
	scan.MarkStats
}

// readObject reads the marks-on object at once and each objectReadEvery until ctx ends, so its
// series reads from the replica's start, then closes a reader the service built.
func (m *marks) readObject(ctx context.Context, log func(error)) {
	if m.ownsObject {
		defer func() { _ = m.object.Close() }()
	}
	next := m.clock.NewTimer(objectReadEvery)
	defer next.Stop()
	for {
		if _, err := m.object.Read(ctx); err != nil && ctx.Err() == nil {
			log(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-next.C():
		}
		next.Reset(objectReadEvery)
	}
}

// registerMarks registers the mark wiring's four hooks, each before the replica's first partition
// activates: the standing-mark reader, the move back's handler, the retire-end hook routed by
// session, wrapped by the test's WrapRetireEnd, and the batch-bound hook routed by session.
func (s *Service) registerMarks() error {
	end := RetireEndFunc(s.marks.retireEnd)
	if h := s.marks.opts.TestHooks; h != nil && h.WrapRetireEnd != nil {
		end = h.WrapRetireEnd(end)
	}
	for _, register := range []func() error{
		func() error { return s.RegisterStandingMark(s.StandingMarks) },
		func() error { return s.RegisterMoveBack(MoveBackHandler) },
		func() error { return s.RegisterRetireEnd(end) },
		func() error { return s.RegisterBatchBoundReached(s.marks.batchBoundReached) },
	} {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

// StandingMarks is the replica's registered standing-mark reader (RegisterStandingMark): each
// standing mark of the partitions it runs, with its record's marked_at, in session order, from the
// snapshot each partition's marks loop publishes at each change (scan.Partition.StandingMarks),
// read with no lock and no store read, at most topology.MarkStandingMax of them. Ended records,
// tombstones and a create's write-back left pending are no standing marks; a raise's write-back is,
// with its standing record's marked_at.
func (s *Service) StandingMarks() ([]StandingMark, error) {
	var out []StandingMark
	if s.marks == nil {
		return out, nil
	}
	_, ps := s.marks.ownedPartitions(s.arm.Owned())
	for _, p := range ps {
		for _, m := range p.StandingMarks() {
			out = append(out, StandingMark{SID: m.Session, MarkedAt: m.MarkedAt})
		}
	}
	slices.SortFunc(out, func(a, b StandingMark) int { return strings.Compare(a.SID, b.SID) })
	return out[:min(len(out), topology.MarkStandingMax)], nil
}
