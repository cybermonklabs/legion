package legionfacts

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// ComputeProject computes a project's facts, the consumer's computation, off the read path: the
// control of the first rule's search.
func ComputeProject(project string) Row {
	population := metrics.ReadProject(project)                        // allowed: a file off the read path
	return Row{Facts: metrics.Compute(population), Start: time.Now()} // allowed: a file off the read path
}
