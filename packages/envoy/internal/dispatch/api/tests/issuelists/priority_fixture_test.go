//go:build testhooks

package issuelists_test

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
)

func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return speedcorpus.RetractedAdvancesTuple(issueKey, priority, at)
}
