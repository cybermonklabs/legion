//go:build testhooks

package delivery_test

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
)

func goroutinesStartedBy(parent uint64) []string {
	createdIn := fmt.Sprintf(" in goroutine %d\n", parent)
	var started []string
	for _, trace := range goroutinetest.Traces() {
		for line := range strings.Lines(trace) {
			if strings.HasPrefix(line, "created by ") && strings.HasSuffix(line, createdIn) {
				started = append(started, trace)
				break
			}
		}
	}
	return started
}
