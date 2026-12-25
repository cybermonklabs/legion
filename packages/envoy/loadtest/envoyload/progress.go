package envoyload

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// progressBound is how long a load run may write no event part, no process sample and no progress
// event among them, before its progress watch ends it failed (watchProgress). A step reports each
// start and stop of its preparation and each poll of its waits (reportProgress), and none of its
// reads that reports nothing lasts past 5 minutes, a native step's read of its stored kinds the
// longest, so the watch ends no run that progresses.
const progressBound = 10 * time.Minute

// progressReports is how many progress events the watch's bound holds while a step progresses:
// one each 30 seconds of progressBound, so a step that finishes an operation a minute writes one a
// minute at least.
const progressReports = 20

// noProgress is the reason the progress watch ends a run: it wrote no event part for bound.
type noProgress struct{ bound time.Duration }

func (e noProgress) Error() string { return fmt.Sprintf("no progress for %s", e.bound) }

// watchProgress ends work through stop, with noProgress, once bound has passed since the run's last
// event part (lastPart). It returns when work ends.
func (w *loadWorkload) watchProgress(work context.Context, bound time.Duration, stop context.CancelCauseFunc) {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		select {
		case <-work.Done():
			return
		case <-timer.C:
		}
		idle := time.Since(time.Unix(0, w.lastPart.Load()))
		if idle >= bound {
			stop(noProgress{bound})
			return
		}
		timer.Reset(bound - idle)
	}
}

// The stages of a step's progress (StepProgress.Stage): its preparation, which stops the sessions
// it drops and starts or carries the rest; on a native step, its wait for fan-out to take their
// registrations (catchUp); its schedule, whose sampler writes process samples, so no progress
// event; its settle; and the reads and record after it.
const (
	stagePreparing  = "preparing"
	stageCatchingUp = "catching_up"
	stageSchedule   = "schedule"
	stageSettling   = "settling"
	stageRecording  = "recording"
)

// StepProgress is the value of a progress event, of kind progress, which a step writes outside its
// schedule while it progresses (README "The progress watch"): its phase and index, its stage, the
// sessions it starts or carries before its clock and how many it has, the sessions it stops before
// its clock and how many it has, every operation it has finished, each such start, carry and stop
// and each poll of a wait, and on a native step where its catch-up wait has polled, that wait's
// position.
type StepProgress struct {
	Phase      string           `json:"phase"`
	Step       int              `json:"step"`
	Stage      string           `json:"stage"`
	Sessions   int              `json:"sessions"`
	Started    int              `json:"sessions_started"`
	Stops      int              `json:"stops"`
	Stopped    int              `json:"sessions_stopped"`
	Operations uint64           `json:"operations"`
	CatchUp    *CatchUpPosition `json:"catch_up,omitempty"`
}

// CatchUpPosition is where a native step's catch-up wait last read fan-out: ENVOY_NOTIFICATIONS'
// last sequence once the step's sessions started, and the lowest committed checkpoint.
type CatchUpPosition struct {
	LastSource uint64 `json:"last_source"`
	Checkpoint uint64 `json:"lowest_checkpoint"`
}

// stepProgress is the current step's progress, which reportProgress writes.
type stepProgress struct {
	mu    sync.Mutex
	value StepProgress
}

// begin makes step index of phase the current step, preparing, with the sessions it starts or
// carries.
func (p *stepProgress) begin(phase string, index, sessions int) {
	p.mu.Lock()
	p.value = StepProgress{Phase: phase, Step: index, Stage: stagePreparing, Sessions: sessions}
	p.mu.Unlock()
}

// caughtUp counts one poll of the step's catch-up wait, which read fan-out's lowest checkpoint at
// checkpoint, and the last sequence it waits for, last.
func (p *stepProgress) caughtUp(last, checkpoint uint64) {
	p.mu.Lock()
	p.value.Operations++
	p.value.CatchUp = &CatchUpPosition{LastSource: last, Checkpoint: checkpoint}
	p.mu.Unlock()
}

// to moves the step to stage.
func (p *stepProgress) to(stage string) {
	p.mu.Lock()
	p.value.Stage = stage
	p.mu.Unlock()
}

// plan adds sessions to start or carry and stops to the step's preparation.
func (p *stepProgress) plan(sessions, stops int) {
	p.mu.Lock()
	p.value.Sessions += sessions
	p.value.Stops += stops
	p.mu.Unlock()
}

// started counts one session the preparation started or carried.
func (p *stepProgress) started() {
	p.mu.Lock()
	p.value.Started++
	p.value.Operations++
	p.mu.Unlock()
}

// stopped counts one session the preparation stopped.
func (p *stepProgress) stopped() {
	p.mu.Lock()
	p.value.Stopped++
	p.value.Operations++
	p.mu.Unlock()
}

// polled counts one poll of a wait.
func (p *stepProgress) polled() {
	p.mu.Lock()
	p.value.Operations++
	p.mu.Unlock()
}

// progressSleep is workloadSleep counted as a poll of the step's progress: the sleep between two
// polls of a wait that writes nothing, as a drain's.
func (w *loadWorkload) progressSleep(ctx context.Context, d time.Duration) error {
	w.progress.polled()
	return workloadSleep(ctx, d)
}

func (p *stepProgress) snapshot() StepProgress {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.value
}

// reportProgress writes the current step's progress as an event each every, where it finished an
// operation since the event before and is not in its schedule, until the stop it answers returns.
// An event it could not write is written at the next tick.
func (w *loadWorkload) reportProgress(ctx context.Context, every time.Duration) (stop func()) {
	done := make(chan struct{})
	var reporter sync.WaitGroup
	reporter.Go(func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		var reported uint64
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			value := w.progress.snapshot()
			if value.Operations == reported || value.Stage == stageSchedule {
				continue
			}
			if w.emit(ctx, "progress", value) == nil {
				reported = value.Operations
			}
		}
	})
	return func() {
		close(done)
		reporter.Wait()
	}
}
