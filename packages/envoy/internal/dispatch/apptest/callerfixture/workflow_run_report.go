//go:build testhooks

package callerfixture

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const (
	ReportWriteRow         = "PUT /api/v2" + apitest.RunReportSubmissionPattern
	InternalReportWriteRow = "POST /api/internal" + apitest.RunReportSubmissionPattern
)
