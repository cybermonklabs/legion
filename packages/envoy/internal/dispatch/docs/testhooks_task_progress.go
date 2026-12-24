package docs

import (
	"context"
	"errors"
	"sync"
)

var (
	ErrTaskProgressPauseArmed    = errors.New("a pause of the task progress worker is already asked or held")
	ErrTaskProgressPauseNotArmed = errors.New("no pause of the task progress worker is asked or held")
)

type TaskProgressCause string

const (
	TaskProgressBoot TaskProgressCause = "boot"
	TaskProgressOwed TaskProgressCause = "owed"
)

type TaskProgressPause string

const (
	TaskProgressRunning TaskProgressPause = "running"
	TaskProgressPausing TaskProgressPause = "pausing"
	TaskProgressPaused  TaskProgressPause = "paused"
)

type TaskProgressWorkerState struct {
	BootDone  bool               `json:"boot_done"`
	Pause     TaskProgressPause  `json:"pause" enum:"running,pausing,paused"`
	Rounds    int                `json:"rounds"`
	LastRound *TaskProgressRound `json:"last_round"`
}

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

func (s *Service) ReadTaskProgressWorker() (TaskProgressWorkerState, error) {
	worker := s.hooks.taskProgressWorker()
	if worker == nil {
		return TaskProgressWorkerState{}, ErrTestHooksOff
	}
	return worker.state(), nil
}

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
