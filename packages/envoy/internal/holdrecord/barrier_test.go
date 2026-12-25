package holdrecord_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
)

func lastBySubject(t *testing.T, conn *natsgo.Conn, stream, subject string) (string, error) {
	t.Helper()
	request, err := json.Marshal(map[string]string{"last_by_subj": subject})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := conn.Request("$JS.API.STREAM.MSG.GET."+stream, request, 10*time.Second)
	if err != nil {
		return "", err
	}
	var answer struct {
		Message *struct {
			Data []byte `json:"data"`
		} `json:"message"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode the STREAM.MSG.GET answer %q: %v", reply.Data, err)
	}
	if answer.Error != nil {
		if answer.Error.Code == 404 {
			return "", nil
		}
		t.Fatalf("STREAM.MSG.GET of %s on %s: %d %s", subject, stream, answer.Error.Code, answer.Error.Message)
	}
	return string(answer.Message.Data), nil
}

func TestTheBarrierIsAnAcknowledgedPut(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: "envoy_sessions", Replicas: 3, Storage: natsgo.FileStorage})
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if got, err := lastBySubject(t, conn, "KV_envoy_sessions", "$KV.envoy_sessions.hold.barrier"); err != nil || got != "" {
		t.Fatalf("before the barrier the stream holds %q, %v on its barrier key", got, err)
	}
	if seq, err := holdrecord.Barrier(ctx, js, "envoy_sessions", "h-1"); err != nil || seq != 1 {
		t.Fatalf("Barrier on envoy_sessions: %d, %v, want sequence 1", seq, err)
	}
	if got, err := lastBySubject(t, conn, "KV_envoy_sessions", "$KV.envoy_sessions.hold.barrier"); err != nil || got != "h-1" {
		t.Fatalf("right after Barrier returned, the leader answers %q, %v on the barrier key, want the put", got, err)
	}
	if seq, err := holdrecord.Barrier(ctx, js, "envoy_sessions", "h-2"); err != nil || seq != 2 {
		t.Fatalf("second Barrier on envoy_sessions: %d, %v, want sequence 2", seq, err)
	}
	if got, err := lastBySubject(t, conn, "KV_envoy_sessions", "$KV.envoy_sessions.hold.barrier"); err != nil || got != "h-2" {
		t.Fatalf("after second Barrier returned, the leader answers %q, %v on the barrier key, want h-2", got, err)
	}
	stream, err := js.Stream(ctx, "KV_envoy_sessions")
	if err != nil {
		t.Fatalf("read KV_envoy_sessions stream info: %v", err)
	}
	if got := stream.CachedInfo().State.Msgs; got != 1 {
		t.Fatalf("KV_envoy_sessions holds %d messages after two barriers on a history-1 bucket, want 1", got)
	}
	if _, err := holdrecord.Barrier(ctx, js, "envoy_absent", "h-1"); err == nil {
		t.Fatal("Barrier on a bucket no stream holds answered no error, so it did not wait for an acknowledgement")
	}
	for _, bad := range [][2]string{{"envoy.sessions", "h-1"}, {"envoy_sessions", "h.1"}, {"envoy_sessions", "*"}, {"", "h-1"}, {"envoy_sessions", ""}} {
		if _, err := holdrecord.Barrier(ctx, js, bad[0], bad[1]); err == nil {
			t.Errorf("Barrier on bucket %q, hold id %q answered no error", bad[0], bad[1])
		}
	}
}
