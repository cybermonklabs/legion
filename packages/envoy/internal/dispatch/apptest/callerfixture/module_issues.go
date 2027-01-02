//go:build testhooks

package callerfixture

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AppendRows(&CallerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"POST /api/internal/issues/{key}/role-failures",
	"POST /api/v2/issues/{key}/role-failures",
	"PUT /api/internal/issues/{key}/role-holders",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)
