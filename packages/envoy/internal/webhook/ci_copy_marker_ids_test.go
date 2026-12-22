package webhook

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A check_run or check_suite delivery whose copy is past the hub's max payload is stored as the
// copy's marker, and the marker carries the repository's ids as every other payload of the
// delivery does (INFRA-979 row 76). GitHub's own example of each event, padded past the test
// server's max payload, is posted through the route with the copies on, over a real bus: the
// route answers 200 and the notification stream holds one marker, on the copy's subject, that
// carries GitHub's repository.id as repository_id and its node_id as repository_node_id. Control:
// the same delivery without the two ids is stored as a marker that carries neither key.
func TestAnOversizedCheckCopysMarkerKeepsTheRepositorysIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event, fixture, id, node string
	}{
		{"check_run", "recorded/check_run-rerequested.json", "1000005", "SCRUBBED_NODE_ID_3"},
		{"check_suite", "recorded/check_suite-requested.json", "1000004", "SCRUBBED_NODE_ID_4"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, nil, WithCICopies(true))
			// stored posts the delivery, with or without the repository's ids, and answers the payload
			// of the one message it added to the notification stream, which held held before it.
			stored := func(t *testing.T, delivery string, withIDs bool, held int) map[string]any {
				t.Helper()
				raw := bodyVariant(t, githubFixtureBody(t, tc.fixture), func(body map[string]any) {
					body["padding"] = strings.Repeat("x", 2<<20)
					if !withIDs {
						repository := body["repository"].(map[string]any)
						delete(repository, "id")
						delete(repository, "node_id")
					}
				})
				if max := rig.client.Conn.MaxPayload(); int64(len(raw)) <= max {
					t.Fatalf("the body is %d bytes, within the server's max payload of %d, so its copy is stored whole", len(raw), max)
				}
				if response := rig.post(t, tc.event, delivery, raw); response.Code != http.StatusOK {
					t.Fatalf("the route answered %d: %s", response.Code, response.Body.String())
				}
				messages := rig.notificationMessages(t)
				if len(messages) != held+1 {
					t.Fatalf("the notification stream holds %d messages, want %d and the copy's one marker", len(messages), held)
				}
				newest := messages[len(messages)-1]
				var envelope contracts.Envelope
				if err := json.Unmarshal(newest.Data, &envelope); err != nil {
					t.Fatal(err)
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if payload["body_omitted"] == nil || payload["delivery"] != delivery || !strings.Contains(newest.Subject, ".ci."+tc.event+".") {
					t.Fatalf("the stream holds %s on %s, want the marker of %s's copy on its ci.%s subject", envelope.Payload, newest.Subject, delivery, tc.event)
				}
				return payload
			}

			payload := stored(t, "row-76-"+tc.event, true, 0)
			if payload["repository_id"] != tc.id || payload["repository_node_id"] != tc.node {
				t.Errorf("the stored marker carries repository_id %v and repository_node_id %v, want %q and %q", payload["repository_id"], payload["repository_node_id"], tc.id, tc.node)
			}
			control := stored(t, "row-76-control-"+tc.event, false, 1)
			for _, key := range []string{"repository_id", "repository_node_id"} {
				if value, ok := control[key]; ok {
					t.Errorf("control: the marker of a delivery without the repository's ids carries %s %v", key, value)
				}
			}
		})
	}
}
