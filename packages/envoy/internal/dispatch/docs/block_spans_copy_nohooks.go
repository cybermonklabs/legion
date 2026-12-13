//go:build !testhooks

package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// copyHooks is empty: the production build's block texts copy runs no test hook. The testhooks
// build's twin holds the hooks a test sets.
type copyHooks struct{}

// batchHook answers nil: the production build runs nothing in a locked batch.
func (copyHooks) batchHook() func(context.Context, copyEvent) error { return nil }

// verifyHook answers nil: the production build runs nothing in a check range.
func (copyHooks) verifyHook() func(context.Context, copyEvent) error { return nil }

// oversizedHook answers nil: the production build runs nothing in a large key's transaction.
func (copyHooks) oversizedHook() func(context.Context, copyEvent) error { return nil }

// owedHook answers nil: the production build runs nothing in an owed entry's transaction.
func (copyHooks) owedHook() func(context.Context, copyEvent) error { return nil }

// oversizedDeadline answers scaled: the production build runs a large key's transaction under
// its scaled deadline.
func (copyHooks) oversizedDeadline(scaled time.Duration) time.Duration { return scaled }

// planRead runs nothing: the production build waits for nothing inside a plan.
func (copyHooks) planRead(context.Context, copyEvent) {}

// owedEntry runs nothing: the production build waits for nothing before an owed entry's delete.
func (copyHooks) owedEntry(context.Context, copyEvent) error { return nil }

// stops answers false: only a stop of the process ends the production build's tick early.
func (copyHooks) stops(copyEvent) bool { return false }

// serverVersionOf answers read: the production build goes by the server's own version.
func (copyHooks) serverVersionOf(read int) int { return read }

// holdOverride answers nil: the production build uses refs.HoldTexts.
func (copyHooks) holdOverride() func([]string, []*string) []refs.BlockSpan { return nil }

// clockOverride answers nil: the production build uses the service clock.
func (copyHooks) clockOverride() func() time.Time { return nil }
