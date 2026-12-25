// Package cireconcile stands in for a directory messages.txt names a writer of a message, whose
// files no longer write it.
package cireconcile

import "log/slog"

func reconciled() { slog.Info("reconciled") }
