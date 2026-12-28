// Package serverheader knows the headers that the NATS server acts on, and holds the rule for a
// message that carries one: no other header's key, and no header's value, may hold the name of one.
//
// The list is every header that nats-server v2.15.4 acts on in a message that a client publishes and
// that the client can set, but for two. The server itself refuses a message whose Nats-Stream-Source has
// a value, and stores nothing of it. And traceparent, in upper or lower case, sends a trace only in an
// account that has a trace destination, which none of Envoy's has. Without one it does no more than let
// the server add a header that turns tracing off, where the message has a Nats-Trace-Origin-Account too.
// Another version of the server is read for its own before the list serves it, so the list's test names
// the version.
package serverheader

import (
	"errors"
	"iter"
	"slices"
	"strings"
)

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
	"Nats-Request-Info",
	"Nats-Trace-Dest",
	"Nats-Trace-Only",
}

// Names is every header that the NATS server acts on and that a client can set, spelled as the server
// knows it. A header spelled otherwise is none of the server's.
func Names() iter.Seq[string] { return slices.Values(names[:]) }

// ErrNamed is the refusal of a message whose headers Check, or a stricter writer, does not take. The
// same message is refused however often it is sent.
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
