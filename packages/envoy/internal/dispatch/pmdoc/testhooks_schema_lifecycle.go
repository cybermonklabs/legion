package pmdoc

import (
	"runtime"
	"sync/atomic"
	"time"
)

// SchemaTransitionState reports the live transition's bounded work for deterministic checks.
type SchemaTransitionState struct {
	Announced     bool
	Cohort        int
	Prepared      int
	Uses          int
	Registrations int
}

// SchemaTransitionStateForTest observes preparation without sleeping or changing admission.
func SchemaTransitionStateForTest() (SchemaTransitionState, <-chan struct{}) {
	schemaLifecycle.Lock()
	defer schemaLifecycle.Unlock()
	state := SchemaTransitionState{Uses: len(schemaLifecycle.uses), Registrations: len(schemaLifecycle.participants)}
	if transition := schemaLifecycle.current; transition != nil {
		state = SchemaTransitionState{
			Announced:     true,
			Cohort:        len(transition.cohort),
			Prepared:      len(transition.prepared),
			Uses:          len(schemaLifecycle.uses),
			Registrations: len(schemaLifecycle.participants),
		}
	}
	return state, schemaLifecycle.changed
}

// SchemaLifecycleWork attributes incremental schema-transition work separately without
// subtracting from ordinary process or request counters.
type SchemaLifecycleWork struct {
	Transitions       uint64
	Canceled          uint64
	EqualReinstalls   uint64
	PreparedByInstall uint64
	PreparedByRequest uint64
	ScanBytes         uint64
	ParseBytes        uint64
}

// SchemaLifecycleWorkForTest snapshots cumulative schema-install transition counters.
func SchemaLifecycleWorkForTest() SchemaLifecycleWork {
	return SchemaLifecycleWork{
		Transitions:       schemaLifecycleWork.transitions.Load(),
		Canceled:          schemaLifecycleWork.canceled.Load(),
		EqualReinstalls:   schemaLifecycleWork.equalReinstalls.Load(),
		PreparedByInstall: schemaLifecycleWork.preparedByInstall.Load(),
		PreparedByRequest: schemaLifecycleWork.preparedByRequest.Load(),
		ScanBytes:         schemaLifecycleWork.scanBytes.Load(),
		ParseBytes:        schemaLifecycleWork.parseBytes.Load(),
	}
}

// SchemaPreparationObservation reports one candidate preparation body, including
// concurrent process allocations rather than subtracting them from request cost.
type SchemaPreparationObservation struct {
	ByRequest      bool
	Elapsed        time.Duration
	AllocatedBytes uint64
	Allocations    uint64
	ScanBytes      uint64
	ParseBytes     uint64
}

var schemaPreparationObserver atomic.Pointer[func(SchemaPreparationObservation)]

// SetSchemaPreparationObserverForTest observes candidate work without changing its result.
func SetSchemaPreparationObserverForTest(observer func(SchemaPreparationObservation)) func() {
	previous := schemaPreparationObserver.Swap(&observer)
	return func() { schemaPreparationObserver.Store(previous) }
}

func observeSchemaPreparationForTest(byRequest bool) func() {
	observer := schemaPreparationObserver.Load()
	if observer == nil || *observer == nil {
		return nil
	}
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	began := time.Now()
	scanned, parsed := ScanWork(), ParseWork()
	return func() {
		elapsed := time.Since(began)
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		(*observer)(SchemaPreparationObservation{
			ByRequest:      byRequest,
			Elapsed:        elapsed,
			AllocatedBytes: after.TotalAlloc - before.TotalAlloc,
			Allocations:    after.Mallocs - before.Mallocs,
			ScanBytes:      ScanWork() - scanned,
			ParseBytes:     ParseWork() - parsed,
		})
	}
}
