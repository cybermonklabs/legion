package receiver_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/intaketest"
	"github.com/stretchr/testify/require"
)

func TestUnusualIDsAndHeadersRoundTripThroughBothQueues(t *testing.T) {
	t.Parallel()
	for _, cloud := range receiverClouds {
		t.Run(cloud.name, func(t *testing.T) {
			t.Parallel()
			rig, _, other := cloudReceiver(t, cloud, nil, 0)
			for _, id := range []string{"plain-id", "with spaces", "*", "a\nline\rbreak", strings.Repeat("x", 1025), ""} {
				body, err := json.Marshal(map[string]string{"type": "event_callback", "event_id": id})
				require.NoError(t, err)
				request := intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())
				request.Header.Set("Content-Type", "")
				request.Header.Set("X-Extra", "do not keep")
				require.Equal(t, http.StatusOK, rig.serve(request).Code)
				stored := takeStored(t, other)
				wantID := id
				if wantID == "" {
					wantID = expectedBodyToken(body)
				}
				require.Equal(t, wantID, stored.ID())
				require.Equal(t, body, stored.Body)
				require.Equal(t, []string{""}, stored.Header.Values("Content-Type"))
				require.Empty(t, stored.Header.Values("X-Extra"))
				require.Empty(t, stored.Header.Values("X-Slack-Signature"))
			}
			request := intaketest.GitHubRequest(t, "/webhook/github", "push", "", []byte(`{}`), nil)
			request.Header.Del("X-GitHub-Delivery")
			hook := strings.Repeat("x", 1025)
			request.Header.Set("X-GitHub-Hook-ID", hook)
			require.Equal(t, http.StatusOK, rig.serve(request).Code)
			stored := takeStored(t, other)
			require.Equal(t, expectedBodyToken([]byte(`{}`)), stored.ID())
			require.Empty(t, stored.Header.Values("X-GitHub-Delivery"))
			require.Equal(t, hook, stored.Header.Get("X-GitHub-Hook-ID"))
			require.Empty(t, stored.Header.Values("X-Hub-Signature-256"))
		})
	}
}

func TestTheReceiverStoresEveryEventAndAction(t *testing.T) {
	t.Parallel()
	served := newRouteRig(t, nil)
	unknownAction, err := os.ReadFile("testdata/workflow_job-unknown_action.json")
	require.NoError(t, err)
	unknownRepository, err := os.ReadFile("testdata/workflow_job-unknown_repository.json")
	require.NoError(t, err)
	rows := []struct {
		event string
		body  []byte
	}{
		{"push", unknownRepository},
		{"unrecognized_event", unknownAction},
		{"workflow_job", unknownAction},
		{"workflow_job", unknownRepository},
	}
	for _, action := range []string{"queued", "in_progress", "completed", "waiting"} {
		rows = append(rows, struct {
			event string
			body  []byte
		}{"workflow_job", intaketest.GitHubFixture(t, "recorded/workflow_job-"+action+".json")})
	}
	for i, row := range rows {
		body := row.body
		require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", row.event, fmt.Sprint(i), body, nil)).Code)
	}
	messages := served.store.Calls()
	require.Len(t, messages, len(rows))
	for i, row := range rows {
		d, err := delivery.Read(messages[i])
		require.NoError(t, err)
		require.Equal(t, row.event, d.Event())
		require.Equal(t, "integration", d.Header.Get("X-GitHub-Hook-Installation-Target-Type"))
		require.Equal(t, row.body, d.Body)
	}
}
