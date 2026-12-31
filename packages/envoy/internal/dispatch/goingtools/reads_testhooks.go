//go:build testhooks

package goingtools

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"

// Reads lists the installed read bindings in the generated specification's tool order.
// The people directory supports planning but is not a Dispatch tool.
func Reads() []Tool {
	reads := make([]Tool, 0, len(readRoutes))
	for _, spec := range toolspec.DispatchTools {
		if rows, found := readRoutes[spec.Name]; found {
			reads = append(reads, Tool{Spec: spec, Routes: rows})
		}
	}
	return reads
}
