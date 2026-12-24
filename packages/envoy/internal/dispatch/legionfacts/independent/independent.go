package independent

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Scope struct {
	Project string
}

func (s Scope) String() string { return s.Project }

type Window struct {
	From time.Time
	To   time.Time
}

func (w Window) String() string {
	from := "beginning"
	if !w.From.IsZero() {
		from = w.From.UTC().Format(time.RFC3339)
	}
	return from + " to " + w.To.UTC().Format(time.RFC3339)
}

type Facts struct {
	PhaseHours   map[string]float64
	WorkHours    float64
	ReviewRounds int
	Root         bool
	Tree         string
	StepBars     map[string]float64
}

func (f Facts) ZeroHours() bool {
	if f.WorkHours != 0 {
		return false
	}
	for _, hours := range f.PhaseHours {
		if hours != 0 {
			return false
		}
	}
	return true
}

type Reading struct {
	Scope      Scope
	Window     Window
	Issues     map[string]Facts
	OtherSteps []string
}

func Read(ctx context.Context, db store.Queryer, scope Scope, window Window) (Reading, error) {
	if !window.From.IsZero() {
		return Reading{}, fmt.Errorf("independent.Read covers the whole history up to To; non-zero Window.From %s is unsupported", window.From.UTC().Format(time.RFC3339))
	}
	if window.To.IsZero() {
		return Reading{}, fmt.Errorf("independent.Read requires a non-zero Window.To")
	}
	held, err := readPopulation(ctx, db, scope, window)
	if err != nil {
		return Reading{}, err
	}
	measured := newReading(held)
	issues := map[string]Facts{}
	var otherSteps []string
	for _, key := range held.keys {
		if !held.issues[key].worked() {
			continue
		}
		issues[key] = measured.factsOf(key)
		if held.issues[key].otherSteps() {
			otherSteps = append(otherSteps, key)
		}
	}
	return Reading{Scope: scope, Window: window, Issues: issues, OtherSteps: otherSteps}, nil
}
