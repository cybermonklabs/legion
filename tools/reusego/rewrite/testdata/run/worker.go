package run

import (
	"context"
	"runtime/pprof"
)

// Looper does the work it is sent in one call that never returns to be entered again.
type Looper struct {
	jobs chan chan int
}

// StartLooper starts a worker that every caller of Do shares.
func StartLooper() *Looper {
	l := &Looper{jobs: make(chan chan int)}
	go l.loop()
	return l
}

func (l *Looper) loop() {
	for answer := range l.jobs {
		answer <- answered
	}
}

// answered is what the worker answers.
const answered = 7

// Do gives the worker one job and returns its answer.
func (l *Looper) Do() int {
	answer := make(chan int)
	l.jobs <- answer
	return <-answer
}

// StartUnlabelled starts a worker that loses the label of whoever started it and then serves.
func StartUnlabelled() *Looper {
	l := &Looper{jobs: make(chan chan int)}
	go l.unlabelled()
	return l
}

func (l *Looper) unlabelled() {
	pprof.SetGoroutineLabels(context.Background())
	for answer := range l.jobs {
		answer <- answered
	}
}

// StartCaller starts a worker that calls a function for each job.
func StartCaller() *Looper {
	l := &Looper{jobs: make(chan chan int)}
	go l.call()
	return l
}

func (l *Looper) call() {
	for answer := range l.jobs {
		answer <- called()
	}
}

func called() int { return answered }

// Finished runs a goroutine to its end.
func Finished() int {
	answer := make(chan int)
	go func() { answer <- finished() }()
	return <-answer
}

func finished() int { return answered }
