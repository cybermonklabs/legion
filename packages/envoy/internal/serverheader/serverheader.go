// Package serverheader knows the headers that the NATS server acts on, and holds the rule for a
// message that carries one: no other header's key, and no header's value, may hold the name of one.
package serverheader

import (
	"errors"
	"slices"
	"strings"
)

// names is every header that nats-server v2.15.4 reads from a message it stores and that a client
// can set: server/stream.go, and Nats-Required-Api-Level of server/jetstream_api.go.
var names = [...]string{
	"Nats-Msg-Id",
	"Nats-Expected-Stream",
	"Nats-Expected-Last-Sequence",
	"Nats-Expected-Last-Subject-Sequence",
	"Nats-Expected-Last-Subject-Sequence-Subject",
	"Nats-Expected-Last-Msg-Id",
	"Nats-Rollup",
	"Nats-TTL",
	"Nats-Marker-Reason",
	"Nats-Incr",
	"Nats-Counter-Sources",
	"Nats-Batch-Id",
	"Nats-Batch-Sequence",
	"Nats-Batch-Commit",
	"Nats-Schedule",
	"Nats-Schedule-Time-Zone",
	"Nats-Schedule-TTL",
	"Nats-Schedule-Rollup",
	"Nats-Schedule-Target",
	"Nats-Schedule-Source",
	"Nats-Schedule-Next",
	"Nats-Scheduler",
	"Nats-Required-Api-Level",
	"KV-Operation",
}

// ErrNamed is the refusal of a message whose headers Check does not take. The same message is
// refused however often it is sent.
var ErrNamed = errors.New("a header's key or value may not hold the name of a header that the NATS server acts on")

// Named reports whether text holds the name of a header that the NATS server acts on. Upper and
// lower case differ, as they do to the server.
func Named(text string) bool {
	for _, name := range names {
		if strings.Contains(text, name) {
			return true
		}
	}
	return false
}

// Check answers ErrNamed for a message that carries a header the NATS server acts on while the key
// of any other header, or the value of any header, holds the name of one (Named). A message that
// carries none of the server's headers passes, whatever its headers hold.
func Check(header map[string][]string) error {
	carries := false
	for key := range header {
		if slices.Contains(names[:], key) {
			carries = true
			break
		}
	}
	if !carries {
		return nil
	}
	for key, values := range header {
		if (!slices.Contains(names[:], key) && Named(key)) || slices.ContainsFunc(values, Named) {
			return ErrNamed
		}
	}
	return nil
}
