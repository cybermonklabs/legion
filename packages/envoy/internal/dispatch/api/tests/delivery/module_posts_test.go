//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(deliveryExemptions, "deliveryExemptions", map[string]string{
	"POST /api/v2/comments/{id}/replies": "a session's reply to a mention: its target names the attempt it answers, " +
		"and it opens no attempt and makes no delivery",
	"POST /api/v2/issues/{key}/notice-comments": "a daemon's notice comment: mentions is declared only to refuse it, " +
		"and the route escapes every party reference in the body so it opens no attempt and makes no delivery",
})

var _ = apitest.AddRows(deliveryIntentRowsByModule, "deliveryIntentRowsByModule", map[string]func(rig *inventoryRig) []inventoryRow{
	"posts": func(rig *inventoryRig) []inventoryRow {
		issueOwner, documentOwner := "issue:"+rig.issue, "artifact:"+rig.document
		var rows []inventoryRow
		for _, owner := range []struct {
			name, pattern, path, owner string
		}{
			{"an issue", "/issues/{key}/comments", "/issues/" + rig.issue + "/comments", issueOwner},
			{"a document", "/artifacts/{id}/comments", "/artifacts/" + rig.document + "/comments", documentOwner},
		} {
			for _, target := range []string{"session:s-alpha", "role:r-alpha"} {
				rows = append(rows, inventoryRow{
					name:    fmt.Sprintf("a comment on %s mentioning %s (v2)", owner.name, target),
					routes:  []string{"POST /api/v2" + owner.pattern},
					prepare: rig.CommentCreate("/api/v2"+owner.path, target, owner.owner),
					status:  http.StatusCreated,
				})
			}
		}
		rows = append(rows,
			inventoryRow{
				name: "the edit of a comment that adds a mention (v2)", routes: []string{"PATCH /api/v2/comments/{id}"},
				prepare: rig.commentEdit("v2"), status: http.StatusOK,
			},
			inventoryRow{
				name: "a message to a session on the agents route (v2)", routes: []string{"POST /api/v2/agents/{session_id}/messages"},
				prepare: rig.agentMessage("v2"), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a message to a role on the issue route (v2)", routes: []string{"POST /api/v2/issues/{key}/messages"},
				prepare: rig.roleMessage("v2"), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a broadcast to two sessions (v2)", routes: []string{"POST /api/v2/broadcasts"},
				prepare: rig.broadcast("v2"), status: http.StatusCreated, broadcast: true,
			},
			inventoryRow{
				name: "a Retry of a mention (v2)", routes: []string{"POST /api/v2/comments/{id}/deliveries"},
				prepare: rig.mentionRetry("v2"), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a Retry of a message (v2)", routes: []string{"POST /api/v2/messages/{id}/deliveries"},
				prepare: rig.messageRetry("v2"), status: http.StatusCreated,
			},
		)
		return rows
	},
})
