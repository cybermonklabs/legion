package router

import "github.com/sjawhar/envoy/internal/fanout/scan"

// MarksGate is the marks gate of the owner's partition.
func (o *Owner) MarksGate() scan.MarksGate { return o.p.MarksGate() }
