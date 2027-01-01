package serverentry

import "log/slog"

// NewLogger returns a logger that writes through handler, the program's own handler with its
// writer, level, format and redaction already set. It reads no setting, changes nothing in the
// handler, and never replaces the process's default logger: a program that wants the logger as
// the default calls slog.SetDefault itself, once, after parsing.
func NewLogger(handler slog.Handler) *slog.Logger {
	if handler == nil {
		panic("serverentry: NewLogger needs the program's handler")
	}
	return slog.New(handler)
}
