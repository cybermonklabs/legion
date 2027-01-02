//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/people",
	"PATCH /api/v2/people/{email}",
})

var _ = apitest.AddRows(sightUnsentWrites, "sightUnsentWrites", map[string]string{
	"PATCH /api/v2/people/{email}": "an administrator alone, and a member is a person, no project's row",
})
