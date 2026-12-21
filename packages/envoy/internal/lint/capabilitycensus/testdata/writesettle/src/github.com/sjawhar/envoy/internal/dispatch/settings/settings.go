// Package settings holds the strategy's settings, which getters that call nothing answer, and a
// hook the strategy fires.
package settings

import (
	"context"
	"os"
)

// Window is the window a proof is good for.
type Window struct{}

// Seconds answers the window from a constant: it calls nothing, so no summary keeps it.
func (Window) Seconds() int { return 30 }

// skew is a getter of an unexported type, which an importer's export data omits: its summary
// lists it as running nothing.
type skew struct{}

func (skew) Seconds() int { return 5 }

// lockName is unexported, so no summary lists it, whatever it runs.
func lockName() string { return "step.lock" }

// Cleanup is a hook the strategy fires, which removes a file: a call outside the module that its
// summary holds.
type Cleanup struct{}

func (Cleanup) Fire(ctx context.Context) error { return os.Remove("step.lock") }
