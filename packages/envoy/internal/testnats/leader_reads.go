//go:build unix

package testnats

import (
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func LeaderReadsBefore(t testing.TB, conn *natsgo.Conn, leaderReads *natsgo.Subscription, bucket string) []string {
	t.Helper()
	sentinels := make(chan *natsgo.Msg, 1)
	sentinel, err := conn.ChanSubscribe(natsgo.NewInbox(), sentinels)
	if err != nil {
		t.Fatalf("subscribe to the sentinel: %v", err)
	}
	defer func() { _ = sentinel.Unsubscribe() }()
	if err := conn.Publish(sentinel.Subject, nil); err != nil {
		t.Fatalf("publish the sentinel: %v", err)
	}
	testwait.Receive(t, "the sentinel published once the read answered", sentinels)
	pending, _, err := leaderReads.Pending()
	if err != nil {
		t.Fatalf("count the stream message gets: %v", err)
	}
	prefix := KVSubject(bucket, "")
	keys := make([]string, 0, pending)
	for range pending {
		request, err := leaderReads.NextMsg(0)
		if err != nil {
			t.Fatalf("read a stream message get the subscription holds: %v", err)
		}
		var body struct {
			LastBySubj string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(request.Data, &body); err != nil {
			t.Fatalf("decode the stream message get %s: %v", request.Data, err)
		}
		keys = append(keys, strings.TrimPrefix(body.LastBySubj, prefix))
	}
	return keys
}
