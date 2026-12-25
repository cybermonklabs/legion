package storedreads

import (
	"context"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type testTimedNextRead struct {
	StartTime string `json:"start_time,omitempty"`
	NextFor   string `json:"next_by_subj"`
}

const testRawTimedNext = `{"start_time":"2026-12-24T00:00:00Z","next_by_subj":"notifications.>"}`

var testSubjectOption = jetstream.WithGetMsgSubject

func TestReadsBySubject(t *testing.T) {
	_ = map[string]any{"seq": 1, "next_by_subj": "notifications.>", "start_time": "2026-12-24T00:00:00Z"}
	_ = fmt.Sprintf(`{"seq":%d,"next_by_subj":%q}`, 1, "notifications.>")
	var stream jetstream.Stream
	_, _ = stream.GetMsg(context.Background(), 1, jetstream.WithGetMsgSubject("notifications.>"))
	var js nats.JetStreamContext
	_, _ = js.GetMsg("ENVOY_NOTIFICATIONS", 1, nats.DirectGetNext("notifications.>"))
}
