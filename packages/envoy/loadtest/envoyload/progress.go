package envoyload

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const progressBound = 10 * time.Minute

const progressReports = 20

type noProgress struct{ bound time.Duration }

func (e noProgress) Error() string { return fmt.Sprintf("no progress for %s", e.bound) }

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

const (
	stagePreparing = "preparing"
	stageSchedule  = "schedule"
	stageSettling  = "settling"
	stageRecording = "recording"
)

// StepProgress is the value of a progress event, of kind progress, which a step writes outside its
// schedule while it progresses (README "The progress watch"): its phase and index, its stage, the
// sessions it starts or carries before its clock and how many it has, the sessions it stops before
// its clock and how many it has, and every operation it has finished: each such start, carry and
// stop, and each poll of a wait.
type StepProgress struct {
	Phase      string `json:"phase"`
	Step       int    `json:"step"`
	Stage      string `json:"stage"`
	Sessions   int    `json:"sessions"`
	Started    int    `json:"sessions_started"`
	Stops      int    `json:"stops"`
	Stopped    int    `json:"sessions_stopped"`
	Operations uint64 `json:"operations"`
}

type stepProgress struct {
	mu    sync.Mutex
	value StepProgress
}

func (p *stepProgress) begin(phase string, index, sessions int) {
	p.mu.Lock()
	p.value = StepProgress{Phase: phase, Step: index, Stage: stagePreparing, Sessions: sessions}
	p.mu.Unlock()
}

func (p *stepProgress) to(stage string) {
	p.mu.Lock()
	p.value.Stage = stage
	p.mu.Unlock()
}

func (p *stepProgress) plan(sessions, stops int) {
	p.mu.Lock()
	p.value.Sessions += sessions
	p.value.Stops += stops
	p.mu.Unlock()
}

func (p *stepProgress) started() {
	p.mu.Lock()
	p.value.Started++
	p.value.Operations++
	p.mu.Unlock()
}

func (p *stepProgress) stopped() {
	p.mu.Lock()
	p.value.Stopped++
	p.value.Operations++
	p.mu.Unlock()
}

func (p *stepProgress) polled() {
	p.mu.Lock()
	p.value.Operations++
	p.mu.Unlock()
}

func (p *stepProgress) snapshot() StepProgress {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.value
}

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
