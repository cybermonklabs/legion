package leasetest

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/rolelease"
)

var errNoAnswer = errors.New("leasetest: the fake executor has no answer for this execution")

// ExecutorAnswer is one answer that the fake executor gives an execution.
type ExecutorAnswer struct {
	Result rolelease.ExecutionResult
	Err    error
}

// Held is an answer that the fake executor gives only once a test releases it.
type Held struct {
	release chan struct{}
	once    sync.Once
}

// Release lets the held execution answer.
func (h *Held) Release() { h.once.Do(func() { close(h.release) }) }

type scripted struct {
	answer ExecutorAnswer
	held   *Held
}

// Executor is the fake no-lease executor. It records every call, answers each from its queue of
// scripted answers in order, and then from the answer that Always set; an execution with no answer
// fails. A held answer blocks its execution until Release or the end of its context.
type Executor struct {
	mu      sync.Mutex
	journal *Journal
	queue   []scripted
	always  *ExecutorAnswer
	calls   []rolelease.ExecutorAction
}

// NewExecutor returns an executor with no scripted answer that records its calls in journal,
// which can be nil.
func NewExecutor(journal *Journal) *Executor { return &Executor{journal: journal} }

// Answer queues answers for the next executions.
func (e *Executor) Answer(answers ...ExecutorAnswer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range answers {
		e.queue = append(e.queue, scripted{answer: a})
	}
}

// Hold queues an answer that its execution gives only after Release.
func (e *Executor) Hold(answer ExecutorAnswer) *Held {
	e.mu.Lock()
	defer e.mu.Unlock()
	held := &Held{release: make(chan struct{})}
	e.queue = append(e.queue, scripted{answer: answer, held: held})
	return held
}

// Always sets the answer of every execution after the queue.
func (e *Executor) Always(answer ExecutorAnswer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.always = &answer
}

// Calls returns every execution's action, in the order they came.
func (e *Executor) Calls() []rolelease.ExecutorAction {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

// Execute records action and gives its scripted answer.
func (e *Executor) Execute(ctx context.Context, action rolelease.ExecutorAction) (rolelease.ExecutionResult, error) {
	e.mu.Lock()
	e.calls = append(e.calls, action)
	e.journal.call(action)
	var next scripted
	switch {
	case len(e.queue) > 0:
		next, e.queue = e.queue[0], e.queue[1:]
	case e.always != nil:
		next = scripted{answer: *e.always}
	default:
		e.mu.Unlock()
		return rolelease.ExecutionResult{}, errNoAnswer
	}
	e.mu.Unlock()
	if next.held != nil {
		select {
		case <-next.held.release:
		case <-ctx.Done():
			return rolelease.ExecutionResult{}, ctx.Err()
		}
	}
	return next.answer.Result, next.answer.Err
}
