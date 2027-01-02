//go:build testhooks

package delivery_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = deliveryIntentRowsByModule.Add("deliveryIntentRowsByModule", map[string]func(rig *testserver.InventoryRig) []apitest.InventoryRow{
	"comments": func(rig *testserver.InventoryRig) []apitest.InventoryRow {
		return []apitest.InventoryRow{{
			Name: "a comment that names its issue", Routes: []string{"POST /api/v2/comments"},
			Prepare: rig.CommentCreate("/api/v2/comments", "session:s-alpha", "issue:"+rig.Issue, map[string]any{"issue": rig.Issue}), Status: http.StatusCreated,
		}, {
			Name: "a comment that names its document", Routes: []string{"POST /api/v2/comments"},
			Prepare: rig.CommentCreate("/api/v2/comments", "role:r-alpha", "artifact:"+rig.Document, map[string]any{"artifact": rig.Document}), Status: http.StatusCreated,
		}, {
			Name: "a comment that names its agent", Routes: []string{"POST /api/v2/comments"},
			Prepare: rig.SessionPost("/api/v2/comments", map[string]any{"agent": "s-alpha"}), Status: http.StatusCreated,
		}}
	},
})
