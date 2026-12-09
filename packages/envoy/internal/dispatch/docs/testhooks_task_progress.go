package docs

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The task progress worker's test hooks let a test of real server processes
// (cmd/dispatch's twobuild_task_progress_test.go) hold this process's task progress reconciliation
// (RunTaskProgressReconciliation) at rest while a process of another build writes beside it, let
// it go again, and read what its loop has done, so the test waits on the loop's own barriers
// rather than on time. Each acts on the process the call reaches alone. Beside them stand two
// options the service takes from Deps, a shorter maintenance period (Deps.TaskProgressMaintenance)
// and a loop that takes no wake (Deps.TaskProgressWakesOff), so such a test reaches the round of
// the real maintenance tick without a minute's wait and with no event's wake ahead of it. A
// service built without Deps.TestHooks holds none of this: its worker is nil, every seam below is
// a nil check, the loop ticks every taskProgressMaintenance and takes every wake whatever Deps
// names, and every exported hook answers ErrTestHooksOff.

var (
	// ErrTaskProgressPauseArmed refuses a pause of the task progress worker while another is asked
	// of it or holds it.
	ErrTaskProgressPauseArmed = errors.New("a pause of the task progress worker is already asked or held")
	// ErrTaskProgressPauseNotArmed refuses a resume of a task progress worker no pause is asked of
	// or holds, and answers the pause a resume withdrew before the worker came to rest under it.
	ErrTaskProgressPauseNotArmed = errors.New("no pause of the task progress worker is asked or held")
)

// TaskProgressCause is what started a round of the task progress reconciliation's loop
// (runTaskProgressReconciliation).
type TaskProgressCause string

const (
	// TaskProgressBoot is the round the loop runs as it starts.
	TaskProgressBoot TaskProgressCause = "boot"
	// TaskProgressWake is a round a signal of the loop's wake started: an event commit or a
	// reconnect of its listener.
	TaskProgressWake TaskProgressCause = "wake"
	// TaskProgressMaintenance is a round the loop's maintenance tick started.
	TaskProgressMaintenance TaskProgressCause = "maintenance"
)

// TaskProgressPause is where a pause of the task progress worker stands.
type TaskProgressPause string

const (
	// TaskProgressRunning is a worker no pause is asked of: it runs rounds and waits between them.
	TaskProgressRunning TaskProgressPause = "running"
	// TaskProgressPausing is a worker a pause is asked of that has not yet come to rest under it:
	// a round it runs has not ended.
	TaskProgressPausing TaskProgressPause = "pausing"
	// TaskProgressPaused is a worker held at rest: its last round has ended, it holds no
	// transaction and no owner lock, and it takes no wake and no tick until it is resumed.
	TaskProgressPaused TaskProgressPause = "paused"
)

// TaskProgressWorkerState is what this process's task progress worker has done since the service
// started, as ReadTaskProgressWorker, PauseTaskProgressWorker and ResumeTaskProgressWorker answer
// it.
type TaskProgressWorkerState struct {
	// BootDone is whether the round the loop runs as it starts has ended.
	BootDone bool `json:"boot_done"`
	// Pause is where a pause of the worker stands.
	Pause TaskProgressPause `json:"pause" enum:"running,pausing,paused"`
	// Rounds is how many rounds the loop has ended, the boot round among them.
	Rounds int `json:"rounds"`
	// LastRound is the last round the loop ended, null before the boot round ends.
	LastRound *TaskProgressRound `json:"last_round"`
	// Maintenance is the period of the loop's maintenance tick, a Go duration.
	Maintenance string `json:"maintenance"`
	// Wakes is whether the loop takes the signals of its wake (false under
	// Deps.TaskProgressWakesOff).
	Wakes bool `json:"wakes"`
}

// TaskProgressRound is one round the loop ended: its number among the rounds since the service
// started, counting from 1, what started it, and whether it gave up with drift it could not lock
// or record left (reconcileTaskProgressRound).
type TaskProgressRound struct {
	Number    int               `json:"number"`
	Cause     TaskProgressCause `json:"cause" enum:"boot,wake,maintenance"`
	DriftLeft bool              `json:"drift_left"`
}

// taskProgressWorker is the test hooks' state of the task progress worker (testHooks.taskProgress).
type taskProgressWorker struct {
	// maintenance and wakesOff are Deps.TaskProgressMaintenance and Deps.TaskProgressWakesOff, which
	// New sets before the loop can start and nothing writes after.
	maintenance time.Duration
	wakesOff    bool
	// asked tells a loop waiting at rest that a pause was asked of it. It holds one signal, and a
	// send that finds it full is dropped: the loop looks for a pause each time it comes to rest and
	// each time it wakes, so one signal stands for any number.
	asked chan struct{}

	mu       sync.Mutex
	bootDone bool
	rounds   int
	last     *TaskProgressRound
	// pause is the pause asked of the worker or holding it, nil while none is.
	pause *taskProgressPause
}

// taskProgressPause is one pause of the worker: asked by PauseTaskProgressWorker, held once the
// loop comes to rest under it (holding closes), and ended by a resume (ended closes), which
// withdraws it where the loop never came to rest under it.
type taskProgressPause struct {
	held    bool
	holding chan struct{}
	ended   chan struct{}
}

func newTaskProgressWorker() *taskProgressWorker {
	return &taskProgressWorker{asked: make(chan struct{}, 1)}
}

// taskProgressWorker is the task progress worker's state, nil for a service without the test
// hooks.
func (h *testHooks) taskProgressWorker() *taskProgressWorker {
	if h == nil {
		return nil
	}
	return h.taskProgress
}

// interval is the period of the loop's maintenance tick: Deps.TaskProgressMaintenance where the
// test hooks hold one, taskProgressMaintenance otherwise.
func (w *taskProgressWorker) interval() time.Duration {
	if w == nil || w.maintenance <= 0 {
		return taskProgressMaintenance
	}
	return w.maintenance
}

// wakeOf is the wake the loop takes: wake itself, or nil, which no select takes, where the test
// hooks turned the loop's wakes off.
func (w *taskProgressWorker) wakeOf(wake <-chan struct{}) <-chan struct{} {
	if w != nil && w.wakesOff {
		return nil
	}
	return wake
}

// askedPause is the channel that tells the loop at rest a pause was asked of it, nil without the
// test hooks.
func (w *taskProgressWorker) askedPause() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.asked
}

// roundEnded records a round the loop ended, started by cause, and whether it left drift.
func (w *taskProgressWorker) roundEnded(cause TaskProgressCause, driftLeft bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rounds++
	if cause == TaskProgressBoot {
		w.bootDone = true
	}
	w.last = &TaskProgressRound{Number: w.rounds, Cause: cause, DriftLeft: driftLeft}
}

// holdIfPaused holds the loop, at rest, under the pause asked of it, until a resume ends that
// pause; with no pause asked it returns at once. The loop calls it only between rounds, with no
// transaction and no owner lock of its own open, so a pause is held only once the round that ran
// as it was asked has ended. It reports false when ctx ended while the loop was held.
func (w *taskProgressWorker) holdIfPaused(ctx context.Context) bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	pause := w.pause
	if pause == nil || pause.held {
		w.mu.Unlock()
		return true
	}
	pause.held = true
	close(pause.holding)
	w.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-pause.ended:
		return true
	}
}

// state is the worker's state now.
func (w *taskProgressWorker) state() TaskProgressWorkerState {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := TaskProgressWorkerState{
		BootDone:    w.bootDone,
		Pause:       TaskProgressRunning,
		Rounds:      w.rounds,
		Maintenance: w.interval().String(),
		Wakes:       !w.wakesOff,
	}
	if w.last != nil {
		last := *w.last
		state.LastRound = &last
	}
	switch {
	case w.pause == nil:
	case w.pause.held:
		state.Pause = TaskProgressPaused
	default:
		state.Pause = TaskProgressPausing
	}
	return state
}

// ReadTaskProgressWorker is what this process's task progress worker has done since the service
// started, and where a pause of it stands.
func (s *Service) ReadTaskProgressWorker() (TaskProgressWorkerState, error) {
	worker := s.hooks.taskProgressWorker()
	if worker == nil {
		return TaskProgressWorkerState{}, ErrTestHooksOff
	}
	return worker.state(), nil
}

// PauseTaskProgressWorker asks this process's task progress worker to pause, and answers once the
// loop holds at rest under the pause (holdIfPaused): after the round it runs as the pause is
// asked has ended, the boot round included, with no transaction and no owner lock of its own
// open. A held worker runs no round until ResumeTaskProgressWorker. A pause is asked of a worker
// that holds none, ErrTaskProgressPauseArmed otherwise. Where ctx ends before the loop comes to
// rest the pause is withdrawn and ctx's error answered; a resume that withdraws it first answers
// ErrTaskProgressPauseNotArmed here.
func (s *Service) PauseTaskProgressWorker(ctx context.Context) (TaskProgressWorkerState, error) {
	worker := s.hooks.taskProgressWorker()
	if worker == nil {
		return TaskProgressWorkerState{}, ErrTestHooksOff
	}
	if err := ctx.Err(); err != nil {
		return worker.state(), err
	}
	worker.mu.Lock()
	if worker.pause != nil {
		worker.mu.Unlock()
		return worker.state(), ErrTaskProgressPauseArmed
	}
	pause := &taskProgressPause{holding: make(chan struct{}), ended: make(chan struct{})}
	worker.pause = pause
	worker.mu.Unlock()
	select {
	case worker.asked <- struct{}{}:
	default:
	}
	select {
	case <-pause.holding:
		return worker.state(), nil
	case <-pause.ended:
		return worker.state(), ErrTaskProgressPauseNotArmed
	case <-ctx.Done():
		worker.mu.Lock()
		if pause.held {
			worker.mu.Unlock()
			return worker.state(), nil
		}
		if worker.pause != pause {
			worker.mu.Unlock()
			return worker.state(), ErrTaskProgressPauseNotArmed
		}
		worker.pause = nil
		close(pause.ended)
		worker.mu.Unlock()
		return worker.state(), ctx.Err()
	}
}

// ResumeTaskProgressWorker ends the pause asked of this process's task progress worker or holding
// it, ErrTaskProgressPauseNotArmed where none is. A held loop goes back to its wait for its wake
// or its tick: the resume runs no round and signals no wake, so the next round is the one the
// next wake or tick starts. A pause the loop had not yet come to rest under is withdrawn.
func (s *Service) ResumeTaskProgressWorker() (TaskProgressWorkerState, error) {
	worker := s.hooks.taskProgressWorker()
	if worker == nil {
		return TaskProgressWorkerState{}, ErrTestHooksOff
	}
	worker.mu.Lock()
	pause := worker.pause
	if pause == nil {
		worker.mu.Unlock()
		return worker.state(), ErrTaskProgressPauseNotArmed
	}
	worker.pause = nil
	close(pause.ended)
	worker.mu.Unlock()
	return worker.state(), nil
}
