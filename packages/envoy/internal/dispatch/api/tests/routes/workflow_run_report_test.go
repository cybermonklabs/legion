//go:build testhooks

package routes_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

const (
	reportWriteRow = "PUT /api/v2" + apitest.RunReportSubmissionPattern
)
