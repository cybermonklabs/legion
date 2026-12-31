//go:build testhooks

package access_test

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
)

func goroutinesParkedIn(state string, frames ...string) int {
	parked := 0
	for _, trace := range goroutinetest.Traces() {
		header, body, _ := strings.Cut(trace, "\n")
		if strings.Contains(header, "["+state) && !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(body, frame) }) {
			parked++
		}
	}
	return parked
}
