package delivery

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestDeployRecordedStoresTheBasePayload(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedLiveCheck(t, ctx, pool, 1901, "renderer")
	deploy := routeDeploy("renderer", 1)
	deploy.DeployedAt = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	broker := events.NewBroker()
	if _, _, err := RecordDeploy(ctx, pool, broker, deploy); err != nil {
		t.Fatal(err)
	}
	if count, err := FanOutDeploys(ctx, pool, broker); err != nil || count != 1 {
		t.Fatalf("fan-out = %d (%v), want one", count, err)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `select payload from events where issue_key=$1 and type='deploy.recorded'`, issue).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	want := `{"repo":"acme/widgets","program":"renderer","commit":"0000000000000000000000000000000000000001","deployed_at":"2026-12-20T10:00:00Z","source":"route"}`
	var got, expected map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("stored deploy.recorded=%s, want base %s", raw, want)
	}
	decoded, err := model.DecodeEventPayload("deploy.recorded", raw)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := model.DeployRecorded.Payload(model.Event{Type: "deploy.recorded", Payload: decoded})
	if err != nil || payload.Commit != deploy.Commit {
		t.Fatalf("shared typed reader=%+v (%v)", payload, err)
	}
}
