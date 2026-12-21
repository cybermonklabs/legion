package indexer

import (
	"bufio"
	"context"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Titler reads a title; the module's only Titler is poolTitler, so a call of Title is followed
// into it.
type Titler interface {
	Title(ctx context.Context, key string) error
}

type poolTitler struct{ pool *pgxpool.Pool }

// Title answers pgx.ErrNoRows where no row is found.
func (t poolTitler) Title(ctx context.Context, key string) error {
	var title string
	return t.pool.QueryRow(ctx, "select title from titles where key = $1", key).Scan(&title)
}

// NewTitler is the Titler of pool.
func NewTitler(pool *pgxpool.Pool) Titler { return poolTitler{pool: pool} }

// Flusher flushes; a bufio.Writer is one, so a type outside the module can be its value and a call
// of Flush is unread.
type Flusher interface {
	Flush() error
}

type poolFlusher struct{ pool *pgxpool.Pool }

// Flush answers pgx.ErrNoRows where no row is found.
func (f poolFlusher) Flush() error {
	var title string
	return f.pool.QueryRow(context.Background(), "select title from titles where key = 'flushed'").Scan(&title)
}

// NewFlusher is a Flusher of pool, or a buffered writer.
func NewFlusher(pool *pgxpool.Pool, buffered bool) Flusher {
	if buffered {
		return bufio.NewWriter(io.Discard)
	}
	return poolFlusher{pool: pool}
}

// TitleStep is a step that reads key's title: its not-found is the read's.
func TitleStep(pool *pgxpool.Pool, key string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		var title string
		return pool.QueryRow(ctx, "select title from steps where key = $1", key).Scan(&title)
	}
}

// ReturnedStep calls the step a call returns.
func ReturnedStep(ctx context.Context, pool *pgxpool.Pool, key string) error {
	step := TitleStep(pool, key)
	return step(ctx)
}

// Step is a step its caller hands on.
type Step func(ctx context.Context) error

// Run calls its receiver: its error is the error of the step the call's receiver is.
func (step Step) Run(ctx context.Context) error { return step(ctx) }

// ReceiverStep runs a step as a receiver.
func ReceiverStep(ctx context.Context, pool *pgxpool.Pool, key string) error {
	return Step(TitleStep(pool, key)).Run(ctx)
}

// CapturedStep calls, in a literal, the step it is given, which the literal captures.
func CapturedStep(ctx context.Context, step func(ctx context.Context) error) error {
	run := func() error { return step(ctx) }
	return run()
}

// UsesCaptured hands CapturedStep its step.
func UsesCaptured(ctx context.Context, pool *pgxpool.Pool, key string) error {
	return CapturedStep(ctx, TitleStep(pool, key))
}

// stepper holds a step that only a function literal is written into.
type stepper struct {
	step func(ctx context.Context) error
}

func newStepper(pool *pgxpool.Pool, key string) stepper {
	return stepper{step: func(ctx context.Context) error {
		var title string
		return pool.QueryRow(ctx, "select title from stepped where key = $1", key).Scan(&title)
	}}
}

// StoredStep calls the step a field holds.
func StoredStep(ctx context.Context, pool *pgxpool.Pool, key string) error {
	return newStepper(pool, key).step(ctx)
}

// Queue holds the steps Add writes, each Add's parameter.
type Queue struct {
	steps []func(ctx context.Context) error
}

// Add queues step.
func (q *Queue) Add(step func(ctx context.Context) error) { q.steps = append(q.steps, step) }

// Run calls each step queued, in turn.
func (q *Queue) Run(ctx context.Context) error {
	for _, step := range q.steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// QueuedStep runs a queue of one step.
func QueuedStep(ctx context.Context, pool *pgxpool.Pool, key string) error {
	var q Queue
	q.Add(TitleStep(pool, key))
	return q.Run(ctx)
}

// opened holds a step written from a function literal and from an element of a map, a value
// the census cannot follow.
type opened struct {
	step func(ctx context.Context) error
}

func newOpened(pool *pgxpool.Pool) opened {
	return opened{step: func(ctx context.Context) error {
		var title string
		return pool.QueryRow(ctx, "select title from opened where key = 'x'").Scan(&title)
	}}
}

// OpenStep calls the step of a map's element that it writes into opened.
func OpenStep(ctx context.Context, steps map[string]func(ctx context.Context) error, key string) error {
	o := opened{step: steps[key]}
	return o.step(ctx)
}

// OpenedStep calls the step newOpened writes.
func OpenedStep(ctx context.Context, pool *pgxpool.Pool) error {
	return newOpened(pool).step(ctx)
}

// OnTitle is a step the server's main package writes too.
var OnTitle = func(ctx context.Context) error { return nil }

// stepPool is the pool the steps of stepsByKind read.
var stepPool *pgxpool.Pool

// stepsByKind holds the step of each kind: a function literal alone.
var stepsByKind = map[string]func(ctx context.Context) error{
	"title": func(ctx context.Context) error {
		var title string
		return stepPool.QueryRow(ctx, "select title from kinds where key = 'title'").Scan(&title)
	},
}

// KindStep calls the step of kind, which it reads with a comma-ok index, or else OnTitle.
func KindStep(ctx context.Context, kind string) error {
	if step, ok := stepsByKind[kind]; ok {
		return step(ctx)
	}
	return OnTitle(ctx)
}
