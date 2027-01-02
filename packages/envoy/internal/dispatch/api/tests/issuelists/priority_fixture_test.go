//go:build testhooks

package issuelists_test

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	tuple := apitest.SeededAdvancesTuple(issueKey, priority, at)
	tuple[slices.Index(apitest.SeededTupleColumns, "asserted")] = false
	return tuple
}
