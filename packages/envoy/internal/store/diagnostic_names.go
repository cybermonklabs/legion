package store

import (
	"fmt"
	"strings"
)

// A registration can record one failure per cached role lane from a request of up to 4 MiB.
// Bound both each quoted name and the aggregate list before the cause outlives that request.
const (
	diagnosticNameBytes = 128
	diagnosticListBytes = 512
)

// DiagnosticName copies the retained text so a short diagnostic cannot pin a request-sized string.
func DiagnosticName(name string) string {
	if len(name) <= diagnosticNameBytes {
		return strings.Clone(name)
	}
	return fmt.Sprintf("%s… (%d bytes)", strings.ToValidUTF8(name[:diagnosticNameBytes], ""), len(name))
}

// DiagnosticNames bounds the aggregate as well as its elements: an unbounded join would retain
// caller-sized text even when every individual name was truncated.
func DiagnosticNames(names []string) string {
	var b strings.Builder
	for i, name := range names {
		quoted := DiagnosticName(name)
		if i > 0 && b.Len()+len(", ")+len(quoted) > diagnosticListBytes {
			_, _ = fmt.Fprintf(&b, " and %d more", len(names)-i)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(quoted)
	}
	return b.String()
}
