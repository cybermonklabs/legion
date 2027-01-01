//go:build natslive

package logread

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestLiveReaderReplacesConsumerAfterMissedHeartbeat(t *testing.T) {
	rig := newLiveRig(t)
	const prefix = "logread.test.API"
	requests := make(chan *nats.Msg, 16)
	sub, err := rig.conn.ChanSubscribe(prefix+".>", requests)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	pulls := make(chan struct{}, 16)
	go func() {
		first := true
		for {
			select {
			case req := <-requests:
				target := "$JS.API" + req.Subject[len(prefix):]
				if len(target) >= len("$JS.API.CONSUMER.MSG.NEXT.") && target[:len("$JS.API.CONSUMER.MSG.NEXT.")] == "$JS.API.CONSUMER.MSG.NEXT." {
					var body struct {
						Heartbeat time.Duration `json:"idle_heartbeat"`
					}
					if err := json.Unmarshal(req.Data, &body); err != nil || body.Heartbeat <= 0 {
						pulls <- struct{}{}
						continue
					}
					pulls <- struct{}{}
					if first {
						first = false
						continue
					}
					_ = rig.conn.PublishRequest(target, req.Reply, req.Data)
					continue
				}
				reply, err := rig.conn.RequestWithContext(testwait.Context(t), target, req.Data)
				if err == nil {
					_ = req.RespondMsg(reply)
				}
			case <-done:
				return
			}
		}
	}()
	js, err := jetstream.NewWithAPIPrefix(rig.conn, prefix)
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	r := openReader(t, rig, 1, WithWindow(2))
	old := r.consumer
	rig.publish(t, 1)
	got, err := r.Next(testwait.Context(t))
	if err != nil || got.Seq != 1 {
		t.Fatalf("read after missed heartbeat: %+v %v", got, err)
	}
	if r.consumer == old {
		t.Fatal("missed heartbeat did not replace the consumer")
	}
	if len(pulls) < 2 {
		t.Fatal("reader did not issue a replacement pull with a heartbeat")
	}
}
