//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
)

// The task progress worker's test hooks let a test of real server processes
// (cmd/dispatch's twobuild_task_progress_test.go) read what this process's task progress
// reconciliation (RunTaskProgressReconciliation) has done, so the test waits on its own barrier,
// the end of its boot round, rather than on time, and hold it at rest after that round and let it
// go again. Each acts on the process the call reaches alone. This build runs no round after the
// boot round (RunTaskProgressReconciliation runs the boot round only, until a trigger-fed
// replacement lands), so a pause holds a rest no round ends; the hooks keep the routes and
// the answer's shape of the contract (packages/contracts/schemas), which still names a maintenance
// round, as the comments of the types below say. A service built without Deps.TestHooks holds
// none of this: its worker is nil, every seam below is a nil check, and every exported hook
// answers ErrTestHooksOff.

var (
	// ErrTaskProgressPauseArmed refuses a pause of the task progress worker while another is asked
	// of it or holds it.
	ErrTaskProgressPauseArmed = errors.New("a pause of the task progress worker is already asked or held")
	// ErrTaskProgressPauseNotArmed refuses a resume of a task progress worker no pause is asked of
	// or holds, and answers the pause a resume withdrew before the worker came to rest under it.
	ErrTaskProgressPauseNotArmed = errors.New("no pause of the task progress worker is asked or held")
)

// TaskProgressCause is what started a round of the task progress reconciliation
// (RunTaskProgressReconciliation).
type TaskProgressCause string

// TaskProgressBoot is the round the reconciliation runs as it starts, the one round of this
// build: the contract's other cause, "maintenance", names a round a maintenance tick starts, and
// this build runs no such tick, so no round carries it.
const TaskProgressBoot TaskProgressCause = "boot"

// TaskProgressPause is where a pause of the task progress worker stands.
type TaskProgressPause string

const (
	// TaskProgressRunning is a worker no pause is asked of: it runs its boot round, or rests after
	// it.
	TaskProgressRunning TaskProgressPause = "running"
	// TaskProgressPausing is a worker a pause is asked of that has not yet come to rest under it:
	// its boot round has not ended.
	TaskProgressPausing TaskProgressPause = "pausing"
	// TaskProgressPaused is a worker held at rest: its boot round has ended, it holds no
	// transaction and no owner lock, and it stays held until it is resumed.
	TaskProgressPaused TaskProgressPause = "paused"
)

// TaskProgressWorkerState is what this process's task progress worker has done since the service
// started, as ReadTaskProgressWorker, PauseTaskProgressWorker and ResumeTaskProgressWorker answer
// it.
type TaskProgressWorkerState struct {
	// BootDone is whether the round the reconciliation runs as it starts has ended.
	BootDone bool `json:"boot_done"`
	// Pause is where a pause of the worker stands.
	Pause TaskProgressPause `json:"pause" enum:"running,pausing,paused"`
	// Rounds is how many rounds the reconciliation has ended: 0 or 1 in this build, which runs the
	// boot round alone.
	Rounds int `json:"rounds"`
	// LastRound is the last round the reconciliation ended, null before the boot round ends.
	LastRound *TaskProgressRound `json:"last_round"`
	// Maintenance names the period of a maintenance tick, a Go duration. This build runs no such
	// tick, so it is always the empty string, kept so the answer keeps the contract's shape.
	Maintenance string `json:"maintenance"`
}

// TaskProgressRound is one round the reconciliation ended: its number among the rounds since the
// service started, counting from 1, what started it, and whether it gave up with drift it could
// not lock or record left (reconcileTaskProgressRound). In this build it is the boot round alone:
// Number is 1 and Cause boot, though the contract's enum still names the maintenance cause.
type TaskProgressRound struct {
	Number    int               `json:"number"`
	Cause     TaskProgressCause `json:"cause" enum:"boot,maintenance"`
	DriftLeft bool              `json:"drift_left"`
}

// taskProgressWorker is the test hooks' state of the task progress worker (testHooks.taskProgress).
type taskProgressWorker struct {
	// asked tells a reconciliation at rest that a pause was asked of it. It holds one signal, and a
	// send that finds it full is dropped: the rest looks for a pause each time it begins and each
	// time it wakes, so one signal stands for any number.
	asked chan struct{}

	mu       sync.Mutex
	bootDone bool
	rounds   int
	last     *TaskProgressRound
	// pause is the pause asked of the worker or holding it, nil while none is.
	pause *taskProgressPause
}

// taskProgressPause is one pause of the worker: asked by PauseTaskProgressWorker, held once the
// reconciliation comes to rest under it (holding closes), and ended by a resume (ended closes),
// which withdraws it where the reconciliation never came to rest under it.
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

// askedPause is the channel that tells the reconciliation at rest a pause was asked of it, nil
// without the test hooks.
func (w *taskProgressWorker) askedPause() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.asked
}

// bootRoundEnded records that the boot round has ended, and whether it left drift.
func (w *taskProgressWorker) bootRoundEnded(driftLeft bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rounds++
	w.bootDone = true
	w.last = &TaskProgressRound{Number: w.rounds, Cause: TaskProgressBoot, DriftLeft: driftLeft}
}

// endedWhileHeld holds the reconciliation, at rest, under the pause asked of it, until a resume
// ends that pause; with no pause asked it returns at once. The reconciliation calls it only at
// rest after its boot round, with no transaction and no owner lock of its own open, so a pause
// asked during that round is held only once the round has ended. It reports whether ctx ended
// while it was held.
func (w *taskProgressWorker) endedWhileHeld(ctx context.Context) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	pause := w.pause
	if pause == nil || pause.held {
		w.mu.Unlock()
		return false
	}
	pause.held = true
	close(pause.holding)
	w.mu.Unlock()
	select {
	case <-ctx.Done():
		return true
	case <-pause.ended:
		return false
	}
}

// state is the worker's state now.
func (w *taskProgressWorker) state() TaskProgressWorkerState {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := TaskProgressWorkerState{
		BootDone: w.bootDone,
		Pause:    TaskProgressRunning,
		Rounds:   w.rounds,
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
// reconciliation holds at rest under the pause (endedWhileHeld): after its boot round has ended, at
// once where it had, with no transaction and no owner lock of its own open. A held worker stays
// held until ResumeTaskProgressWorker. A pause is asked of a worker that holds none,
// ErrTaskProgressPauseArmed otherwise. Where ctx ends before the reconciliation comes to rest the
// pause is withdrawn and ctx's error answered; a resume that withdraws it first answers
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
// it, ErrTaskProgressPauseNotArmed where none is. A held reconciliation goes back to its rest: the
// resume runs no round, and no round follows in this build. A pause the reconciliation had not yet
// come to rest under is withdrawn.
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
