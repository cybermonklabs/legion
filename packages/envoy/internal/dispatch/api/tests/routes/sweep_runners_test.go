//go:build testhooks

package routes_test

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func countLeaseLines(logs *storetest.LockedLog, message, lease string) int {
	count := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "lease="+lease) {
			count++
		}
	}
	return count
}
