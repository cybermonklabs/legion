package docs

import (
	"context"
	"errors"
	"sync"
)

var (
	// ErrTaskProgressPauseArmed refuses a pause of the task progress worker while another is asked
	// of it or holds it.
	ErrTaskProgressPauseArmed = errors.New("a pause of the task progress worker is already asked or held")
	// ErrTaskProgressPauseNotArmed refuses a resume of a task progress worker no pause is asked of
	// or holds, and answers the pause a resume withdrew before the worker came to rest under it.
	ErrTaskProgressPauseNotArmed = errors.New("no pause of the task progress worker is asked or held")
)

// TaskProgressCause is what started a round of the task progress reconciliation's loop
// (RunTaskProgressReconciliation).
type TaskProgressCause string

const (
	// TaskProgressBoot is the round the loop runs as it starts.
	TaskProgressBoot TaskProgressCause = "boot"
	// TaskProgressOwed is a round a wake or a due time started: a notification that a commit owed
	// an issue its count, a change of the registry's membership, the listener hub's signal after a
	// LISTEN, or the retry of an issue a round could not lock or record.
	TaskProgressOwed TaskProgressCause = "owed"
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
	// transaction and no owner lock, and it runs no round, whatever wakes it, until it is resumed.
	TaskProgressPaused TaskProgressPause = "paused"
)

// TaskProgressWorkerState is what this process's task progress worker has done since the service
// started, as ReadTaskProgressWorker, PauseTaskProgressWorker and ResumeTaskProgressWorker answer
// it.
type TaskProgressWorkerState struct {
	BootDone  bool               `json:"boot_done"`
	Pause     TaskProgressPause  `json:"pause" enum:"running,pausing,paused"`
	Rounds    int                `json:"rounds"`
	LastRound *TaskProgressRound `json:"last_round"`
}

// TaskProgressRound is one round the loop ended: its number among the rounds since the service
// started, counting from 1, what started it, and whether it left an owed issue it could not lock
// or record.
type TaskProgressRound struct {
	Number    int               `json:"number"`
	Cause     TaskProgressCause `json:"cause" enum:"boot,owed"`
	DriftLeft bool              `json:"drift_left"`
}

type taskProgressWorker struct {
	asked chan struct{}

	mu       sync.Mutex
	bootDone bool
	rounds   int
	last     *TaskProgressRound
	pause    *taskProgressPause
}

type taskProgressPause struct {
	held    bool
	holding chan struct{}
	ended   chan struct{}
}

func newTaskProgressWorker() *taskProgressWorker {
	return &taskProgressWorker{asked: make(chan struct{}, 1)}
}

func (h *testHooks) taskProgressWorker() *taskProgressWorker {
	if h == nil {
		return nil
	}
	return h.taskProgress
}

func (w *taskProgressWorker) askedPause() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.asked
}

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

func (w *taskProgressWorker) holdIfPaused(ctx context.Context) {
	if w == nil {
		return
	}
	w.mu.Lock()
	pause := w.pause
	if pause == nil || pause.held {
		w.mu.Unlock()
		return
	}
	pause.held = true
	close(pause.holding)
	w.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-pause.ended:
	}
}

func (w *taskProgressWorker) state() TaskProgressWorkerState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stateLocked()
}

func (w *taskProgressWorker) stateLocked() TaskProgressWorkerState {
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
// it, ErrTaskProgressPauseNotArmed where none is, and answers the worker's state as the resume
// left it. The held pass goes on: it runs a round only for a signal of the loop's channels that
// came with the pause or while it held, or a due time that came, and otherwise goes back to its
// wait. A pause the loop had not yet come to rest under is withdrawn.
func (s *Service) ResumeTaskProgressWorker() (TaskProgressWorkerState, error) {
	worker := s.hooks.taskProgressWorker()
	if worker == nil {
		return TaskProgressWorkerState{}, ErrTestHooksOff
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	pause := worker.pause
	if pause == nil {
		return worker.stateLocked(), ErrTaskProgressPauseNotArmed
	}
	worker.pause = nil
	close(pause.ended)
	return worker.stateLocked(), nil
}
