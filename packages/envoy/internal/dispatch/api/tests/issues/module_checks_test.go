//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(issueKeyBodyRowsByModule, "issueKeyBodyRowsByModule", map[string]func() []issueKeyRow{
	"checks": func() []issueKeyRow {
		check := "dispatch://$/artifact/verification-md#b-k1"
		return []issueKeyRow{
			issueKeyRefused("POST /api/v1/issues/{key}/result-carries", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v1/issues/{key}/result-carries/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v1/issues/{key}/result-carries", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			issueKeyAnswered("POST /api/v1/issues/{key}/result-carries/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			issueKeyRefused("POST /api/v2/issues/{key}/results", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v2/issues/{key}/results/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v2/issues/{key}/results", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			issueKeyAnswered("POST /api/v2/issues/{key}/results/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			issueKeyRefused("POST /api/v2/issues/{key}/result-carries", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v2/issues/{key}/result-carries/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			issueKeyRefused("POST /api/v2/issues/{key}/result-carries", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			issueKeyAnswered("POST /api/v2/issues/{key}/result-carries/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
		}
	},
})
