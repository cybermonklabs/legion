//go:build testhooks

package delivery_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&deliveryRetryRoutes, "deliveryRetryRoutes", apitest.Itself, []string{
	"POST /api/v2/comments/{id}/deliveries",
	"POST /api/v2/messages/{id}/deliveries",
})

var _ = apitest.AddRows(deliveryExemptions, "deliveryExemptions", map[string]string{
	"POST /api/v2/comments/{id}/replies": "a session's reply to a mention: its target names the attempt it answers, " +
		"and it opens no attempt and makes no delivery",
	"POST /api/v2/comments/{id}/direct-replies": "a session's answer to an attempt of a direct post: its target names the attempt " +
		"it answers, and it opens no attempt and makes no delivery",
	"POST /api/v2/issues/{key}/notice-comments": "a daemon's notice comment: mentions is declared only to refuse it, " +
		"and the route escapes every party reference in the body so it opens no attempt and makes no delivery",
	"POST /api/internal/issues/{key}/notices": "a daemon's notice comment at the programs' address, where it opens no attempt and makes no delivery either",
})

var _ = deliveryIntentRowsByModule.Add("deliveryIntentRowsByModule", map[string]func(rig *testserver.InventoryRig) []apitest.InventoryRow{
	"posts": func(rig *testserver.InventoryRig) []apitest.InventoryRow {
		return append(rig.VersionRows("v2"), apitest.InventoryRow{
			Name: "a direct post to a session", Routes: []string{"POST /api/v2/agents/{session_id}/comments"},
			Prepare: rig.SessionPost("/api/v2/agents/s-alpha/comments"), Status: http.StatusCreated,
		}, apitest.InventoryRow{
			Name: "a broadcast to two sessions", Routes: []string{"POST /api/v2/broadcasts"},
			Prepare: rig.Broadcast, Status: http.StatusCreated, Broadcast: true,
		})
	},
})
