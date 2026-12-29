// Package errorlines supplies the request logger for HTTP 500 cause lines without request-layer dependencies.
package errorlines

import (
	"context"
	"log/slog"
)

type errorLinesKey struct{}

// WithLogger gives request-scoped work the logger for its 500's ERROR lines.
// A nil logger preserves the context, so work outside a request keeps its direct logger.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if logger == nil || ctx.Value(errorLinesKey{}) == logger {
		return ctx
	}
	return context.WithValue(ctx, errorLinesKey{}, logger)
}

// Logger returns the request's ERROR logger, or direct when ctx carries none.
// A nil direct logger selects the current default logger.
func Logger(ctx context.Context, direct *slog.Logger) *slog.Logger {
	if logger, _ := ctx.Value(errorLinesKey{}).(*slog.Logger); logger != nil {
		return logger
	}
	if direct != nil {
		return direct
	}
	return slog.Default()
}
