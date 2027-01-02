//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/settings",
	"PATCH /api/v2/settings",
})

var _ = apitest.AddRows(sightWriteReasons, "sightWriteReasons", map[string]string{
	"PATCH /api/v2/settings": "the settings that the call wrote; the session in them is the one that the call names",
})

var _ = apitest.AddRows(sightWriteParts, "sightWriteParts", map[string]int{"PATCH /api/v2/settings": 3})
