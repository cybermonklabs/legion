package logtest

import "github.com/sjawhar/envoy/dispatchlog"

// Line is one log line of a server process's output, read by dispatchlog.
type Line = dispatchlog.Line

// ServerLines reads the complete lines of a server process's output through
// dispatchlog.ServerLines. The server writes slog's text, and its writers with handlers of their
// own write slog's JSON, so this reader takes every form: those two and the Cloud form.
func ServerLines(output string) []Line {
	return dispatchlog.ServerLines(output)
}

// ServerLinesEitherForm reads the lines of a build other than this tree's through
// dispatchlog.ServerLinesEitherForm, which reads every form a build of the server writes.
func ServerLinesEitherForm(output string) []Line {
	return dispatchlog.ServerLinesEitherForm(output)
}
