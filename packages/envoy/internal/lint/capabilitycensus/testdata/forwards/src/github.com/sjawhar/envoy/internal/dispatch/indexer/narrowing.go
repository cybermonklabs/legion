package indexer

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The values the census narrows to what a route can hold, each read from the stored rows: a
// Stepper's production implementation (indexertest's only a test imports), steps a route passes
// to a call that captures them or stores them, and closers a route converts to io.Closer.

// narrowPool is the pool the narrowing rows read.
var narrowPool *pgxpool.Pool

// Stepper runs one step.
type Stepper interface {
	Step(ctx context.Context) error
}

type poolStepper struct{}

func (poolStepper) Step(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from stepper").Scan(&held)
}

// NewStepper is the production Stepper.
func NewStepper() Stepper { return poolStepper{} }

// OwnStep and OtherStep are the steps two routes pass a capturing call, each its own.
func OwnStep(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from own_step").Scan(&held)
}

func OtherStep(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from other_step").Scan(&held)
}

// Later runs, when asked, the steps it was given.
type Later struct{ steps []func(context.Context) error }

// Add keeps step for Run.
func (l *Later) Add(step func(context.Context) error) { l.steps = append(l.steps, step) }

// Run runs each step it was given.
func (l *Later) Run(ctx context.Context) error {
	for _, step := range l.steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// LaterOwn and LaterOther are the steps two routes give a Later; LaterStartup is the one the
// package's own wiring gives Startup, which no route runs.
func LaterOwn(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from later_own").Scan(&held)
}

func LaterOther(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from later_other").Scan(&held)
}

func LaterStartup(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from later_startup").Scan(&held)
}

// Startup is the Later the package's wiring fills.
var Startup Later

var _ = wireStartup()

// wireStartup gives Startup its step, as a server's wiring does before any route runs.
func wireStartup() bool {
	Startup.Add(LaterStartup)
	return true
}

// StepError is a step's refusal, which package api's writer maps to 409 STEP_REFUSED.
type StepError struct{ Step string }

func (e *StepError) Error() string { return e.Step }

// The closers, each converted to io.Closer in one form: assigned, passed as an argument,
// returned, stored into a field, into a map, into a slice and sent on a channel, and given a
// generic function as its type argument; closeOther by another route alone, closeStartup by a
// package-level declaration.
type (
	closeAssigned struct{}
	closeArgument struct{}
	closeReturned struct{}
	closeField    struct{}
	closeMapped   struct{}
	closeSliced   struct{}
	closeSent     struct{}
	closeGeneric  struct{}
	closeOther    struct{}
	closeStartup  struct{}
)

func (closeAssigned) Close() error {
	return &StepError{Step: "close_assigned"}
}
func (closeArgument) Close() error {
	return &StepError{Step: "close_argument"}
}
func (closeReturned) Close() error {
	return &StepError{Step: "close_returned"}
}
func (closeField) Close() error  { return &StepError{Step: "close_field"} }
func (closeMapped) Close() error { return &StepError{Step: "close_mapped"} }
func (closeSliced) Close() error { return &StepError{Step: "close_sliced"} }
func (closeSent) Close() error   { return &StepError{Step: "close_sent"} }
func (closeGeneric) Close() error {
	return &StepError{Step: "close_generic"}
}
func (closeOther) Close() error { return &StepError{Step: "close_other"} }
func (closeStartup) Close() error {
	return &StepError{Step: "close_startup"}
}

// touch writes a row, so the summaries keep each closer's function, the place its conversion is
// read at.
func touch() { _, _ = narrowPool.Exec(context.Background(), "update closers set touched = true") }

// StartupCloser is converted by its declaration, which runs before any route.
var StartupCloser io.Closer = closeStartup{}

func AssignedCloser() io.Closer {
	touch()
	var held io.Closer
	held = closeAssigned{}
	return held
}

func keepCloser(closer io.Closer) io.Closer { return closer }

func ArgumentCloser() io.Closer {
	touch()
	return keepCloser(closeArgument{})
}

func ReturnedCloser() io.Closer {
	touch()
	return closeReturned{}
}

type closerField struct{ closer io.Closer }

func FieldCloser() io.Closer {
	touch()
	var held closerField
	held.closer = closeField{}
	return held.closer
}

func MappedCloser() io.Closer {
	touch()
	held := map[string]io.Closer{"closer": closeMapped{}}
	return held["closer"]
}

func SlicedCloser() io.Closer {
	touch()
	var held []io.Closer
	held = append(held, closeSliced{})
	return held[0]
}

func SentCloser() io.Closer {
	touch()
	held := make(chan io.Closer, 1)
	held <- closeSent{}
	return <-held
}

func genericCloser[T io.Closer](closer T) io.Closer { return closer }

func GenericCloser() io.Closer {
	touch()
	return genericCloser(closeGeneric{})
}

func OtherCloser() io.Closer {
	touch()
	return closeOther{}
}

// TableStep is the step a route's table holds, which the route runs through a range over the
// table.
func TableStep(ctx context.Context) error {
	touch()
	return &StepError{Step: "table"}
}

// closeTyped is converted only inside the generic type closerOf, whose instantiation with it is
// the one place the module names it as a type argument.
type closeTyped struct{}

func (closeTyped) Close() error {
	return &StepError{Step: "close_typed"}
}

type closerOf[T io.Closer] struct{ closer T }

func (c closerOf[T]) held() io.Closer { return c.closer }

func TypedCloser() io.Closer {
	touch()
	return closerOf[closeTyped]{closer: closeTyped{}}.held()
}

// Steps runs, in Run, the steps it was given. Each value is one run's own, a route's or the
// package's wiring's, which no package-level variable or other type's field holds, so Census
// names it a request-scoped type.
type Steps struct{ steps []func(context.Context) error }

// Add keeps step for Run.
func (s *Steps) Add(step func(context.Context) error) { s.steps = append(s.steps, step) }

// Run runs each step it was given.
func (s *Steps) Run(ctx context.Context) error {
	for _, step := range s.steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// LaterBoth is the step AddBoth gives a Steps. The package's wiring calls AddBoth too, into a
// Steps of its own, so only the route that calls AddBoth runs LaterBoth.
func LaterBoth(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from later_both").Scan(&held)
}

// AddBoth gives steps its step, for a route and for the package's wiring alike.
func AddBoth(steps *Steps) { steps.Add(LaterBoth) }

var _ = bootBoth()

// bootBoth runs a Steps of its own, as a server's wiring does before any route runs.
func bootBoth() bool {
	var steps Steps
	AddBoth(&steps)
	return steps.Run(context.Background()) == nil
}

// StepsOther is the step another route gives a Steps of its own.
func StepsOther(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from steps_other").Scan(&held)
}

// HookB is the step one route adds to the hooks the server keeps, which another route runs.
func HookB(ctx context.Context) error {
	var held string
	return narrowPool.QueryRow(ctx, "select a from hook_b").Scan(&held)
}
