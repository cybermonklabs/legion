package webhook

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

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
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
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
				if len(messages) != held+2 || !contracts.IsGitHubCIReceiptSubject(messages[held+1].Subject) {
					t.Fatalf("the notification stream holds %d messages, want the reference and receipt after %d", len(messages), held)
				}
				copies := rig.streamMessages(t, "ENVOY_CI_COPIES")
				if len(copies) != held/2+1 {
					t.Fatalf("copy stream holds %d messages, want %d", len(copies), held/2+1)
				}
				newest := copies[len(copies)-1]
				var envelope contracts.Envelope
				if err := json.Unmarshal(newest.Data, &envelope); err != nil {
					t.Fatal(err)
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if payload["body_omitted"] == nil || payload["delivery"] != delivery || !strings.HasSuffix(newest.Subject, "."+tc.event+".rerequested") && !strings.HasSuffix(newest.Subject, "."+tc.event+".requested") {
					t.Fatalf("the stream holds %s on %s, want the marker of %s's copy on its ci.%s subject", envelope.Payload, newest.Subject, delivery, tc.event)
				}
				return payload
			}

			payload := stored(t, "row-76-"+tc.event, true, 0)
			if payload["repository_id"] != tc.id || payload["repository_node_id"] != tc.node {
				t.Errorf("the stored marker carries repository_id %v and repository_node_id %v, want %q and %q", payload["repository_id"], payload["repository_node_id"], tc.id, tc.node)
			}
			control := stored(t, "row-76-control-"+tc.event, false, 2)
			for _, key := range []string{"repository_id", "repository_node_id"} {
				if value, ok := control[key]; ok {
					t.Errorf("control: the marker of a delivery without the repository's ids carries %s %v", key, value)
				}
			}
		})
	}
}
