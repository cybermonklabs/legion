// Package bus stands in for a package of messages.txt's writers: connect.go writes its message.
package bus

import "log/slog"

func connected() { slog.Info("envoy nats connected") }
