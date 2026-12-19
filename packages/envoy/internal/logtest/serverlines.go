package logtest

import "github.com/sjawhar/envoy/dispatchlog"

// Line is one log line of a server process's output, read by dispatchlog.
type Line = dispatchlog.Line

// ServerLines reads complete lines in the Cloud form's keys through dispatchlog.ServerLines.
func ServerLines(output string) []Line {
	return dispatchlog.ServerLines(output)
}

// ServerLinesEitherForm also reads the text lines an earlier build's server writes.
func ServerLinesEitherForm(output string) []Line {
	return dispatchlog.ServerLinesEitherForm(output)
}
