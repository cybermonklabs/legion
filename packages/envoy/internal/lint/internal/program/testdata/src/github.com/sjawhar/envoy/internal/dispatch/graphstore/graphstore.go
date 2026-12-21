// Package graphstore declares a store writer, whose calls are effects of their callers; the
// writer itself does nothing a rule reads, so the summary keeps none of it.
package graphstore

import "context"

// Write writes the store.
func Write(ctx context.Context) {}
