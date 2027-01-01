//go:build testhooks

package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func newOldServerScene(t *testing.T) (*laneScene, *clocktest.Fake) {
	t.Helper()
	acknowledgements := clocktest.New(time.Now())
	return newLaneScene(t, envoybustest.WithConnectedVersion(func(context.Context, *natsgo.Conn) (string, error) {
		return "2.13.9", nil
	}), envoybustest.WithPublishAcknowledgementClock(acknowledgements)), acknowledgements
}

func TestAnOldServerGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	scene, acknowledgements := newOldServerScene(t)
	laneOldServer(t, scene, acknowledgements)
}

func TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	scene, acknowledgements := newOldServerScene(t)
	envoybustest.SetStreamAllowsBatches(t, scene.conn, false)
	message, err := scene.conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+testnatsstream.NotificationsStream, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(message.Data, &info); err != nil || info.Config == nil {
		t.Fatalf("read the stream's served configuration: %s (%v)", message.Data, err)
	}
	if _, present := info.Config["allow_batched"]; present {
		t.Fatalf("the row is not arranged: the stream reports allow_batched: %s", message.Data)
	}
	laneOldServer(t, scene, acknowledgements)
}
